package factory

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCollectOutsideAbsPathsInsideWorkspace(t *testing.T) {
	root := t.TempDir()
	got, err := collectOutsideAbsPaths(root, "Read", map[string]interface{}{
		"file_path": filepath.Join(root, "sub", "a.txt"),
	})
	if err != nil {
		t.Fatalf("collectOutsideAbsPaths: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected no outside paths, got %v", got)
	}
}

func TestCollectOutsideAbsPathsResolvesSymlinks(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	got, err := collectOutsideAbsPaths(root, "Read", map[string]interface{}{
		"file_path": filepath.Join(root, "escape", "a.txt"),
	})
	if err != nil {
		t.Fatalf("collectOutsideAbsPaths: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("expected the symlink target to be reported as outside, got %v", got)
	}
}
