package statedir

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// chmodDir makes dir read-only for the duration of the test. Directory write
// permission is the portable way to force MkdirAll/Rename failures without
// touching production semantics.
func chmodDir(t *testing.T, dir string) {
	t.Helper()
	if err := os.Chmod(dir, 0o500); err != nil { //nolint:gosec // test makes the directory unwritable on purpose.
		t.Fatalf("chmod %s: %v", dir, err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o750) }) //nolint:gosec // restores test-directory permissions.
}

func TestMigrateLegacyNoOpInputs(t *testing.T) {
	base := t.TempDir()
	oldRoot := filepath.Join(base, LegacyRootDir)
	writeTestFile(t, filepath.Join(oldRoot, "keep.db"), "db")

	tests := []struct {
		name             string
		old, new, traces string
	}{
		{"empty old", "", filepath.Join(base, "new"), ""},
		{"whitespace old", "   ", filepath.Join(base, "new"), ""},
		{"dot old", ".", filepath.Join(base, "new"), ""},
		{"empty new", oldRoot, "", ""},
		{"dot new", oldRoot, ".", ""},
		{"same root", oldRoot, oldRoot, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res, err := MigrateLegacy(tc.old, tc.new, tc.traces)
			if err != nil {
				t.Fatalf("MigrateLegacy: %v", err)
			}
			if res.Moved || res.Conflict {
				t.Fatalf("result = %+v, want no-op", res)
			}
		})
	}
	if got := mustReadFile(t, filepath.Join(oldRoot, "keep.db")); got != "db" {
		t.Fatalf("no-op calls mutated legacy state: %q", got)
	}
}

func TestMigrateLegacyRejectsLegacyRootThatIsNotADirectory(t *testing.T) {
	base := t.TempDir()
	oldRoot := filepath.Join(base, "legacy-file")
	writeTestFile(t, oldRoot, "not a dir")

	_, err := MigrateLegacy(oldRoot, filepath.Join(base, "new"), "")
	if err == nil {
		t.Fatal("expected an error for a regular-file legacy root")
	}
	if !errors.Is(err, fs.ErrInvalid) && !containsErr(err, "is not a directory") {
		t.Fatalf("error = %v, want a not-a-directory message", err)
	}
}

func TestMigrateLegacyStatLegacyError(t *testing.T) {
	base := t.TempDir()
	blocker := filepath.Join(base, "blocker")
	writeTestFile(t, blocker, "file")
	oldRoot := filepath.Join(blocker, "legacy") // ENOTDIR, not ErrNotExist

	_, err := MigrateLegacy(oldRoot, filepath.Join(base, "new"), "")
	if err == nil {
		t.Fatal("expected a stat error for a path below a regular file")
	}
	if !containsErr(err, "stat legacy root") {
		t.Fatalf("error = %v, want stat-legacy-root context", err)
	}
}

func TestMigrateLegacyStatCurrentRootError(t *testing.T) {
	base := t.TempDir()
	oldRoot := filepath.Join(base, LegacyRootDir)
	writeTestFile(t, filepath.Join(oldRoot, "keep.db"), "db")
	blocker := filepath.Join(base, "blocker")
	writeTestFile(t, blocker, "file")
	newRoot := filepath.Join(blocker, "sessions") // ENOTDIR, not ErrNotExist

	_, err := MigrateLegacy(oldRoot, newRoot, "")
	if err == nil {
		t.Fatal("expected a stat error for the current root")
	}
	if !containsErr(err, "stat current root") {
		t.Fatalf("error = %v, want stat-current-root context", err)
	}
	if got := mustReadFile(t, filepath.Join(oldRoot, "keep.db")); got != "db" {
		t.Fatalf("legacy state lost: %q", got)
	}
}

func TestMigrateLegacyMkdirFailure(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permission bits do not deny root")
	}
	base := t.TempDir()
	oldRoot := filepath.Join(base, LegacyRootDir)
	writeTestFile(t, filepath.Join(oldRoot, "keep.db"), "db")
	parent := filepath.Join(base, ".cortex")
	if err := os.MkdirAll(parent, 0o750); err != nil {
		t.Fatal(err)
	}
	chmodDir(t, parent)

	// The destination parent does not exist yet and cannot be created under a
	// read-only directory, so MkdirAll (not Rename) fails.
	_, err := MigrateLegacy(oldRoot, filepath.Join(parent, "missing", "sessions"), "")
	if err == nil {
		t.Fatal("expected MkdirAll to fail on a read-only parent")
	}
	if !containsErr(err, "create") {
		t.Fatalf("error = %v, want create context", err)
	}
	if got := mustReadFile(t, filepath.Join(oldRoot, "keep.db")); got != "db" {
		t.Fatalf("legacy state lost: %q", got)
	}
}

func TestMigrateLegacyRenameFailure(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permission bits do not deny root")
	}
	base := t.TempDir()
	oldRoot := filepath.Join(base, LegacyRootDir)
	writeTestFile(t, filepath.Join(oldRoot, "keep.db"), "db")
	parent := filepath.Join(base, ".cortex")
	if err := os.MkdirAll(parent, 0o750); err != nil {
		t.Fatal(err)
	}
	chmodDir(t, parent)

	// MkdirAll(parent) succeeds because it already exists; Rename then fails
	// with EACCES, which is not fs.ErrNotExist.
	_, err := MigrateLegacy(oldRoot, filepath.Join(parent, "sessions"), "")
	if err == nil {
		t.Fatal("expected Rename to fail on a read-only parent")
	}
	if !containsErr(err, "migrate") {
		t.Fatalf("error = %v, want migrate context", err)
	}
}

func TestHoistTracesEdges(t *testing.T) {
	base := t.TempDir()

	t.Run("missing source", func(t *testing.T) {
		if err := hoistTraces(filepath.Join(base, "absent"), filepath.Join(base, "traces")); err != nil {
			t.Fatalf("hoistTraces: %v", err)
		}
	})

	t.Run("source is a file", func(t *testing.T) {
		newRoot := filepath.Join(base, "root-file")
		writeTestFile(t, filepath.Join(newRoot, "traces"), "not a dir")
		if err := hoistTraces(newRoot, filepath.Join(base, "out")); err != nil {
			t.Fatalf("hoistTraces: %v", err)
		}
		if got := mustReadFile(t, filepath.Join(newRoot, "traces")); got != "not a dir" {
			t.Fatalf("source changed: %q", got)
		}
	})

	t.Run("stat source error", func(t *testing.T) {
		blocker := filepath.Join(base, "blocker")
		writeTestFile(t, blocker, "file")
		err := hoistTraces(blocker, filepath.Join(base, "out")) // blocker/traces -> ENOTDIR
		if err == nil || !containsErr(err, "stat migrated traces") {
			t.Fatalf("error = %v, want stat-migrated-traces context", err)
		}
	})

	t.Run("stat destination error", func(t *testing.T) {
		newRoot := filepath.Join(base, "src-root")
		writeTestFile(t, filepath.Join(newRoot, "traces", "t.jsonl"), "trace")
		blocker := filepath.Join(base, "dst-blocker")
		writeTestFile(t, blocker, "file")
		err := hoistTraces(newRoot, filepath.Join(blocker, "traces")) // ENOTDIR
		if err == nil || !containsErr(err, "stat current traces") {
			t.Fatalf("error = %v, want stat-current-traces context", err)
		}
	})

	t.Run("mkdir destination error", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("permission bits do not deny root")
		}
		newRoot := filepath.Join(base, "src-mkdir")
		writeTestFile(t, filepath.Join(newRoot, "traces", "t.jsonl"), "trace")
		dstParent := filepath.Join(base, "dst-parent")
		if err := os.MkdirAll(dstParent, 0o750); err != nil {
			t.Fatal(err)
		}
		chmodDir(t, dstParent)
		// A missing intermediate directory under a read-only parent makes
		// MkdirAll fail before Rename is attempted.
		err := hoistTraces(newRoot, filepath.Join(dstParent, "missing", "traces"))
		if err == nil || !containsErr(err, "create") {
			t.Fatalf("error = %v, want create context", err)
		}
	})

	t.Run("destination exists", func(t *testing.T) {
		newRoot := filepath.Join(base, "src-dst-exists")
		writeTestFile(t, filepath.Join(newRoot, "traces", "old.jsonl"), "old")
		dst := filepath.Join(base, "dst-exists")
		writeTestFile(t, filepath.Join(dst, "new.jsonl"), "new")
		if err := hoistTraces(newRoot, dst); err != nil {
			t.Fatalf("hoistTraces: %v", err)
		}
		if got := mustReadFile(t, filepath.Join(newRoot, "traces", "old.jsonl")); got != "old" {
			t.Fatalf("source moved on conflict: %q", got)
		}
	})
}

func TestHoistTracesRenameFailure(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permission bits do not deny root")
	}
	base := t.TempDir()
	newRoot := filepath.Join(base, "src-rename")
	writeTestFile(t, filepath.Join(newRoot, "traces", "t.jsonl"), "trace")
	dstParent := filepath.Join(base, "dst-parent")
	if err := os.MkdirAll(dstParent, 0o750); err != nil {
		t.Fatal(err)
	}
	chmodDir(t, dstParent)

	err := hoistTraces(newRoot, filepath.Join(dstParent, "traces"))
	if err == nil || !containsErr(err, "migrate traces") {
		t.Fatalf("error = %v, want migrate-traces context", err)
	}
}

func TestNested(t *testing.T) {
	sep := string(filepath.Separator)
	tests := []struct {
		name          string
		parent, child string
		want          bool
	}{
		{"equal", "a", "a", true},
		{"child", "a", filepath.Join("a", "b"), true},
		{"deep child", "a", filepath.Join("a", "b", "c"), true},
		{"sibling", "a", "b", false},
		{"parent outside child", filepath.Join("a", "b"), "a", false},
		{"prefix is not nesting", "a", "ab", false},
		{"dot dot child", "a", "..", false},
		{"relative vs absolute", "relative", sep + "absolute", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := nested(tc.parent, tc.child); got != tc.want {
				t.Fatalf("nested(%q, %q) = %v, want %v", tc.parent, tc.child, got, tc.want)
			}
		})
	}
}

func containsErr(err error, substr string) bool {
	return err != nil && strings.Contains(err.Error(), substr)
}
