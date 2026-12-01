package workspace

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func newTestService(t *testing.T) (*Service, string) {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "hello.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	return New(Options{Root: root}), root
}

func TestListReadSaveAndTraversal(t *testing.T) {
	svc, root := newTestService(t)
	ctx := context.Background()

	entries, err := svc.List(ctx, "u", "c", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries.Entries) != 2 || entries.Entries[0].Name != "sub" {
		t.Fatalf("entries = %+v", entries.Entries)
	}
	file, err := svc.Read(ctx, "u", "c", "hello.txt")
	if err != nil || file.Content != "hello" {
		t.Fatalf("read = %+v, %v", file, err)
	}
	saved, err := svc.Save(ctx, "u", "c", "hello.txt", "world", file.Mtime)
	if err != nil || saved.Size != 5 {
		t.Fatalf("save = %+v, %v", saved, err)
	}
	if _, err := svc.Save(ctx, "u", "c", "hello.txt", "stale", saved.Mtime-1); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale save err = %v", err)
	}
	if _, err := svc.Read(ctx, "u", "c", "../outside"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("traversal err = %v", err)
	}
	if _, err := svc.Read(ctx, "u", "c", InternalDir); !errors.Is(err, ErrInvalid) {
		t.Fatalf("internal dir err = %v", err)
	}

	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret"), filepath.Join(root, "escape")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := svc.Read(ctx, "u", "c", "escape"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("symlink escape err = %v", err)
	}
}

func TestUploadMkdirMoveDelete(t *testing.T) {
	svc, root := newTestService(t)
	ctx := context.Background()

	uploaded, err := svc.Upload(ctx, "u", "c1", "", "report.md", 4, bytes.NewReader([]byte("data")))
	if err != nil {
		t.Fatal(err)
	}
	if uploaded.Path == "" || uploaded.Name != "report.md" {
		t.Fatalf("upload = %+v", uploaded)
	}
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(uploaded.Path))); err != nil {
		t.Fatalf("uploaded file missing: %v", err)
	}
	small := New(Options{Root: root, UploadLimit: 1})
	if _, err := small.Upload(ctx, "u", "c1", "", "big", 1, bytes.NewReader([]byte("too large"))); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("oversize err = %v", err)
	}

	if _, err := svc.Mkdir(ctx, "u", "c1", "docs"); err != nil {
		t.Fatal(err)
	}
	moved, err := svc.Move(ctx, "u", "c1", uploaded.Path, "docs")
	if err != nil || moved.Path != "docs/"+filepath.Base(uploaded.Path) {
		t.Fatalf("move = %+v, %v", moved, err)
	}
	trashed, err := svc.Delete(ctx, "u", "c1", moved.Path)
	if err != nil || trashed.TrashPath == "" {
		t.Fatalf("delete = %+v, %v", trashed, err)
	}
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(trashed.TrashPath))); err != nil {
		t.Fatalf("trash entry missing: %v", err)
	}
}
