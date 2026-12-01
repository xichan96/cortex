package sandbox

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestReadDirSkipsEntriesWhoseInfoFails(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"bad", "good"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	sb, err := NewHostSandbox(HostOptions{Root: root})
	if err != nil {
		t.Fatalf("NewHostSandbox: %v", err)
	}

	original := entryInfoFn
	entryInfoFn = func(entry os.DirEntry) (os.FileInfo, error) {
		if entry.Name() == "bad" {
			return nil, errors.New("boom")
		}
		return entry.Info()
	}
	t.Cleanup(func() { entryInfoFn = original })

	entries, err := sb.ReadDir(context.Background(), ".")
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name != "good" {
		t.Fatalf("entries = %+v, want only good", entries)
	}
}

func TestReadDirPropagatesReadDirFailure(t *testing.T) {
	root := t.TempDir()
	sb, err := NewHostSandbox(HostOptions{Root: root})
	if err != nil {
		t.Fatalf("NewHostSandbox: %v", err)
	}

	original := readDirFn
	readDirFn = func(string) ([]os.DirEntry, error) { return nil, errors.New("boom") }
	t.Cleanup(func() { readDirFn = original })

	if _, err := sb.ReadDir(context.Background(), "."); err == nil {
		t.Fatal("ReadDir should propagate the filesystem error")
	}
}
