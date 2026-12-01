package fs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestSafePathAllowsInsideWorkspace(t *testing.T) {
	root := t.TempDir()
	want := filepath.Join(root, "sub", "a.txt")

	got, err := SafePath(context.Background(), root, filepath.Join("sub", "a.txt"))
	if err != nil {
		t.Fatalf("SafePath: %v", err)
	}
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestSafePathRejectsRelativeEscape(t *testing.T) {
	root := t.TempDir()

	_, err := SafePath(context.Background(), root, filepath.Join("..", "outside.txt"))
	if !errors.Is(err, ErrOutsideWorkspace) {
		t.Fatalf("expected ErrOutsideWorkspace, got %v", err)
	}
}

func TestSafePathRejectsAbsoluteEscape(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "a.txt")

	_, err := SafePath(context.Background(), root, outside)
	if !errors.Is(err, ErrOutsideWorkspace) {
		t.Fatalf("expected ErrOutsideWorkspace, got %v", err)
	}
}

func TestSafePathRejectsSymlinkEscape(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	// The requested path is lexically inside the workspace, but resolves
	// through the symlink to outside it.
	_, err := SafePath(context.Background(), root, filepath.Join("escape", "secret.txt"))
	if !errors.Is(err, ErrOutsideWorkspace) {
		t.Fatalf("expected ErrOutsideWorkspace, got %v", err)
	}
}

func TestSafePathAllowsSymlinkInsideWorkspace(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "real"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "real"), filepath.Join(root, "link")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	if _, err := SafePath(context.Background(), root, filepath.Join("link", "a.txt")); err != nil {
		t.Fatalf("SafePath: %v", err)
	}
}

func TestSafePathAllowsInsideSymlinkedWorkspace(t *testing.T) {
	root := t.TempDir()
	linkParent := t.TempDir()
	link := filepath.Join(linkParent, "workspace")
	if err := os.Symlink(root, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	if _, err := SafePath(context.Background(), link, "a.txt"); err != nil {
		t.Fatalf("SafePath: %v", err)
	}
}

func TestSafePathAllowsApprovedPathOutside(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "a.txt")
	ctx := ContextWithApprovedPath(context.Background(), outside)

	got, err := SafePath(ctx, root, outside)
	if err != nil {
		t.Fatalf("SafePath: %v", err)
	}
	if got != outside {
		t.Fatalf("got %q, want %q", got, outside)
	}
}
