package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

var errDenied = errors.New("denied")

func mustWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRootAndOptions(t *testing.T) {
	root := t.TempDir()
	svc := New(Options{Root: root})
	got, err := svc.Root()
	if err != nil {
		t.Fatalf("Root: %v", err)
	}
	want, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("Root = %q, want %q", got, want)
	}

	// Empty/whitespace roots are unavailable.
	if _, err := New(Options{Root: "   "}).Root(); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("blank root err = %v", err)
	}
	if _, err := New(Options{Root: filepath.Join(root, "missing")}).Root(); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("missing root err = %v", err)
	}
}

func TestAuthorizeErrorsPropagate(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "a.txt"), "x")
	svc := New(Options{
		Root:      root,
		Authorize: func(context.Context, string, string) error { return errDenied },
	})
	ctx := context.Background()
	ops := map[string]func() error{
		"List":         func() error { _, err := svc.List(ctx, "u", "c", "", ""); return err },
		"Read":         func() error { _, err := svc.Read(ctx, "u", "c", "a.txt"); return err },
		"OpenDownload": func() error { _, _, _, err := svc.OpenDownload(ctx, "u", "c", "a.txt"); return err },
		"Save":         func() error { _, err := svc.Save(ctx, "u", "c", "a.txt", "y", 0); return err },
		"Mkdir":        func() error { _, err := svc.Mkdir(ctx, "u", "c", "d"); return err },
		"Rename":       func() error { _, err := svc.Rename(ctx, "u", "c", "a.txt", "b.txt"); return err },
		"Move":         func() error { _, err := svc.Move(ctx, "u", "c", "a.txt", "d"); return err },
		"Delete":       func() error { _, err := svc.Delete(ctx, "u", "c", "a.txt"); return err },
		"ListDirs":     func() error { _, err := svc.ListDirs(ctx, "u", "c", ""); return err },
		"Upload": func() error {
			_, err := svc.Upload(ctx, "u", "c", "", "f", 1, strings.NewReader("x"))
			return err
		},
	}
	for name, fn := range ops {
		if err := fn(); !errors.Is(err, errDenied) {
			t.Errorf("%s err = %v, want denied", name, err)
		}
	}
}

func TestPathHelpers(t *testing.T) {
	normalize := map[string]string{
		"":        "",
		"  ":      "",
		"/a/b":    "a/b",
		"./a":     "a",
		"a/../b":  "b",
		".":       "",
		"a/":      "a",
		"a//b///": "a/b",
	}
	for in, want := range normalize {
		if got := normalizePath(in); got != want {
			t.Errorf("normalizePath(%q) = %q, want %q", in, got, want)
		}
	}

	hidden := map[string]bool{
		".cortex":      true,
		"a/.trash/b":   true,
		".trash":       true,
		"a/b":          false,
		"cortex":       false,
		"a/.cortexx/b": false,
		"":             false,
	}
	for in, want := range hidden {
		if got := pathHidden(in); got != want {
			t.Errorf("pathHidden(%q) = %v, want %v", in, got, want)
		}
	}

	names := map[string]bool{
		"a.txt": true, "sub": true,
		"": false, ".": false, "..": false,
		InternalDir: false, TrashDir: false,
		"a/b": false, `a\b`: false, "a\x01": false, "a\x7f": false,
	}
	for in, want := range names {
		if got := validName(in); got != want {
			t.Errorf("validName(%q) = %v, want %v", in, got, want)
		}
	}

	if !hasControlRunes("a\nb") || hasControlRunes("plain") {
		t.Fatal("hasControlRunes mismatch")
	}

	if sourceFor("uploads/x") != "upload" || sourceFor("uploads") != "workspace" || sourceFor("other") != "workspace" {
		t.Fatal("sourceFor mismatch")
	}

	if !within("/a", "/a") || !within("/a", "/a/b") {
		t.Fatal("within should accept root and children")
	}
	if within("/a", "/ab") || within("/a", "/b") {
		t.Fatal("within accepted an unrelated path")
	}

	if got, ok := resolveInRoot("/root", ""); !ok || got != "/root" {
		t.Fatalf("resolveInRoot empty = %q, %v", got, ok)
	}
	if _, ok := resolveInRoot("/root", "../escape"); ok {
		t.Fatal("resolveInRoot accepted traversal")
	}
}

func TestTrimContent(t *testing.T) {
	if got := TrimContent([]byte("abc"), 10); string(got) != "abc" {
		t.Fatalf("under limit = %q", got)
	}
	if got := TrimContent([]byte("abcdef"), 3); string(got) != "abc" {
		t.Fatalf("cut = %q", got)
	}
	// Multi-byte rune straddling the limit is not split.
	data := []byte("中中中") // 3 bytes each
	if got := TrimContent(data, 4); string(got) != "中" {
		t.Fatalf("utf8 cut = %q", got)
	}
	if got := TrimContent(data, 0); len(got) != 0 {
		t.Fatalf("zero limit = %q", got)
	}
}

func TestEntryOfAndUploadsDirFor(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "f"), "12345")
	fi, _ := os.Stat(filepath.Join(dir, "f"))
	e := entryOf("uploads/f", "f", fi)
	if e.Kind != "file" || e.Size != 5 || e.Source != "upload" || e.Path != "uploads/f" {
		t.Fatalf("entry = %+v", e)
	}
	di, _ := os.Stat(dir)
	dirEntry := entryOf("sub", "sub", di)
	if dirEntry.Kind != "dir" || dirEntry.Size != 0 || dirEntry.Source != "workspace" {
		t.Fatalf("dir entry = %+v", dirEntry)
	}

	if got := UploadsDirFor("conv 1"); got != "uploads/conv 1" {
		t.Fatalf("UploadsDirFor = %q", got)
	}
	if got := UploadsDirFor(".."); got != "uploads/unknown" {
		t.Fatalf("UploadsDirFor(..) = %q", got)
	}
}

func TestSafeSegment(t *testing.T) {
	cases := map[string]string{
		"abc":          "abc",
		"a/b":          "b",
		"  spaced  ":   "spaced",
		"a<>:\"\\|?*b": "a________b",
		"..":           "unknown",
		".":            "unknown",
		"":             "unknown",
		"a\x01b":       "a_b",
		".hidden.":     "hidden",
	}
	for in, want := range cases {
		if got := SafeSegment(in); got != want {
			t.Errorf("SafeSegment(%q) = %q, want %q", in, got, want)
		}
	}

	// Long names keep their extension while being capped.
	longName := strings.Repeat("x", MaxUploadNameRunes+20) + ".md"
	got := sanitizeName(longName)
	if len([]rune(got)) > MaxUploadNameRunes || !strings.HasSuffix(got, ".md") {
		t.Fatalf("sanitizeName long = %q (%d runes)", got, len([]rune(got)))
	}
	// Extension longer than the cap: hard cut, no extension preserved.
	longExt := strings.Repeat("y", MaxUploadNameRunes+5)
	got = sanitizeName(longExt)
	if len([]rune(got)) != MaxUploadNameRunes {
		t.Fatalf("sanitizeName long ext = %q (%d)", got, len([]rune(got)))
	}
	// Short names are untouched.
	if got := sanitizeName("a.txt"); got != "a.txt" {
		t.Fatalf("sanitizeName short = %q", got)
	}
}

func TestListEdges(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "hello.txt"), "hi")
	mustWrite(t, filepath.Join(root, "sub", "inner.txt"), "in")
	mustWrite(t, filepath.Join(root, "Alpha.txt"), "A")
	mustWrite(t, filepath.Join(root, InternalDir, "state"), "s")
	mustWrite(t, filepath.Join(root, TrashDir, "old"), "o")
	// Symlinks: inside, outside, broken, and hidden-target.
	inside := filepath.Join(root, "sub", "target.txt")
	mustWrite(t, inside, "t")
	if err := os.Symlink(inside, filepath.Join(root, "link_in")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(root, "link_out")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "no-such"), filepath.Join(root, "link_broken")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, InternalDir, "state"), filepath.Join(root, "link_hidden")); err != nil {
		t.Fatal(err)
	}

	svc := New(Options{Root: root})
	ctx := context.Background()
	entries, err := svc.List(ctx, "u", "c", "", "")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	names := map[string]bool{}
	for _, e := range entries.Entries {
		names[e.Name] = true
	}
	for _, want := range []string{"hello.txt", "sub", "Alpha.txt", "link_in"} {
		if !names[want] {
			t.Errorf("missing %q in %v", want, names)
		}
	}
	for _, absent := range []string{InternalDir, TrashDir, "link_out", "link_broken", "link_hidden"} {
		if names[absent] {
			t.Errorf("unexpected entry %q", absent)
		}
	}
	// Case-insensitive name ordering: Alpha before hello; dirs first.
	if entries.Entries[0].Name != "sub" {
		t.Fatalf("dirs must sort first: %+v", entries.Entries)
	}
	if entries.Parent != nil {
		t.Fatalf("root parent = %v", *entries.Parent)
	}

	// Filter narrows by name (case-insensitive).
	filtered, err := svc.List(ctx, "u", "c", "", "HELLO")
	if err != nil {
		t.Fatal(err)
	}
	if len(filtered.Entries) != 1 || filtered.Entries[0].Name != "hello.txt" {
		t.Fatalf("filtered = %+v", filtered.Entries)
	}

	// Subdirectory listing carries its parent and full rel paths.
	sub, err := svc.List(ctx, "u", "c", "sub", "")
	if err != nil {
		t.Fatal(err)
	}
	if sub.Path != "sub" || sub.Parent == nil || *sub.Parent != "" {
		t.Fatalf("sub = %+v", sub)
	}
	if len(sub.Entries) != 2 || sub.Entries[0].Path != "sub/inner.txt" {
		t.Fatalf("sub entries = %+v", sub.Entries)
	}

	// ListLimit truncates.
	limited := New(Options{Root: root, ListLimit: 1})
	got, err := limited.List(ctx, "u", "c", "", "")
	if err != nil || len(got.Entries) != 1 {
		t.Fatalf("limited = %+v, %v", got, err)
	}

	// A file is not listable.
	if _, err := svc.List(ctx, "u", "c", "hello.txt", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("file list err = %v", err)
	}
}

func TestReadEdges(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o750); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(root, "text.txt"), "hello world")
	mustWrite(t, filepath.Join(root, "nul.bin"), "a\x00b")
	mustWrite(t, filepath.Join(root, "bad.bin"), string([]byte{0xff, 0xfe}))
	svc := New(Options{Root: root})
	ctx := context.Background()

	f, err := svc.Read(ctx, "u", "c", "text.txt")
	if err != nil || f.Content != "hello world" || f.Binary || f.Truncated {
		t.Fatalf("read = %+v, %v", f, err)
	}
	if f.Name != "text.txt" || f.Path != "text.txt" || f.Size != 11 {
		t.Fatalf("metadata = %+v", f)
	}

	nul, err := svc.Read(ctx, "u", "c", "nul.bin")
	if err != nil || !nul.Binary || nul.Content != "" {
		t.Fatalf("nul read = %+v, %v", nul, err)
	}
	bad, err := svc.Read(ctx, "u", "c", "bad.bin")
	if err != nil || !bad.Binary {
		t.Fatalf("bad utf8 = %+v, %v", bad, err)
	}

	small := New(Options{Root: root, ReadLimit: 3})
	trunc, err := small.Read(ctx, "u", "c", "text.txt")
	if err != nil || !trunc.Truncated || trunc.Content != "hel" {
		t.Fatalf("truncated read = %+v, %v", trunc, err)
	}

	if _, err := svc.Read(ctx, "u", "c", "sub"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("dir read err = %v", err)
	}
	if _, err := svc.Read(ctx, "u", "c", "missing"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("missing read err = %v", err)
	}
}

func TestOpenDownload(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o750); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(root, "dl.txt"), "download-body")
	svc := New(Options{Root: root})
	ctx := context.Background()

	rc, name, size, err := svc.OpenDownload(ctx, "u", "c", "dl.txt")
	if err != nil {
		t.Fatalf("OpenDownload: %v", err)
	}
	defer func() { _ = rc.Close() }()
	data, _ := io.ReadAll(rc)
	if name != "dl.txt" || size != int64(len("download-body")) || string(data) != "download-body" {
		t.Fatalf("name=%q size=%d data=%q", name, size, data)
	}

	if _, _, _, err := svc.OpenDownload(ctx, "u", "c", "missing"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("missing err = %v", err)
	}
	if _, _, _, err := svc.OpenDownload(ctx, "u", "c", "sub"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("dir err = %v", err)
	}

	small := New(Options{Root: root, DownloadLimit: 2})
	if _, _, _, err := small.OpenDownload(ctx, "u", "c", "dl.txt"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("over-limit err = %v", err)
	}
}

func TestSaveEdges(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o750); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(root, "s.txt"), "old")
	mustWrite(t, filepath.Join(root, "binary.txt"), string([]byte{0x00, 'x'}))
	mustWrite(t, filepath.Join(root, "big.txt"), strings.Repeat("b", 100))
	svc := New(Options{Root: root})
	ctx := context.Background()

	base, err := svc.Read(ctx, "u", "c", "s.txt")
	if err != nil {
		t.Fatal(err)
	}
	saved, err := svc.Save(ctx, "u", "c", "s.txt", "new content", base.Mtime)
	if err != nil || saved.Size != int64(len("new content")) {
		t.Fatalf("save = %+v, %v", saved, err)
	}
	if _, err := svc.Save(ctx, "u", "c", "s.txt", "stale", saved.Mtime-1); !errors.Is(err, ErrConflict) {
		t.Fatalf("conflict err = %v", err)
	}

	if _, err := svc.Save(ctx, "u", "c", "missing.txt", "x", 0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("missing err = %v", err)
	}
	if _, err := svc.Save(ctx, "u", "c", "binary.txt", "x", 0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("binary err = %v", err)
	}
	if _, err := svc.Save(ctx, "u", "c", "sub", "x", 0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("dir err = %v", err)
	}

	small := New(Options{Root: root, SaveLimit: 5})
	if _, err := small.Save(ctx, "u", "c", "s.txt", "0123456789", saved.Mtime); !errors.Is(err, ErrInvalid) {
		t.Fatalf("oversize content err = %v", err)
	}
	if _, err := small.Save(ctx, "u", "c", "big.txt", "ok", 0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("oversize existing err = %v", err)
	}
}

func TestMkdirEdges(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "file.txt"), "x")
	svc := New(Options{Root: root})
	ctx := context.Background()

	entry, err := svc.Mkdir(ctx, "u", "c", "docs")
	if err != nil || entry.Kind != "dir" || entry.Path != "docs" {
		t.Fatalf("mkdir = %+v, %v", entry, err)
	}
	nested, err := svc.Mkdir(ctx, "u", "c", "docs/deep")
	if err != nil || nested.Path != "docs/deep" {
		t.Fatalf("nested mkdir = %+v, %v", nested, err)
	}
	if _, err := svc.Mkdir(ctx, "u", "c", "docs"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("existing err = %v", err)
	}
	if _, err := svc.Mkdir(ctx, "u", "c", "nodir/kid"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("missing parent err = %v", err)
	}
	if _, err := svc.Mkdir(ctx, "u", "c", "file.txt/kid"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("parent-is-file err = %v", err)
	}
	if _, err := svc.Mkdir(ctx, "u", "c", "."); !errors.Is(err, ErrInvalid) {
		t.Fatalf("root mkdir err = %v", err)
	}
}

func TestRenameEdges(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "a.txt"), "a")
	mustWrite(t, filepath.Join(root, "sub", "b.txt"), "b")
	mustWrite(t, filepath.Join(root, "exists.txt"), "e")
	svc := New(Options{Root: root})
	ctx := context.Background()

	renamed, err := svc.Rename(ctx, "u", "c", "a.txt", "renamed.txt")
	if err != nil || renamed.Path != "renamed.txt" || renamed.Name != "renamed.txt" {
		t.Fatalf("rename = %+v, %v", renamed, err)
	}
	subRenamed, err := svc.Rename(ctx, "u", "c", "sub/b.txt", "c.txt")
	if err != nil || subRenamed.Path != "sub/c.txt" {
		t.Fatalf("sub rename = %+v, %v", subRenamed, err)
	}

	if _, err := svc.Rename(ctx, "u", "c", "sub/c.txt", "bad/name"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid name err = %v", err)
	}
	if _, err := svc.Rename(ctx, "u", "c", "sub/c.txt", ".."); !errors.Is(err, ErrInvalid) {
		t.Fatalf("dotdot name err = %v", err)
	}
	if _, err := svc.Rename(ctx, "u", "c", "renamed.txt", "exists.txt"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("existing target err = %v", err)
	}
	if _, err := svc.Rename(ctx, "u", "c", "", "x"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("root source err = %v", err)
	}
	if _, err := svc.Rename(ctx, "u", "c", "missing.txt", "x.txt"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("missing source err = %v", err)
	}
}

func TestMoveEdges(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "file.txt"), "f")
	mustWrite(t, filepath.Join(root, "dest", "existing.txt"), "x")
	mustWrite(t, filepath.Join(root, "dir", "inner.txt"), "i")
	mustWrite(t, filepath.Join(root, "dest", "dir2", "keep.txt"), "k")
	svc := New(Options{Root: root})
	ctx := context.Background()

	moved, err := svc.Move(ctx, "u", "c", "file.txt", "dest")
	if err != nil || moved.Path != "dest/file.txt" {
		t.Fatalf("move = %+v, %v", moved, err)
	}
	// Moving a directory into another directory works.
	movedDir, err := svc.Move(ctx, "u", "c", "dir", "dest")
	if err != nil || movedDir.Path != "dest/dir" {
		t.Fatalf("move dir = %+v, %v", movedDir, err)
	}

	// Destination is a file, not a directory.
	if _, err := svc.Move(ctx, "u", "c", "dest/file.txt", "dest/existing.txt"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("dest-not-dir err = %v", err)
	}
	// Moving into itself.
	if _, err := svc.Move(ctx, "u", "c", "dest/dir", "dest/dir"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("into self err = %v", err)
	}
	// Moving a directory into its own child.
	if err := os.MkdirAll(filepath.Join(root, "dest", "dir", "inner"), 0o750); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Move(ctx, "u", "c", "dest/dir", "dest/dir/inner"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("into child err = %v", err)
	}
	// An existing entry with the same name in the destination blocks the move.
	if _, err := svc.Move(ctx, "u", "c", "dest/file.txt", "dest"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("duplicate name err = %v", err)
	}
	if _, err := svc.Move(ctx, "u", "c", "", "dest"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("root move err = %v", err)
	}
	if _, err := svc.Move(ctx, "u", "c", "dest/file.txt", "missing"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("missing dest err = %v", err)
	}
}

func TestDeleteEdges(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "gone.txt"), "x")
	mustWrite(t, filepath.Join(root, "dir", "inner.txt"), "y")
	svc := New(Options{Root: root})
	ctx := context.Background()

	trashed, err := svc.Delete(ctx, "u", "c", "gone.txt")
	if err != nil {
		t.Fatalf("delete: %v", err)
	}
	if trashed.Path != "gone.txt" || !strings.HasPrefix(trashed.TrashPath, TrashDir+"/") {
		t.Fatalf("trash = %+v", trashed)
	}
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(trashed.TrashPath))); err != nil {
		t.Fatalf("trash entry missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "gone.txt")); !os.IsNotExist(err) {
		t.Fatalf("source still present: %v", err)
	}

	dirTrash, err := svc.Delete(ctx, "u", "c", "dir")
	if err != nil || dirTrash.Path != "dir" {
		t.Fatalf("delete dir = %+v, %v", dirTrash, err)
	}

	if _, err := svc.Delete(ctx, "u", "c", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("root delete err = %v", err)
	}
	if _, err := svc.Delete(ctx, "u", "c", "missing"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("missing delete err = %v", err)
	}
}

func TestListDirs(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "top.txt"), "x")
	mustWrite(t, filepath.Join(root, "beta", "b.txt"), "b")
	mustWrite(t, filepath.Join(root, "alpha", "a.txt"), "a")
	mustWrite(t, filepath.Join(root, UploadsDir, "conv", "up.txt"), "u")
	mustWrite(t, filepath.Join(root, InternalDir, "state"), "s")
	mustWrite(t, filepath.Join(root, "alpha", "deep", "d.txt"), "d")
	svc := New(Options{Root: root})
	ctx := context.Background()

	entries, err := svc.ListDirs(ctx, "u", "c", "")
	if err != nil {
		t.Fatalf("ListDirs: %v", err)
	}
	names := []string{}
	for _, e := range entries.Entries {
		if e.Kind != "dir" {
			t.Fatalf("non-dir entry: %+v", e)
		}
		names = append(names, e.Name)
	}
	// alpha/beta sorted; uploads hidden at root; files and .cortex skipped.
	if len(names) != 2 || names[0] != "alpha" || names[1] != "beta" {
		t.Fatalf("root dirs = %v", names)
	}

	sub, err := svc.ListDirs(ctx, "u", "c", "alpha")
	if err != nil {
		t.Fatalf("ListDirs(alpha): %v", err)
	}
	if sub.Path != "alpha" || len(sub.Entries) != 1 || sub.Entries[0].Path != "alpha/deep" {
		t.Fatalf("alpha dirs = %+v", sub)
	}
	if sub.Parent == nil || *sub.Parent != "" {
		t.Fatalf("parent = %v", sub.Parent)
	}

	if _, err := svc.ListDirs(ctx, "u", "c", "top.txt"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("file ListDirs err = %v", err)
	}

	limited := New(Options{Root: root, ListLimit: 1})
	got, err := limited.ListDirs(ctx, "u", "c", "")
	if err != nil || len(got.Entries) != 1 {
		t.Fatalf("limited = %+v, %v", got, err)
	}

	// uploads is only hidden at the top level; inside it is visible.
	up, err := svc.ListDirs(ctx, "u", "c", UploadsDir)
	if err != nil || len(up.Entries) != 1 || up.Entries[0].Path != "uploads/conv" {
		t.Fatalf("uploads dirs = %+v, %v", up, err)
	}
}

func TestUploadEdges(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "docs", "existing.txt"), "e")
	svc := New(Options{Root: root})
	ctx := context.Background()

	// Explicit destination directory.
	up, err := svc.Upload(ctx, "u", "c", "docs", "new.txt", 4, strings.NewReader("data"))
	if err != nil || !strings.HasPrefix(up.Path, "docs/") || !strings.HasSuffix(up.Path, "-new.txt") ||
		up.Name != "new.txt" || up.Size != 4 {
		t.Fatalf("upload explicit = %+v, %v", up, err)
	}
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(up.Path))); err != nil {
		t.Fatalf("explicit upload missing: %v", err)
	}

	// Default destination creates uploads/<conv> on demand.
	up2, err := svc.Upload(ctx, "u", "conv-2", "", "a.txt", 1, strings.NewReader("x"))
	if err != nil || !strings.HasPrefix(up2.Path, UploadsDirFor("conv-2")+"/") {
		t.Fatalf("upload default = %+v, %v", up2, err)
	}

	// Same filename twice gets unique stored names.
	first, err := svc.Upload(ctx, "u", "dup", "", "same.txt", 1, strings.NewReader("1"))
	if err != nil {
		t.Fatal(err)
	}
	second, err := svc.Upload(ctx, "u", "dup", "", "same.txt", 1, strings.NewReader("2"))
	if err != nil {
		t.Fatal(err)
	}
	if first.Path == second.Path {
		t.Fatalf("duplicate stored path %q", first.Path)
	}
	for _, u := range []*Uploaded{first, second} {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(u.Path))); err != nil {
			t.Fatalf("uploaded file %q missing: %v", u.Path, err)
		}
	}

	// Declared size over the limit is rejected before reading.
	small := New(Options{Root: root, UploadLimit: 3})
	if _, err := small.Upload(ctx, "u", "c", "", "big", 4, strings.NewReader("x")); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("declared oversize err = %v", err)
	}
	// Actual bytes over the limit (size under-reported) also fail and clean up.
	if _, err := small.Upload(ctx, "u", "mis", "", "f", 1, strings.NewReader("0123456789")); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("actual oversize err = %v", err)
	}
	dirEntries, err := os.ReadDir(filepath.Join(root, UploadsDir, "mis"))
	if err != nil {
		t.Fatal(err)
	}
	if len(dirEntries) != 0 {
		t.Fatalf("partial upload not cleaned: %v", dirEntries)
	}

	// Invalid destination paths.
	if _, err := svc.Upload(ctx, "u", "c", "../escape", "x", 1, strings.NewReader("x")); !errors.Is(err, ErrInvalid) {
		t.Fatalf("escape dir err = %v", err)
	}
	if _, err := svc.Upload(ctx, "u", "c", "docs/new.txt", "x", 1, strings.NewReader("x")); !errors.Is(err, ErrInvalid) {
		t.Fatalf("file dest err = %v", err)
	}

	// Reader errors surface as ErrUnavailable.
	if _, err := svc.Upload(ctx, "u", "c", "", "f", 1, errReader{}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("reader error = %v", err)
	}

	// Filenames are sanitized.
	weird, err := svc.Upload(ctx, "u", "san", "", "..", 1, strings.NewReader("x"))
	if err != nil || weird.Name != "unknown" {
		t.Fatalf("sanitized name = %+v, %v", weird, err)
	}

	// Invalid workspace root.
	if _, err := New(Options{Root: ""}).Upload(ctx, "u", "c", "", "x", 1, strings.NewReader("x")); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("rootless upload err = %v", err)
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("read failed") }

func TestUploadConcurrent(t *testing.T) {
	root := t.TempDir()
	svc := New(Options{Root: root})
	ctx := context.Background()

	const workers = 8
	var wg sync.WaitGroup
	errs := make(chan error, workers*2)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			name := fmt.Sprintf("file-%d.txt", i)
			if _, err := svc.Upload(ctx, "u", "shared", "", name, 4, strings.NewReader("data")); err != nil {
				errs <- fmt.Errorf("upload %d: %w", i, err)
				return
			}
			if _, err := svc.List(ctx, "u", "shared", UploadsDirFor("shared"), ""); err != nil {
				errs <- fmt.Errorf("list %d: %w", i, err)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}

	entries, err := svc.List(ctx, "u", "shared", UploadsDirFor("shared"), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries.Entries) != workers {
		t.Fatalf("uploaded %d files, want %d", len(entries.Entries), workers)
	}
}

func TestCleanupUploads(t *testing.T) {
	now := time.Now()
	old := now.Add(-2 * time.Hour)
	fresh := now.Add(-time.Minute)

	if got := CleanupUploads("", time.Hour, now); got != 0 {
		t.Fatalf("empty root = %d", got)
	}
	if got := CleanupUploads(t.TempDir(), 0, now); got != 0 {
		t.Fatalf("non-positive retention = %d", got)
	}
	if got := CleanupUploads(t.TempDir(), time.Hour, now); got != 0 {
		t.Fatalf("missing uploads dir = %d", got)
	}

	root := t.TempDir()
	uploads := filepath.Join(root, UploadsDir)

	// A top-level stale file is removed; a fresh one survives.
	topOld := filepath.Join(uploads, "top-old.txt")
	topFresh := filepath.Join(uploads, "top-fresh.txt")
	mustWrite(t, topOld, "o")
	mustWrite(t, topFresh, "f")
	if err := os.Chtimes(topOld, old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(topFresh, fresh, fresh); err != nil {
		t.Fatal(err)
	}

	// conv1 keeps a fresh file, so its directory survives; an expired file is
	// still removed. A nested directory inside it is skipped entirely.
	conv1 := filepath.Join(uploads, "conv1")
	conv1Old := filepath.Join(conv1, "old.txt")
	conv1Fresh := filepath.Join(conv1, "fresh.txt")
	mustWrite(t, conv1Old, "o")
	mustWrite(t, conv1Fresh, "f")
	mustWrite(t, filepath.Join(conv1, "nested", "n.txt"), "n")
	if err := os.Chtimes(conv1Old, old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(conv1Fresh, fresh, fresh); err != nil {
		t.Fatal(err)
	}

	// conv2 only has an expired file: its directory is removed too.
	conv2 := filepath.Join(uploads, "conv2")
	conv2Old := filepath.Join(conv2, "old.txt")
	mustWrite(t, conv2Old, "o")
	if err := os.Chtimes(conv2Old, old, old); err != nil {
		t.Fatal(err)
	}

	removed := CleanupUploads(root, time.Hour, now)
	if removed != 3 {
		t.Fatalf("removed = %d, want 3", removed)
	}
	for _, path := range []string{topOld, conv1Old, conv2Old} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("%s should be removed", path)
		}
	}
	for _, path := range []string{topFresh, conv1Fresh, filepath.Join(conv1, "nested", "n.txt")} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("%s should survive: %v", path, err)
		}
	}
	if _, err := os.Stat(conv2); !os.IsNotExist(err) {
		t.Errorf("empty conv2 dir should be removed")
	}
	if _, err := os.Stat(conv1); err != nil {
		t.Errorf("conv1 should survive: %v", err)
	}
}

func TestCleanupTrash(t *testing.T) {
	now := time.Now()
	old := now.Add(-2 * time.Hour)
	fresh := now.Add(-time.Minute)

	if got := CleanupTrash("", time.Hour, now); got != 0 {
		t.Fatalf("empty root = %d", got)
	}
	if got := CleanupTrash(t.TempDir(), 0, now); got != 0 {
		t.Fatalf("non-positive retention = %d", got)
	}
	if got := CleanupTrash(t.TempDir(), time.Hour, now); got != 0 {
		t.Fatalf("missing trash = %d", got)
	}

	root := t.TempDir()
	trash := filepath.Join(root, TrashDir)
	oldFile := filepath.Join(trash, "old.txt")
	freshFile := filepath.Join(trash, "fresh.txt")
	oldDir := filepath.Join(trash, "old-dir", "inner.txt")
	freshDir := filepath.Join(trash, "fresh-dir", "inner.txt")
	mustWrite(t, oldFile, "o")
	mustWrite(t, freshFile, "f")
	mustWrite(t, oldDir, "o")
	mustWrite(t, freshDir, "f")
	// TrashEntryExpired walks the entry, so the directory's own mtime must be
	// old too for the whole entry to count as expired.
	for _, p := range []string{oldFile, oldDir, filepath.Dir(oldDir)} {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{freshFile, freshDir} {
		if err := os.Chtimes(p, fresh, fresh); err != nil {
			t.Fatal(err)
		}
	}

	removed := CleanupTrash(root, time.Hour, now)
	if removed != 2 {
		t.Fatalf("removed = %d, want 2", removed)
	}
	for _, p := range []string{oldFile, filepath.Dir(oldDir)} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s should be removed", p)
		}
	}
	for _, p := range []string{freshFile, filepath.Dir(freshDir)} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s should survive: %v", p, err)
		}
	}

	// A fresh entry keeps the trash dir alive.
	if _, err := os.Stat(trash); err != nil {
		t.Fatalf("trash dir missing: %v", err)
	}
}

func TestTrashEntryExpiredAndRemoveIfExpired(t *testing.T) {
	now := time.Now()
	old := now.Add(-2 * time.Hour)
	cutoff := now.Add(-time.Hour)

	if TrashEntryExpired(filepath.Join(t.TempDir(), "missing"), cutoff) {
		t.Fatal("missing entry cannot be expired")
	}

	dir := t.TempDir()
	oldFile := filepath.Join(dir, "old")
	freshFile := filepath.Join(dir, "fresh")
	mustWrite(t, oldFile, "o")
	mustWrite(t, freshFile, "f")
	if err := os.Chtimes(oldFile, old, old); err != nil {
		t.Fatal(err)
	}
	// The newest file decides the directory's age.
	if !TrashEntryExpired(oldFile, cutoff) {
		t.Fatal("old file should be expired")
	}
	if TrashEntryExpired(freshFile, cutoff) {
		t.Fatal("fresh file should not be expired")
	}

	if got := RemoveIfExpired(filepath.Join(dir, "missing"), cutoff); got != 0 {
		t.Fatalf("missing = %d", got)
	}
	if got := RemoveIfExpired(dir, cutoff); got != 0 {
		t.Fatalf("dir = %d", got)
	}
	if got := RemoveIfExpired(freshFile, cutoff); got != 0 {
		t.Fatalf("fresh = %d", got)
	}
	if got := RemoveIfExpired(oldFile, cutoff); got != 1 {
		t.Fatalf("old = %d", got)
	}
	if _, err := os.Stat(oldFile); !os.IsNotExist(err) {
		t.Fatal("old file still exists")
	}

	if got := trimSpace("  x  "); got != "x" {
		t.Fatalf("trimSpace = %q", got)
	}
}

func TestResolveTargetHiddenSymlink(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, InternalDir, "state"), "s")
	link := filepath.Join(root, "visible-link")
	if err := os.Symlink(filepath.Join(root, InternalDir, "state"), link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	svc := New(Options{Root: root})
	ctx := context.Background()
	if _, err := svc.Read(ctx, "u", "c", "visible-link"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("hidden symlink target err = %v", err)
	}
}

func TestUploadRelativeDir(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "docs", "keep.txt"), "k")
	svc := New(Options{Root: root})
	up, err := svc.Upload(context.Background(), "u", "c", "/docs/", "x.txt", 1, bytes.NewReader([]byte("x")))
	if err != nil {
		t.Fatalf("upload relative dir: %v", err)
	}
	if !strings.HasPrefix(up.Path, "docs/") || !strings.HasSuffix(up.Path, "-x.txt") {
		t.Fatalf("path = %q", up.Path)
	}
}
