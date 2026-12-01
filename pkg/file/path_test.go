package file

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveExistingPrefixExistingPath(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(target, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	got, err := ResolveExistingPrefix(target)
	if err != nil {
		t.Fatalf("ResolveExistingPrefix: %v", err)
	}
	want := mustResolveExisting(t, target)
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestResolveExistingPrefixMissingComponents(t *testing.T) {
	dir := t.TempDir()
	want := filepath.Join(mustResolveExisting(t, dir), "new", "nested", "a.txt")

	got, err := ResolveExistingPrefix(filepath.Join(dir, "new", "nested", "a.txt"))
	if err != nil {
		t.Fatalf("ResolveExistingPrefix: %v", err)
	}
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestResolveExistingPrefixRelative(t *testing.T) {
	dir := t.TempDir()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(wd) })

	got, err := ResolveExistingPrefix("x/y.txt")
	if err != nil {
		t.Fatalf("ResolveExistingPrefix: %v", err)
	}
	want := filepath.Join(mustResolveExisting(t, dir), "x", "y.txt")
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestResolveExistingPrefixResolvesSymlinkedDir(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	link := filepath.Join(root, "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	got, err := ResolveExistingPrefix(filepath.Join(link, "missing", "a.txt"))
	if err != nil {
		t.Fatalf("ResolveExistingPrefix: %v", err)
	}
	want := filepath.Join(mustResolveExisting(t, outside), "missing", "a.txt")
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestResolveExistingPrefixBrokenSymlink(t *testing.T) {
	root := t.TempDir()
	link := filepath.Join(root, "broken")
	if err := os.Symlink(filepath.Join(root, "does-not-exist"), link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	got, err := ResolveExistingPrefix(link)
	if err != nil {
		t.Fatalf("ResolveExistingPrefix: %v", err)
	}
	// A broken link resolves to itself; nothing can be reached through it.
	want := filepath.Join(mustResolveExisting(t, root), "broken")
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// mustResolveExisting resolves p (which must exist) for comparison; on macOS
// t.TempDir lives under a symlinked /var, so raw paths are not comparable.
func mustResolveExisting(t *testing.T, p string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", p, err)
	}
	return filepath.Clean(resolved)
}
