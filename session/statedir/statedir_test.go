package statedir

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatalf("MkdirAll %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("WriteFile %s: %v", path, err)
	}
}

func mustReadFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path) //nolint:gosec // test fixture path is controlled
	if err != nil {
		t.Fatalf("ReadFile %s: %v", path, err)
	}
	return string(data)
}

func mustNotExist(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("%s still exists (err = %v)", path, err)
	}
}

func TestMigrateLegacyMovesDataWithoutLoss(t *testing.T) {
	base := t.TempDir()
	oldRoot := filepath.Join(base, LegacyRootDir)
	newRoot := filepath.Join(base, ".cortex", "sessions")
	newTraces := filepath.Join(base, ".cortex", "traces")

	writeTestFile(t, filepath.Join(oldRoot, "shared_chat.db"), "db-bytes")
	writeTestFile(t, filepath.Join(oldRoot, "transcripts", "chat.jsonl"), "line1\nline2\n")

	res, err := MigrateLegacy(oldRoot, newRoot, newTraces)
	if err != nil {
		t.Fatalf("MigrateLegacy: %v", err)
	}
	if !res.Moved {
		t.Fatal("Moved = false, want true")
	}
	mustNotExist(t, oldRoot)
	if got := mustReadFile(t, filepath.Join(newRoot, "shared_chat.db")); got != "db-bytes" {
		t.Errorf("migrated db = %q, want db-bytes", got)
	}
	if got := mustReadFile(t, filepath.Join(newRoot, "transcripts", "chat.jsonl")); got != "line1\nline2\n" {
		t.Errorf("migrated transcript = %q, want original content", got)
	}
}

func TestMigrateLegacyHoistsTraces(t *testing.T) {
	base := t.TempDir()
	oldRoot := filepath.Join(base, LegacyRootDir)
	newRoot := filepath.Join(base, ".cortex", "sessions")
	newTraces := filepath.Join(base, ".cortex", "traces")

	writeTestFile(t, filepath.Join(oldRoot, "traces", "turn.jsonl"), "trace")
	writeTestFile(t, filepath.Join(oldRoot, "shared_chat.db"), "db")

	res, err := MigrateLegacy(oldRoot, newRoot, newTraces)
	if err != nil {
		t.Fatalf("MigrateLegacy: %v", err)
	}
	if !res.Moved {
		t.Fatal("Moved = false, want true")
	}
	if got := mustReadFile(t, filepath.Join(newTraces, "turn.jsonl")); got != "trace" {
		t.Errorf("migrated trace = %q, want trace", got)
	}
	mustNotExist(t, filepath.Join(newRoot, "traces"))
	if got := mustReadFile(t, filepath.Join(newRoot, "shared_chat.db")); got != "db" {
		t.Errorf("migrated db = %q, want db", got)
	}
}

func TestMigrateLegacyDoesNotOverwriteExistingState(t *testing.T) {
	base := t.TempDir()
	oldRoot := filepath.Join(base, LegacyRootDir)
	newRoot := filepath.Join(base, ".cortex", "sessions")

	writeTestFile(t, filepath.Join(oldRoot, "legacy.db"), "legacy")
	writeTestFile(t, filepath.Join(newRoot, "current.db"), "current")

	res, err := MigrateLegacy(oldRoot, newRoot, filepath.Join(base, ".cortex", "traces"))
	if err != nil {
		t.Fatalf("MigrateLegacy: %v", err)
	}
	if res.Moved {
		t.Fatal("Moved = true, want false on conflict")
	}
	if !res.Conflict {
		t.Fatal("Conflict = false, want true")
	}
	if got := mustReadFile(t, filepath.Join(oldRoot, "legacy.db")); got != "legacy" {
		t.Errorf("legacy state changed to %q", got)
	}
	if got := mustReadFile(t, filepath.Join(newRoot, "current.db")); got != "current" {
		t.Errorf("current state changed to %q", got)
	}
}

func TestMigrateLegacyKeepsTracesWhenDestinationExists(t *testing.T) {
	base := t.TempDir()
	oldRoot := filepath.Join(base, LegacyRootDir)
	newRoot := filepath.Join(base, ".cortex", "sessions")
	newTraces := filepath.Join(base, ".cortex", "traces")

	writeTestFile(t, filepath.Join(oldRoot, "traces", "old.jsonl"), "old")
	writeTestFile(t, filepath.Join(newTraces, "new.jsonl"), "new")

	res, err := MigrateLegacy(oldRoot, newRoot, newTraces)
	if err != nil {
		t.Fatalf("MigrateLegacy: %v", err)
	}
	if !res.Moved {
		t.Fatal("Moved = false, want true")
	}
	if got := mustReadFile(t, filepath.Join(newTraces, "new.jsonl")); got != "new" {
		t.Errorf("existing trace dir changed: %q", got)
	}
	// The legacy traces stay under the migrated session root instead of being
	// merged into the existing trace directory.
	if got := mustReadFile(t, filepath.Join(newRoot, "traces", "old.jsonl")); got != "old" {
		t.Errorf("migrated traces = %q, want old", got)
	}
}

func TestMigrateLegacyIsIdempotent(t *testing.T) {
	base := t.TempDir()
	oldRoot := filepath.Join(base, LegacyRootDir)
	newRoot := filepath.Join(base, ".cortex", "sessions")
	writeTestFile(t, filepath.Join(oldRoot, "shared_chat.db"), "db")

	if _, err := MigrateLegacy(oldRoot, newRoot, ""); err != nil {
		t.Fatalf("first MigrateLegacy: %v", err)
	}
	res, err := MigrateLegacy(oldRoot, newRoot, "")
	if err != nil {
		t.Fatalf("second MigrateLegacy: %v", err)
	}
	if res.Moved || res.Conflict {
		t.Fatalf("second call = %+v, want no-op", res)
	}
	if got := mustReadFile(t, filepath.Join(newRoot, "shared_chat.db")); got != "db" {
		t.Errorf("state after second call = %q, want db", got)
	}
}

func TestMigrateLegacyConcurrentCallsMoveOnce(t *testing.T) {
	base := t.TempDir()
	oldRoot := filepath.Join(base, LegacyRootDir)
	newRoot := filepath.Join(base, ".cortex", "sessions")
	writeTestFile(t, filepath.Join(oldRoot, "shared_chat.db"), "db")

	const callers = 8
	var wg sync.WaitGroup
	results := make([]Migration, callers)
	errs := make([]error, callers)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], errs[i] = MigrateLegacy(oldRoot, newRoot, "")
		}(i)
	}
	wg.Wait()

	moved := 0
	for i := range results {
		if errs[i] != nil {
			t.Fatalf("caller %d: %v", i, errs[i])
		}
		if results[i].Moved {
			moved++
		}
	}
	if moved != 1 {
		t.Fatalf("moved by %d callers, want exactly 1", moved)
	}
	if got := mustReadFile(t, filepath.Join(newRoot, "shared_chat.db")); got != "db" {
		t.Errorf("state = %q, want db", got)
	}
}

func TestMigrateDefaultResolvesRelativePaths(t *testing.T) {
	base := t.TempDir()
	t.Chdir(base)
	writeTestFile(t, filepath.Join(base, LegacyRootDir, "traces", "t.jsonl"), "trace")
	writeTestFile(t, filepath.Join(base, LegacyRootDir, "shared_chat.db"), "db")

	res, err := MigrateDefault()
	if err != nil {
		t.Fatalf("MigrateDefault: %v", err)
	}
	if !res.Moved {
		t.Fatal("Moved = false, want true")
	}
	mustNotExist(t, filepath.Join(base, LegacyRootDir))
	if got := mustReadFile(t, filepath.Join(base, SessionsDir, "shared_chat.db")); got != "db" {
		t.Errorf("migrated db = %q, want db", got)
	}
	if got := mustReadFile(t, filepath.Join(base, TracesDir, "t.jsonl")); got != "trace" {
		t.Errorf("migrated trace = %q, want trace", got)
	}
}

func TestMigrateLegacyRejectsNestedPaths(t *testing.T) {
	base := t.TempDir()
	oldRoot := filepath.Join(base, LegacyRootDir)
	writeTestFile(t, filepath.Join(oldRoot, "shared_chat.db"), "db")

	if _, err := MigrateLegacy(oldRoot, filepath.Join(oldRoot, "nested"), ""); err == nil {
		t.Fatal("migrating into the legacy subtree must fail")
	}
	if _, err := MigrateLegacy(filepath.Join(oldRoot, "nested"), oldRoot, ""); err == nil {
		t.Fatal("migrating out of the current root must fail")
	}
	if got := mustReadFile(t, filepath.Join(oldRoot, "shared_chat.db")); got != "db" {
		t.Errorf("state changed to %q", got)
	}
}
