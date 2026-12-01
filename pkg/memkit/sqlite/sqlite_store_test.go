package sqlite

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

// newTempSQLite opens a file-backed store in the test's temp dir. A file (not
// :memory:) keeps every pooled connection on the same database.
func newTempSQLite(t *testing.T) *SQLiteStore {
	t.Helper()
	st, err := NewSQLiteStore(filepath.Join(t.TempDir(), "memkit.db"))
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// closedSQLite returns a migrated store whose database is already closed, for
// exercising error branches without external services.
func closedSQLite(t *testing.T) *SQLiteStore {
	t.Helper()
	st := newTempSQLite(t)
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	return st
}

func TestNewSQLiteStoreFromDB(t *testing.T) {
	ctx := context.Background()

	if _, err := NewSQLiteStoreFromDB(nil); err == nil {
		t.Fatal("NewSQLiteStoreFromDB(nil) = nil, want error")
	}

	owner := newTempSQLite(t)
	shared, err := NewSQLiteStoreFromDB(owner.DB())
	if err != nil {
		t.Fatalf("NewSQLiteStoreFromDB: %v", err)
	}
	// Shared stores do not own the connection.
	if err := shared.Close(); err != nil {
		t.Fatalf("shared Close: %v", err)
	}
	if err := owner.DB().PingContext(ctx); err != nil {
		t.Fatalf("shared Close closed the owner's database: %v", err)
	}
	if shared.DB() != owner.DB() {
		t.Fatal("shared store should expose the original *sql.DB")
	}
}

func TestNewSQLiteStoreBadPath(t *testing.T) {
	bad := filepath.Join(t.TempDir(), "missing", "dir", "memkit.db")
	if _, err := NewSQLiteStore(bad); err == nil {
		t.Fatal("NewSQLiteStore with a missing directory = nil, want error")
	}
}

func TestSQLiteStoreCloseNil(t *testing.T) {
	var nilStore *SQLiteStore
	if err := nilStore.Close(); err != nil {
		t.Fatalf("(*SQLiteStore)(nil).Close() = %v", err)
	}
	if err := (&SQLiteStore{}).Close(); err != nil {
		t.Fatalf("empty store Close() = %v", err)
	}
}

func TestColumnExists(t *testing.T) {
	st := newTempSQLite(t)
	db := st.DB()

	if !columnExists(db, "knowledge", "content") {
		t.Fatal("knowledge.content should exist")
	}
	if columnExists(db, "knowledge", "no_such_column") {
		t.Fatal("missing column reported as present")
	}
	if columnExists(db, "no_such_table", "id") {
		t.Fatal("querying a missing table should report false")
	}
}

func TestSQLiteHelpers(t *testing.T) {
	t.Parallel()

	if got := coalesceString("", "fallback"); got != "fallback" {
		t.Fatalf("coalesceString(empty) = %q", got)
	}
	if got := coalesceString("value", "fallback"); got != "value" {
		t.Fatalf("coalesceString(value) = %q", got)
	}
	if got := joinTags(nil); got != "" {
		t.Fatalf("joinTags(nil) = %q", got)
	}
	if got := joinTags([]string{"a", "b"}); got != "a,b" {
		t.Fatalf("joinTags = %q", got)
	}
	if tags := parseTagsFromDB(""); len(tags) != 0 {
		t.Fatalf("parseTagsFromDB(empty) = %v", tags)
	}
	tags := parseTagsFromDB(` "go" , ,db,  `)
	if len(tags) != 2 || tags[0] != "go" || tags[1] != "db" {
		t.Fatalf("parseTagsFromDB = %v", tags)
	}

	if got := escapeLikePattern(`a%b_c\d`); got != `a\%b\_c\\d` {
		t.Fatalf("escapeLikePattern = %q", got)
	}

	if s, err := safeJSONMarshal(nil); err != nil || s != "" {
		t.Fatalf("safeJSONMarshal(nil) = %q, %v", s, err)
	}
	if _, err := safeJSONMarshal(make(chan int)); err == nil {
		t.Fatal("safeJSONMarshal(chan) = nil, want error")
	}
	var out map[string]interface{}
	if err := safeJSONUnmarshal("", &out); err != nil || out != nil {
		t.Fatalf("safeJSONUnmarshal(empty) = %v, %v", out, err)
	}
	if err := safeJSONUnmarshal("{bad", &out); err == nil {
		t.Fatal("safeJSONUnmarshal(bad) = nil, want error")
	}

	if got := stringMapToInterface(nil); got != nil {
		t.Fatalf("stringMapToInterface(nil) = %v", got)
	}
	got := stringMapToInterface(map[string]string{"k": "v"})
	if got["k"] != "v" {
		t.Fatalf("stringMapToInterface = %v", got)
	}

	if hasIntersection(nil, []string{"go"}) {
		t.Fatal("nil tag value should not intersect")
	}
	if hasIntersection(42, []string{"go"}) {
		t.Fatal("non-string tag value should not intersect")
	}
	if !hasIntersection("go", []string{"rust", "go"}) {
		t.Fatal("matching tag should intersect")
	}
	if hasIntersection("go", []string{"rust"}) {
		t.Fatal("non-matching tag should not intersect")
	}
}

func TestNormalizeContentForDedup(t *testing.T) {
	t.Parallel()

	tests := []struct {
		in   string
		want string
	}{
		{"  Hello   World \n", "hello world"},
		{"A\tB\r\nC", "a b c"},
		{"", ""},
	}
	for _, tc := range tests {
		if got := normalizeContentForDedup(tc.in); got != tc.want {
			t.Fatalf("normalizeContentForDedup(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestMergeTags(t *testing.T) {
	t.Parallel()

	merged := mergeTags([]string{"a", "b", "a"}, []string{"b", "c"})
	want := []string{"a", "b", "c"}
	if len(merged) != len(want) {
		t.Fatalf("mergeTags = %v", merged)
	}
	for i := range want {
		if merged[i] != want[i] {
			t.Fatalf("mergeTags = %v, want %v", merged, want)
		}
	}
}

func TestNewerThan(t *testing.T) {
	t.Parallel()

	now := time.Now()
	older := now.Add(-time.Hour)
	var zero sql.NullTime

	if !newerThan(sql.NullTime{Valid: true, Time: now}, sql.NullTime{Valid: true, Time: older}) {
		t.Fatal("newer timestamp should win")
	}
	if newerThan(sql.NullTime{Valid: true, Time: older}, sql.NullTime{Valid: true, Time: now}) {
		t.Fatal("older timestamp should lose")
	}
	if newerThan(sql.NullTime{Valid: true, Time: now}, sql.NullTime{Valid: true, Time: now}) {
		t.Fatal("equal timestamps should not be newer")
	}
	if !newerThan(sql.NullTime{Valid: true, Time: now}, zero) {
		t.Fatal("valid timestamp should beat missing")
	}
	if newerThan(zero, sql.NullTime{Valid: true, Time: now}) {
		t.Fatal("missing timestamp should lose to valid")
	}
	if newerThan(zero, zero) {
		t.Fatal("two missing timestamps should not be newer")
	}
}
