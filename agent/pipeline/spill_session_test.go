package pipeline

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSessionSpillWriterWritesPerSession(t *testing.T) {
	dir := t.TempDir()
	w := SessionSpillWriter{Dir: dir}
	path, err := w.Spill(context.Background(), &Call{
		ID: "call-1", Name: "Bash", SessionID: "sess/one",
	}, "hello")
	if err != nil {
		t.Fatalf("Spill: %v", err)
	}
	wantDir := filepath.Join(dir, "sess_one")
	if !strings.HasPrefix(path, wantDir+string(filepath.Separator)) {
		t.Fatalf("path = %q, want under %q", path, wantDir)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "hello" {
		t.Fatalf("read spill = %q, %v", data, err)
	}
}

func TestSessionSpillWriterSkipsRemoteSessions(t *testing.T) {
	w := SessionSpillWriter{
		Dir:    t.TempDir(),
		Remote: func(sessionID string) bool { return sessionID == "edge-1" },
	}
	if _, err := w.Spill(context.Background(), &Call{ID: "c1", SessionID: "edge-1"}, "x"); err == nil {
		t.Fatal("remote session must fall back to truncation")
	}
}

func TestCleanupSessionSpillRetention(t *testing.T) {
	base := filepath.Join(t.TempDir(), "spill", "s1")
	if err := os.MkdirAll(base, 0o755); err != nil {
		t.Fatal(err)
	}
	oldPath := filepath.Join(base, "old.txt")
	newPath := filepath.Join(base, "new.txt")
	if err := os.WriteFile(oldPath, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newPath, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Now().Add(-8 * 24 * time.Hour)
	if err := os.Chtimes(oldPath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	if removed := CleanupSessionSpill(filepath.Dir(base), 7*24*time.Hour, time.Now()); removed != 1 {
		t.Fatalf("removed = %d, want 1", removed)
	}
	if _, err := os.Stat(oldPath); !os.IsNotExist(err) {
		t.Fatalf("old spill still exists: %v", err)
	}
	if _, err := os.Stat(newPath); err != nil {
		t.Fatalf("new spill removed: %v", err)
	}
}

func TestSafeSpillSegment(t *testing.T) {
	cases := map[string]string{
		"":                       "_unknown",
		"s1":                     "s1",
		"a/b c":                  "a_b_c",
		".":                      "_unknown",
		"..":                     "_unknown",
		"../../etc":              ".._.._etc",
		strings.Repeat("x", 100): strings.Repeat("x", 64),
	}
	for in, want := range cases {
		if got := SafeSpillSegment(in); got != want {
			t.Fatalf("SafeSpillSegment(%q) = %q, want %q", in, got, want)
		}
	}
}
