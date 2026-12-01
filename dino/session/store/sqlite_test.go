package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	sessionproto "github.com/xichan96/cortex/dino/session/proto"
)

func openTestStore(t *testing.T) *SQLite {
	t.Helper()
	s, err := OpenSQLite(filepath.Join(t.TempDir(), "protocol.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestSQLiteAppendSeqAndIdempotency(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	m1 := &sessionproto.Message{ConversationID: "c1", Role: "user", Content: "hello", ClientMsgID: "cm1", State: "final"}
	if err := s.Append(ctx, m1); err != nil {
		t.Fatalf("append 1: %v", err)
	}
	if m1.Seq != 1 || m1.ID == "" {
		t.Fatalf("m1 = %+v, want seq 1/id", m1)
	}
	m2 := &sessionproto.Message{ConversationID: "c1", Role: "assistant", Content: "hi", State: "streaming"}
	if err := s.Append(ctx, m2); err != nil {
		t.Fatalf("append 2: %v", err)
	}
	if m2.Seq != 2 {
		t.Fatalf("m2 seq = %d, want 2", m2.Seq)
	}

	// Same client_msg_id returns the original row without consuming a seq.
	dup := &sessionproto.Message{ConversationID: "c1", Role: "user", Content: "other", ClientMsgID: "cm1"}
	if err := s.Append(ctx, dup); err != nil {
		t.Fatalf("duplicate append: %v", err)
	}
	if dup.ID != m1.ID || dup.Seq != 1 {
		t.Fatalf("duplicate = %+v, want original %+v", dup, m1)
	}
	next, err := s.NextSeq(ctx, "c1")
	if err != nil || next != 3 {
		t.Fatalf("next = %d/%v, want 3", next, err)
	}

	// A different conversation has its own sequence.
	m3 := &sessionproto.Message{ConversationID: "c2", Role: "user", Content: "x"}
	if err := s.Append(ctx, m3); err != nil || m3.Seq != 1 {
		t.Fatalf("c2 append = %+v / %v, want seq 1", m3, err)
	}
}

func TestSQLiteUpdateAndSince(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	a := &sessionproto.Message{ConversationID: "c1", Role: "assistant", Parts: "[]", State: "streaming"}
	b := &sessionproto.Message{ConversationID: "c1", Role: "assistant", Parts: "[]", State: "streaming"}
	if err := s.Append(ctx, a); err != nil {
		t.Fatal(err)
	}
	if err := s.Append(ctx, b); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateContent(ctx, b.ID, "done", `[{"type":"text","content":"done"}]`); err != nil {
		t.Fatalf("UpdateContent: %v", err)
	}
	if err := s.UpdateState(ctx, b.ID, "final", ""); err != nil {
		t.Fatalf("UpdateState: %v", err)
	}
	if err := s.UpdateUsage(ctx, b.ID, `{"tokens":3}`); err != nil {
		t.Fatalf("UpdateUsage: %v", err)
	}
	got, err := s.GetByID(ctx, b.ID)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if got.Content != "done" || got.State != "final" || got.Usage == "" {
		t.Fatalf("got = %+v", got)
	}

	rows, err := s.Since(ctx, "c1", 1, 10)
	if err != nil {
		t.Fatalf("Since: %v", err)
	}
	if len(rows) != 1 || rows[0].ID != b.ID {
		t.Fatalf("since = %+v, want only b", rows)
	}

	if err := s.SoftDeleteAll(ctx, "c1"); err != nil {
		t.Fatalf("SoftDeleteAll: %v", err)
	}
	rows, _ = s.Since(ctx, "c1", 0, 10)
	if len(rows) != 0 {
		t.Fatalf("since after delete = %+v", rows)
	}
	next, _ := s.NextSeq(ctx, "c1")
	if next != 3 {
		t.Fatalf("next after soft delete = %d, want 3 (seq is not reused)", next)
	}
	if _, err := s.GetByClientMsgID(ctx, "c1", "missing"); !errors.Is(err, sessionproto.ErrNotFound) {
		t.Fatalf("missing client id err = %v", err)
	}
}

func TestSQLiteConcurrentAppend(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	const n = 40
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			m := &sessionproto.Message{ConversationID: "c1", Role: "user", Content: fmt.Sprintf("m%d", i)}
			errs <- s.Append(ctx, m)
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("append: %v", err)
		}
	}
	rows, err := s.Since(ctx, "c1", 0, 100)
	if err != nil {
		t.Fatalf("Since: %v", err)
	}
	if len(rows) != n {
		t.Fatalf("rows = %d, want %d", len(rows), n)
	}
	seen := make(map[int64]bool, n)
	for _, m := range rows {
		if seen[m.Seq] {
			t.Fatalf("duplicate seq %d", m.Seq)
		}
		seen[m.Seq] = true
	}
	next, _ := s.NextSeq(ctx, "c1")
	if next != int64(n+1) {
		t.Fatalf("next = %d, want %d", next, n+1)
	}
}

func TestSQLitePersistsAcrossReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "protocol.db")
	ctx := context.Background()
	s, err := OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	m := &sessionproto.Message{ConversationID: "c1", Role: "user", Content: "persisted", ClientMsgID: "cm"}
	if err := s.Append(ctx, m); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()

	s2, err := OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	got, err := s2.GetByClientMsgID(ctx, "c1", "cm")
	if err != nil || got.Content != "persisted" || got.Seq != 1 {
		t.Fatalf("reopen = %+v / %v", got, err)
	}
	if next, _ := s2.NextSeq(ctx, "c1"); next != 2 {
		t.Fatalf("next after reopen = %d, want 2", next)
	}
}

func TestOpenSQLiteValidationAndParentDir(t *testing.T) {
	if _, err := OpenSQLite("   "); err == nil {
		t.Fatal("empty path accepted")
	}
	path := filepath.Join(t.TempDir(), "nested", "deeper", "protocol.db")
	s, err := OpenSQLite(path)
	if err != nil {
		t.Fatalf("OpenSQLite nested path: %v", err)
	}
	defer s.Close()
	if _, err := s.NextSeq(context.Background(), "c1"); err != nil {
		t.Fatalf("NextSeq on fresh store: %v", err)
	}
}

func TestSQLiteSchemaMigration(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	var tables []string
	rows, err := s.db.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table' ORDER BY name`)
	if err != nil {
		t.Fatalf("query tables: %v", err)
	}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan table: %v", err)
		}
		tables = append(tables, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("table rows: %v", err)
	}
	_ = rows.Close()
	for _, want := range []string{"protocol_messages", "protocol_seq"} {
		if !contains(tables, want) {
			t.Fatalf("tables = %v, want %s", tables, want)
		}
	}

	var indexes []string
	rows, err = s.db.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'index' ORDER BY name`)
	if err != nil {
		t.Fatalf("query indexes: %v", err)
	}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan index: %v", err)
		}
		indexes = append(indexes, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("index rows: %v", err)
	}
	_ = rows.Close()
	for _, want := range []string{"idx_protocol_conv_seq", "ux_protocol_client_msg"} {
		if !contains(indexes, want) {
			t.Fatalf("indexes = %v, want %s", indexes, want)
		}
	}

	// Re-running the migration on an existing database must be a no-op.
	if err := s.init(ctx); err != nil {
		t.Fatalf("re-init schema: %v", err)
	}
}

func TestSQLiteValidationAndNotFound(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	if err := s.Append(ctx, nil); err == nil {
		t.Fatal("nil message accepted")
	}
	if err := s.Append(ctx, &sessionproto.Message{Content: "no conversation"}); err == nil {
		t.Fatal("empty conversation id accepted")
	}
	if _, err := s.GetByID(ctx, "missing"); !errors.Is(err, sessionproto.ErrNotFound) {
		t.Fatalf("GetByID missing = %v, want ErrNotFound", err)
	}
	if _, err := s.GetByClientMsgID(ctx, "c1", ""); !errors.Is(err, sessionproto.ErrNotFound) {
		t.Fatalf("empty client id = %v, want ErrNotFound", err)
	}
	if err := s.UpdateContent(ctx, "missing", "x", ""); !errors.Is(err, sessionproto.ErrNotFound) {
		t.Fatalf("UpdateContent missing = %v, want ErrNotFound", err)
	}
	if err := s.UpdateState(ctx, "missing", "failed", ""); !errors.Is(err, sessionproto.ErrNotFound) {
		t.Fatalf("UpdateState missing = %v, want ErrNotFound", err)
	}
	if err := s.UpdateUsage(ctx, "missing", "{}"); !errors.Is(err, sessionproto.ErrNotFound) {
		t.Fatalf("UpdateUsage missing = %v, want ErrNotFound", err)
	}

	rows, err := s.Since(ctx, "empty-conv", 0, 0)
	if err != nil {
		t.Fatalf("Since on empty store: %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("Since on empty store = %v", rows)
	}

	var nilStore *SQLite
	if err := nilStore.Close(); err != nil {
		t.Fatalf("nil Close: %v", err)
	}
}

func contains(haystack []string, needle string) bool {
	for _, s := range haystack {
		if strings.EqualFold(s, needle) {
			return true
		}
	}
	return false
}
