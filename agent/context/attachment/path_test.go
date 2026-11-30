package attachment

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestReadPathStaysInRoot(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := ReadPath([]string{root}, "a.txt"); got != "hello" {
		t.Fatalf("relative read = %q", got)
	}
	if got := ReadPath([]string{root}, filepath.Join(root, "a.txt")); got != "hello" {
		t.Fatalf("absolute read = %q", got)
	}
	if got := ReadPath([]string{root}, "../outside.txt"); got != "" {
		t.Fatalf("escape read = %q", got)
	}
	if got := ReadPath([]string{root}, "/etc/passwd"); got != "" {
		t.Fatalf("outside absolute read = %q", got)
	}
}

func TestReadPathRejectsSymlinkEscape(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(root, "link.txt")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if got := ReadPath([]string{root}, "link.txt"); got != "" {
		t.Fatalf("symlink escape read = %q", got)
	}
}

func TestReadPathTriesRootsInOrder(t *testing.T) {
	sessionRoot := t.TempDir()
	sharedRoot := t.TempDir()
	if err := os.WriteFile(filepath.Join(sharedRoot, "common.txt"), []byte("shared"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sessionRoot, "common.txt"), []byte("session"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := ReadPath([]string{sessionRoot, sharedRoot}, "common.txt"); got != "session" {
		t.Fatalf("session root should win, got %q", got)
	}
	if got := ReadPath([]string{sharedRoot}, "common.txt"); got != "shared" {
		t.Fatalf("single shared root read = %q", got)
	}
}

func TestReadPathBinaryIsNotInlined(t *testing.T) {
	root := t.TempDir()
	payload := append([]byte("%PDF-1.7\n"), bytes.Repeat([]byte("x"), 64)...)
	payload = append(payload, 0x00, 0x01, 0x02, 0xff)
	if err := os.WriteFile(filepath.Join(root, "doc.pdf"), payload, 0o600); err != nil {
		t.Fatal(err)
	}

	got := ReadPath([]string{root}, "doc.pdf")
	if got == "" {
		t.Fatal("binary file should still produce a note")
	}
	if strings.ContainsRune(got, '\x00') || strings.ContainsRune(got, 0xff) {
		t.Fatalf("binary bytes leaked into preamble: %q", got)
	}
	if !strings.Contains(got, "binary file") || !strings.Contains(got, "doc.pdf") {
		t.Fatalf("binary note should mention type and path: %q", got)
	}

	// Invalid UTF-8 without a NUL also counts as binary.
	if err := os.WriteFile(filepath.Join(root, "bad.bin"), []byte{'a', 0xff, 0xfe, 'b'}, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := ReadPath([]string{root}, "bad.bin"); !strings.Contains(got, "binary file") {
		t.Fatalf("invalid utf8 should be treated as binary: %q", got)
	}

	// Plain text is injected unchanged.
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("hello text"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := ReadPath([]string{root}, "a.txt"); got != "hello text" {
		t.Fatalf("text read = %q", got)
	}

	// Large text is rune-truncated rather than read whole.
	big := strings.Repeat("中", DefaultMaxFileRunes+100)
	if err := os.WriteFile(filepath.Join(root, "big.txt"), []byte(big), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := ReadPath([]string{root}, "big.txt"); utf8.RuneCountInString(got) != DefaultMaxFileRunes {
		t.Fatalf("big text runes = %d, want %d", utf8.RuneCountInString(got), DefaultMaxFileRunes)
	}
}

func TestReadPathDirectory(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "docs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"b.txt", "a.txt", "c.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got := ReadPath([]string{root}, "docs")
	if !strings.HasPrefix(got, "（directory）\n") {
		t.Fatalf("dir prefix missing: %q", got)
	}
	if !strings.Contains(got, "a.txt") || !strings.Contains(got, "b.txt") || !strings.Contains(got, "c.txt") {
		t.Fatalf("dir entries missing: %q", got)
	}

	// Empty directories read as empty so the caller renders its fallback note.
	empty := filepath.Join(root, "empty")
	if err := os.MkdirAll(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := ReadPath([]string{root}, "empty"); got != "" {
		t.Fatalf("empty dir = %q", got)
	}
}

func TestReadPathDirectoryLimitAndLocalizedNotes(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "many")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		if err := os.WriteFile(filepath.Join(dir, string(rune('a'+i))+".txt"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	opts := ReadOptions{MaxDirEntries: 3, DirPrefix: "DIR\n"}
	got := ReadPathWith(opts, []string{root}, "many")
	if !strings.HasPrefix(got, "DIR\n") {
		t.Fatalf("localized dir prefix missing: %q", got)
	}
	if lines := strings.Split(got, "\n"); len(lines) != 4 { // prefix line + 3 entries
		t.Fatalf("dir lines = %d, want 4: %q", len(lines), got)
	}

	// Localized binary note.
	if err := os.WriteFile(filepath.Join(root, "b.bin"), []byte{0x00}, 0o600); err != nil {
		t.Fatal(err)
	}
	opts = ReadOptions{BinaryNote: func(ref string) string { return "BIN:" + ref }}
	if got := ReadPathWith(opts, []string{root}, "b.bin"); got != "BIN:b.bin" {
		t.Fatalf("localized binary note = %q", got)
	}
}

func TestResolvePathInRootRejectsEscapes(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(filepath.Dir(root), "elsewhere", "a.txt")

	if got, ok := ResolvePathInRoot(root, "a/b.txt"); !ok || got != filepath.Join(root, "a/b.txt") {
		t.Fatalf("relative = %q, %v", got, ok)
	}
	inside := filepath.Join(root, "a.txt")
	if got, ok := ResolvePathInRoot(root, inside); !ok || got != inside {
		t.Fatalf("absolute inside = %q, %v", got, ok)
	}
	for _, ref := range []string{"../outside.txt", outside, "/etc/passwd", ".", "a*b.txt"} {
		if got, ok := ResolvePathInRoot(root, ref); ok {
			t.Fatalf("%q should be rejected, got %q", ref, got)
		}
	}
}

func TestPathWithin(t *testing.T) {
	root := filepath.Join(string(filepath.Separator), "tmp", "root")
	if !PathWithin(root, filepath.Join(root, "a", "b")) {
		t.Fatal("child should be within")
	}
	if !PathWithin(root, root) {
		t.Fatal("root should be within itself")
	}
	if PathWithin(root, filepath.Join(root, "..", "other")) {
		t.Fatal("sibling should not be within")
	}
}

func TestPathAllowedInRoots(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if !PathAllowedInRoots([]string{root}, "a.txt") {
		t.Fatal("existing file should be allowed")
	}
	if !PathAllowedInRoots([]string{root}, "dir") {
		t.Fatal("existing directory should be allowed")
	}
	if PathAllowedInRoots([]string{root}, "missing.txt") {
		t.Fatal("missing file should be rejected")
	}
	if PathAllowedInRoots([]string{root}, "../escape.txt") {
		t.Fatal("escaping path should be rejected")
	}
	if PathAllowedInRoots(nil, "a.txt") {
		t.Fatal("no roots should reject")
	}
}

func TestProbeLooksBinary(t *testing.T) {
	if ProbeLooksBinary([]byte("hello")) {
		t.Fatal("plain text is not binary")
	}
	if !ProbeLooksBinary([]byte{'a', 0}) {
		t.Fatal("NUL should be binary")
	}
	if !ProbeLooksBinary([]byte{'a', 0xff}) {
		t.Fatal("complete invalid rune should be binary")
	}
	// A multi-byte rune cut by the probe boundary is not binary on its own.
	cut := []byte("中")[:2]
	if ProbeLooksBinary(cut) {
		t.Fatal("truncated rune at window boundary should not be binary")
	}
}
