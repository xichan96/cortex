package fs

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/types"
)

func observingTools(ws string) (types.Tool, types.Tool, types.Tool) {
	return NewObservingReadTool(ws), NewObservingWriteTool(ws), NewObservingEditTool(ws)
}

func writeFile(t *testing.T, ws, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(ws, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestObservationsAreIsolatedPerSession proves the store is keyed by the
// session id carried in the context: a read in one session does not authorize
// a write in another.
func TestObservationsAreIsolatedPerSession(t *testing.T) {
	resetObservations()
	ws := t.TempDir()
	writeFile(t, ws, "a.txt", "hello\n")
	read, write, _ := observingTools(ws)

	ctxA := types.WithSessionID(context.Background(), "session-a")
	ctxB := types.WithSessionID(context.Background(), "session-b")

	if _, err := read.Execute(ctxA, map[string]interface{}{"file_path": "a.txt"}); err != nil {
		t.Fatalf("read: %v", err)
	}
	if _, err := write.Execute(ctxB, map[string]interface{}{"file_path": "a.txt", "content": "x"}); err == nil {
		t.Fatal("write in another session must not be authorized by session A's read")
	} else if !strings.Contains(err.Error(), "FS_NOT_OBSERVED") {
		t.Fatalf("error = %v, want FS_NOT_OBSERVED", err)
	}
	if _, err := write.Execute(ctxA, map[string]interface{}{"file_path": "a.txt", "content": "x"}); err != nil {
		t.Fatalf("write in the reading session: %v", err)
	}
}

func TestWriteRequiresReadOfExistingFile(t *testing.T) {
	resetObservations()
	ws := t.TempDir()
	writeFile(t, ws, "a.txt", "hello\n")
	_, write, _ := observingTools(ws)
	ctx := types.WithSessionID(context.Background(), "s")

	if _, err := write.Execute(ctx, map[string]interface{}{"file_path": "a.txt", "content": "clobber"}); err == nil {
		t.Fatal("overwriting an unread file must fail")
	} else if !strings.Contains(err.Error(), "FS_NOT_OBSERVED") {
		t.Fatalf("error = %v, want FS_NOT_OBSERVED", err)
	}
	got, _ := os.ReadFile(filepath.Join(ws, "a.txt"))
	if string(got) != "hello\n" {
		t.Fatalf("file was modified: %q", got)
	}
}

func TestWriteRefusesStaleContent(t *testing.T) {
	resetObservations()
	ws := t.TempDir()
	writeFile(t, ws, "a.txt", "hello\n")
	read, write, _ := observingTools(ws)
	ctx := types.WithSessionID(context.Background(), "s")

	if _, err := read.Execute(ctx, map[string]interface{}{"file_path": "a.txt"}); err != nil {
		t.Fatal(err)
	}
	writeFile(t, ws, "a.txt", "changed by someone else\n")
	if _, err := write.Execute(ctx, map[string]interface{}{"file_path": "a.txt", "content": "mine"}); err == nil {
		t.Fatal("write over content changed since the read must fail")
	} else if !strings.Contains(err.Error(), "FS_STALE_VERSION") {
		t.Fatalf("error = %v, want FS_STALE_VERSION", err)
	}
}

func TestWriteCreatesFileAfterAbsentRead(t *testing.T) {
	resetObservations()
	ws := t.TempDir()
	read, write, _ := observingTools(ws)
	ctx := types.WithSessionID(context.Background(), "s")

	if _, err := read.Execute(ctx, map[string]interface{}{"file_path": "new.txt"}); err == nil {
		t.Fatal("read of a missing file should fail")
	}
	if _, err := write.Execute(ctx, map[string]interface{}{"file_path": "new.txt", "content": "created"}); err != nil {
		t.Fatalf("creating a file after an absent read: %v", err)
	}
}

func TestWriteRefusesFileCreatedAfterAbsentRead(t *testing.T) {
	resetObservations()
	ws := t.TempDir()
	read, write, _ := observingTools(ws)
	ctx := types.WithSessionID(context.Background(), "s")

	if _, err := read.Execute(ctx, map[string]interface{}{"file_path": "new.txt"}); err == nil {
		t.Fatal("read of a missing file should fail")
	}
	// Another actor creates the file between the read and the write.
	writeFile(t, ws, "new.txt", "theirs")
	if _, err := write.Execute(ctx, map[string]interface{}{"file_path": "new.txt", "content": "mine"}); err == nil {
		t.Fatal("blind overwrite of a concurrently created file must fail")
	} else if !strings.Contains(err.Error(), "FS_STALE_VERSION") {
		t.Fatalf("error = %v, want FS_STALE_VERSION", err)
	}
	got, _ := os.ReadFile(filepath.Join(ws, "new.txt"))
	if string(got) != "theirs" {
		t.Fatalf("file was modified: %q", got)
	}
}

func TestEditRequiresReadAndFreshContent(t *testing.T) {
	resetObservations()
	ws := t.TempDir()
	writeFile(t, ws, "a.txt", "hello\n")
	read, _, edit := observingTools(ws)
	ctx := types.WithSessionID(context.Background(), "s")

	if _, err := edit.Execute(ctx, map[string]interface{}{
		"file_path": "a.txt", "old_string": "hello", "new_string": "bye",
	}); err == nil {
		t.Fatal("editing an unread file must fail")
	} else if !strings.Contains(err.Error(), "FS_NOT_OBSERVED") {
		t.Fatalf("error = %v, want FS_NOT_OBSERVED", err)
	}

	if _, err := read.Execute(ctx, map[string]interface{}{"file_path": "a.txt"}); err != nil {
		t.Fatal(err)
	}
	if _, err := edit.Execute(ctx, map[string]interface{}{
		"file_path": "a.txt", "old_string": "hello", "new_string": "bye",
	}); err != nil {
		t.Fatalf("edit after read: %v", err)
	}
	// The edit refreshed the observation, so a second edit needs no re-read.
	if _, err := edit.Execute(ctx, map[string]interface{}{
		"file_path": "a.txt", "old_string": "bye", "new_string": "again",
	}); err != nil {
		t.Fatalf("second edit after own write: %v", err)
	}
}

func TestEditRefusesStaleContent(t *testing.T) {
	resetObservations()
	ws := t.TempDir()
	writeFile(t, ws, "a.txt", "hello\n")
	read, _, edit := observingTools(ws)
	ctx := types.WithSessionID(context.Background(), "s")

	if _, err := read.Execute(ctx, map[string]interface{}{"file_path": "a.txt"}); err != nil {
		t.Fatal(err)
	}
	writeFile(t, ws, "a.txt", "hello changed\n")
	if _, err := edit.Execute(ctx, map[string]interface{}{
		"file_path": "a.txt", "old_string": "hello", "new_string": "bye",
	}); err == nil {
		t.Fatal("edit over content changed since the read must fail")
	} else if !strings.Contains(err.Error(), "FS_STALE_VERSION") {
		t.Fatalf("error = %v, want FS_STALE_VERSION", err)
	}
}

// TestLegacyConstructorsKeepOldBehavior guards the additive contract: the
// plain constructors must not enforce the policy.
func TestLegacyConstructorsKeepOldBehavior(t *testing.T) {
	resetObservations()
	ws := t.TempDir()
	writeFile(t, ws, "a.txt", "hello\n")
	ctx := types.WithSessionID(context.Background(), "s")

	if _, err := NewWriteTool(ws).Execute(ctx, map[string]interface{}{
		"file_path": "a.txt", "content": "clobber",
	}); err != nil {
		t.Fatalf("legacy Write must not require a read: %v", err)
	}
	if _, err := NewEditTool(ws).Execute(ctx, map[string]interface{}{
		"file_path": "a.txt", "old_string": "clobber", "new_string": "bye",
	}); err != nil {
		t.Fatalf("legacy Edit must not require a read: %v", err)
	}
}

func TestObservationStoreIsBounded(t *testing.T) {
	resetObservations()
	store := newObservationStore()
	ctx := types.WithSessionID(context.Background(), "s")
	now := time.Now()
	for i := 0; i < maxObservationPerSess+50; i++ {
		store.put("s", filepath.Join("/tmp", "obs", strconv.Itoa(i)), Observation{Present: true, At: now.Add(time.Duration(i) * time.Millisecond)})
	}
	if _, ok := store.lookup(ctx, "/tmp/obs/never-seen"); ok {
		t.Fatal("unexpected observation")
	}
	store.mu.Lock()
	n := len(store.bySess["s"])
	store.mu.Unlock()
	if n > maxObservationPerSess {
		t.Fatalf("session observations = %d, want <= %d", n, maxObservationPerSess)
	}
}
