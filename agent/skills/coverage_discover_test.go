package skills

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestDiscoverAddRootVariants(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "loose.md", skillDoc("loose", "Loose skill.", "body"))
	writeFile(t, root, "notes.txt", "not a skill")

	res, err := Discover(context.Background(), []string{
		"",
		"   ",
		filepath.Join(root, "missing"),
		filepath.Join(root, "notes.txt"),
		filepath.Join(root, "loose.md"),
	}, DiscoverOptions{})
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}

	got := skillNames(res.Skills)
	if len(res.Skills) != 1 {
		t.Fatalf("skills = %v, want only [loose]", keys(got))
	}
	if _, ok := got["loose"]; !ok {
		t.Errorf("markdown root was not loaded: %v", keys(got))
	}
	if !hasDiagnostic(res.Diagnostics, DiagnosticReadError) {
		t.Errorf("missing root should emit a read-error diagnostic: %v", res.Diagnostics)
	}
	if !hasDiagnostic(res.Diagnostics, DiagnosticUnsupportedRoot) {
		t.Errorf("non-markdown root should emit an unsupported-root diagnostic: %v", res.Diagnostics)
	}
}

func TestDiscoverCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Discover(ctx, []string{t.TempDir()}, DiscoverOptions{}); err == nil {
		t.Fatal("expected context cancellation error")
	}
}

func TestDiscoverFollowsSymlinkedDirs(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	writeFile(t, outside, "ext/SKILL.md", skillDoc("external", "External skill.", "body"))
	if err := os.Symlink(filepath.Join(outside, "ext"), filepath.Join(root, "linked")); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}

	res, err := Discover(context.Background(), []string{root}, DiscoverOptions{})
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if _, ok := skillNames(res.Skills)["external"]; !ok {
		t.Errorf("symlinked skill root not followed: %v", keys(skillNames(res.Skills)))
	}

	res, err = Discover(context.Background(), []string{root}, DiscoverOptions{NoFollowSymlinks: true})
	if err != nil {
		t.Fatalf("Discover(no follow): %v", err)
	}
	if len(res.Skills) != 0 {
		t.Errorf("NoFollowSymlinks discovered %v, want none", keys(skillNames(res.Skills)))
	}
}

func TestDiscoverIgnorePatternsWithSlash(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, ".gitignore", "nested/skip/\nbuild/\n")
	writeFile(t, root, "nested/skip/SKILL.md", skillDoc("skip", "Skip me.", "skip"))
	writeFile(t, root, "nested/keep/SKILL.md", skillDoc("keep", "Keep me.", "keep"))
	writeFile(t, root, "build/SKILL.md", skillDoc("built", "Built skill.", "built"))

	res, err := Discover(context.Background(), []string{root}, DiscoverOptions{})
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	got := skillNames(res.Skills)
	if _, ok := got["keep"]; !ok {
		t.Errorf("keep.md should be discovered; got %v", keys(got))
	}
	for _, unwanted := range []string{"skip", "built"} {
		if _, ok := got[unwanted]; ok {
			t.Errorf("skill %q should be ignored", unwanted)
		}
	}
}

func TestMatchIgnorePattern(t *testing.T) {
	tests := []struct {
		name    string
		pattern string
		rel     string
		want    bool
	}{
		{name: "empty pattern", pattern: "", rel: "a.md", want: false},
		{name: "basename at any depth", pattern: "*.md", rel: "a/b.md", want: true},
		{name: "basename no match", pattern: "*.md", rel: "a/b.go", want: false},
		{name: "slash pattern exact", pattern: "nested/skip.md", rel: "nested/skip.md", want: true},
		{name: "slash pattern other dir", pattern: "nested/*.md", rel: "other/skip.md", want: false},
		{name: "globstar pattern", pattern: "src/**", rel: "src/a/b.go", want: true},
		{name: "invalid pattern", pattern: "[", rel: "[", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := matchIgnorePattern(tt.pattern, tt.rel); got != tt.want {
				t.Fatalf("matchIgnorePattern(%q, %q) = %v, want %v", tt.pattern, tt.rel, got, tt.want)
			}
		})
	}
}
