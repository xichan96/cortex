package pipeline

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestSecureSessionSpillWriterPermissions(t *testing.T) {
	root := t.TempDir()
	w := SecureSessionSpillWriter{Dir: root}
	path, err := w.Spill(context.Background(), &Call{ID: "call-1", Name: "Bash", SessionID: "sess/one"}, "hello")
	if err != nil {
		t.Fatalf("Spill: %v", err)
	}
	if !strings.HasPrefix(path, filepath.Join(root, "sess_one")+string(filepath.Separator)) {
		t.Fatalf("path = %q, want under the session directory", path)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "hello" {
		t.Fatalf("read spill = %q, %v", data, err)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("file perm = %o, want 600", perm)
		}
		dirInfo, err := os.Stat(filepath.Dir(path))
		if err != nil {
			t.Fatal(err)
		}
		if perm := dirInfo.Mode().Perm(); perm != 0o700 {
			t.Fatalf("dir perm = %o, want 700", perm)
		}
	}
}

func TestSecureSessionSpillWriterRandomNames(t *testing.T) {
	w := SecureSessionSpillWriter{Dir: t.TempDir()}
	call := &Call{ID: "same-call-id", Name: "Bash", SessionID: "s1"}
	first, err := w.Spill(context.Background(), call, "a")
	if err != nil {
		t.Fatal(err)
	}
	second, err := w.Spill(context.Background(), call, "b")
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatalf("two spills reused the path %q; names must be unpredictable", first)
	}
	if strings.Contains(filepath.Base(first), "same-call-id") {
		t.Fatalf("spill name %q leaks the tool call id", filepath.Base(first))
	}
}

func TestSecureSessionSpillWriterRemoteAndEmptyDir(t *testing.T) {
	if _, err := (SecureSessionSpillWriter{}).Spill(context.Background(), &Call{ID: "c"}, "x"); err == nil {
		t.Fatal("empty dir must fail so the pipeline falls back to truncation")
	}
	w := SecureSessionSpillWriter{
		Dir:    t.TempDir(),
		Remote: func(sessionID string) bool { return sessionID == "edge-1" },
	}
	if _, err := w.Spill(context.Background(), &Call{ID: "c", SessionID: "edge-1"}, "x"); err == nil {
		t.Fatal("remote session must fall back to truncation")
	}
}

func TestSecureSessionSpillWriterDoesNotFollowSymlink(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "s1")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// A symlink planted at every possible name is impractical; instead verify
	// the writer never writes through a symlinked session directory.
	target := filepath.Join(root, "elsewhere")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "s-linked")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	w := SecureSessionSpillWriter{Dir: root}
	path, err := w.Spill(context.Background(), &Call{ID: "c", SessionID: "s-linked"}, "x")
	if err == nil {
		t.Fatalf("spill wrote through the symlinked directory: %q", path)
	}
	if !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("error = %v, want a symlink rejection", err)
	}
}
