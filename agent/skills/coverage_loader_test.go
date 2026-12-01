package skills

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xichan96/cortex/pkg/logger"
)

func TestLoadConfigDefaultsAndOptions(t *testing.T) {
	cfg := defaultLoadConfig()
	if !cfg.resolveSymlinks || !cfg.dedupeRealpath {
		t.Fatalf("defaultLoadConfig() = %+v, want both options enabled", cfg)
	}

	WithResolveSymlinks(false)(&cfg)
	WithDedupeByRealpath(false)(&cfg)
	if cfg.resolveSymlinks || cfg.dedupeRealpath {
		t.Fatalf("options not applied: %+v", cfg)
	}
}

func TestLoadSkillsFromDirsLoadsTestdata(t *testing.T) {
	skills, err := LoadSkillsFromDirs(context.Background(), nil, []string{"testdata"})
	if err != nil {
		t.Fatalf("LoadSkillsFromDirs: %v", err)
	}

	got := skillNames(skills)
	for _, want := range []string{"pdf-tools", "cortex-ext", "legacy-skill", "private-skill", "command-skill", "Bad_Name"} {
		if _, ok := got[want]; !ok {
			t.Errorf("missing skill %q; got %v", want, keys(got))
		}
	}
	// The legacy loader tolerates a missing description (unlike discovery).
	if _, ok := got["no-description"]; !ok {
		t.Errorf("legacy loader should keep skills without a description; got %v", keys(got))
	}
	if skill := got["pdf-tools"]; !strings.Contains(skill.Content, "pdftotext") {
		t.Errorf("legacy loader should eagerly load bodies, got %q", skill.Content)
	}
}

func TestLoadSkillsFromDirsMissingDirIsNotAnError(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "does-not-exist")
	skills, err := LoadSkillsFromDirs(context.Background(), nil, []string{missing})
	if err != nil {
		t.Fatalf("LoadSkillsFromDirs(missing) error = %v, want nil (warn only)", err)
	}
	if len(skills) != 0 {
		t.Fatalf("got %d skills from a missing dir, want 0", len(skills))
	}
}

func TestLoadSkillsFromDirsWithLoggerReportsInvalidFiles(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "good/SKILL.md", skillDoc("good", "Good skill.", "good body"))
	writeFile(t, root, "broken/SKILL.md", "---\nname: [unclosed\n---\nbody\n")
	writeFile(t, root, "nodesc/SKILL.md", "---\nname: nodesc\n---\nbody\n")
	writeFile(t, root, "readme.md", "# not a skill\n")

	l := logger.NewLoggerWithConfig(&logger.LoggerConfig{Silent: true})
	skills, err := LoadSkillsFromDirs(context.Background(), l, []string{root})
	if err != nil {
		t.Fatalf("LoadSkillsFromDirs: %v", err)
	}
	got := skillNames(skills)
	if _, ok := got["good"]; !ok {
		t.Error("good skill missing")
	}
	if _, ok := got["nodesc"]; !ok {
		t.Error("nodesc skill should still load through the legacy loader")
	}
	if _, ok := got["broken"]; ok {
		t.Error("broken skill should be skipped")
	}
}

func TestLoadSkillsFromDirsCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := LoadSkillsFromDirs(ctx, nil, []string{"testdata"}); err == nil {
		t.Fatal("expected context cancellation error")
	}
}

func TestLoadSkillsFromDirsSymlinkRoot(t *testing.T) {
	realRoot := t.TempDir()
	writeFile(t, realRoot, "pdf/SKILL.md", skillDoc("pdf", "PDF skill.", "body"))

	linkRoot := filepath.Join(t.TempDir(), "skills-link")
	if err := os.Symlink(realRoot, linkRoot); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}

	skills, err := LoadSkillsFromDirs(context.Background(), nil, []string{linkRoot})
	if err != nil {
		t.Fatalf("LoadSkillsFromDirs: %v", err)
	}
	if len(skills) != 1 || skills[0].Name != "pdf" {
		t.Fatalf("resolved symlink root = %v, want [pdf]", keys(skillNames(skills)))
	}

	skills, err = LoadSkillsFromDirs(context.Background(), nil, []string{linkRoot}, WithResolveSymlinks(false))
	if err != nil {
		t.Fatalf("LoadSkillsFromDirs(no resolve): %v", err)
	}
	if len(skills) != 0 {
		t.Fatalf("unresolved symlink root discovered %v, want none", keys(skillNames(skills)))
	}
}

func TestLoadSkillsFromDirsDedupesByRealpath(t *testing.T) {
	rootA := t.TempDir()
	writeFile(t, rootA, "pdf/SKILL.md", skillDoc("pdf", "PDF skill.", "body"))

	rootB := t.TempDir()
	linkDir := filepath.Join(rootB, "pdf")
	if err := os.MkdirAll(linkDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(rootA, "pdf", SkillFileName), filepath.Join(linkDir, SkillFileName)); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}

	skills, err := LoadSkillsFromDirs(context.Background(), nil, []string{rootA, rootB})
	if err != nil {
		t.Fatalf("LoadSkillsFromDirs: %v", err)
	}
	if len(skills) != 1 {
		t.Fatalf("got %d skills, want 1 after realpath dedupe", len(skills))
	}

	skills, err = LoadSkillsFromDirs(context.Background(), nil, []string{rootA, rootB}, WithDedupeByRealpath(false))
	if err != nil {
		t.Fatalf("LoadSkillsFromDirs(no dedupe): %v", err)
	}
	if len(skills) != 2 {
		t.Fatalf("got %d skills, want 2 when dedupe is disabled", len(skills))
	}
}

func TestLoadSkillFromFile(t *testing.T) {
	root := t.TempDir()
	path := writeFile(t, root, "pdf/SKILL.md", skillDoc("pdf", "PDF skill.", "pdf body"))

	skill, diags, err := loadSkillFromFile(path)
	if err != nil {
		t.Fatalf("loadSkillFromFile: %v", err)
	}
	if skill.Name != "pdf" || skill.Content != "pdf body" {
		t.Fatalf("skill = %+v, want name/body", skill)
	}
	if len(diags) != 0 {
		t.Errorf("unexpected diagnostics: %v", diags)
	}

	if _, _, err := loadSkillFromFile(filepath.Join(root, "nope.md")); err == nil {
		t.Fatal("expected an error for a missing file")
	}

	bad := writeFile(t, root, "bad/SKILL.md", "---\nname: [unclosed\n---\n")
	if _, _, err := loadSkillFromFile(bad); err == nil {
		t.Fatal("expected an error for malformed frontmatter")
	}
}

func TestBuildSystemPromptInjection(t *testing.T) {
	if got := BuildSystemPromptInjection(nil); got != "" {
		t.Fatalf("empty skills = %q, want empty", got)
	}

	skills := []Skill{{
		Name:         "alpha",
		Description:  "Alpha skill.",
		Path:         "/skills/alpha/SKILL.md",
		WhenToUse:    "When testing alpha.",
		Paths:        []string{"src/**"},
		AllowedTools: []string{"Read", "Grep"},
	}}
	got := BuildSystemPromptInjection(skills)
	for _, want := range []string{"Name: alpha", "Alpha skill.", "/skills/alpha/SKILL.md", "When testing alpha.", "src/**", "Read, Grep"} {
		if !strings.Contains(got, want) {
			t.Errorf("injection missing %q:\n%s", want, got)
		}
	}
}

func TestBuildSystemPromptInjectionForActivePaths(t *testing.T) {
	skills := []Skill{
		{Name: "always", Path: "/s/always/SKILL.md"},
		{Name: "golang", Path: "/s/golang/SKILL.md", Paths: []string{"**/*.go"}},
		{Name: "docs", Path: "/s/docs/SKILL.md", Paths: []string{"docs/**"}},
	}

	got := BuildSystemPromptInjectionForActivePaths(skills, nil)
	if !strings.Contains(got, "Name: always") {
		t.Errorf("unscoped skill missing with no active paths:\n%s", got)
	}
	for _, name := range []string{"golang", "docs"} {
		if strings.Contains(got, "Name: "+name) {
			t.Errorf("path-scoped skill %q should be filtered with no active paths:\n%s", name, got)
		}
	}

	got = BuildSystemPromptInjectionForActivePaths(skills, []string{"cmd/main.go", "docs/readme.md"})
	for _, name := range []string{"always", "golang", "docs"} {
		if !strings.Contains(got, "Name: "+name) {
			t.Errorf("skill %q missing for matching active paths:\n%s", name, got)
		}
	}
}

func TestBuildSystemPromptInjectionWithTriggers(t *testing.T) {
	if got := BuildSystemPromptInjectionWithTriggers(nil); got != "" {
		t.Fatalf("empty skills = %q, want empty", got)
	}

	skills := []*Skill{{
		Name:         "alpha",
		Description:  "Alpha skill.",
		WhenToUse:    "When testing alpha.",
		Paths:        []string{"src/**"},
		AllowedTools: []string{"Read"},
		Triggers:     []Trigger{{Type: "keyword", Pattern: "alpha"}, {Type: "command", Pattern: "/alpha"}},
	}}
	got := BuildSystemPromptInjectionWithTriggers(skills)
	for _, want := range []string{"### alpha", "Alpha skill.", "keyword:alpha", "command:/alpha", "When testing alpha.", "src/**", "Read"} {
		if !strings.Contains(got, want) {
			t.Errorf("trigger injection missing %q:\n%s", want, got)
		}
	}
}

func TestSkillMatchesPath(t *testing.T) {
	skill := &Skill{Paths: []string{"**/*.go", "src/**", "  ", "["}}
	cases := map[string]bool{
		"main.go":         true,
		"pkg/main.go":     true,
		"src/app/main.go": true,
		"README.md":       false,
	}
	for path, want := range cases {
		if got := skill.MatchesPath(path); got != want {
			t.Errorf("MatchesPath(%q) = %v, want %v", path, got, want)
		}
	}
	if (&Skill{}).MatchesPath("main.go") {
		t.Error("skill without paths must not match")
	}
}

func TestFilterSkillsForActivePaths(t *testing.T) {
	always := Skill{Name: "always"}
	golang := Skill{Name: "golang", Paths: []string{"**/*.go"}}
	docs := Skill{Name: "docs", Paths: []string{"docs/**"}}
	skills := []Skill{always, golang, docs}

	tests := []struct {
		name        string
		activePaths []string
		want        []string
	}{
		{name: "no active paths keeps only unscoped", want: []string{"always"}},
		{name: "go path", activePaths: []string{"cmd/main.go"}, want: []string{"always", "golang"}},
		{name: "docs path", activePaths: []string{"docs/guide.md"}, want: []string{"always", "docs"}},
		{name: "both", activePaths: []string{"docs/guide.md", "cmd/main.go"}, want: []string{"always", "golang", "docs"}},
		{name: "no match", activePaths: []string{"README.md"}, want: []string{"always"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			filtered := FilterSkillsForActivePaths(skills, tt.activePaths)
			var names []string
			for _, s := range filtered {
				names = append(names, s.Name)
			}
			if !equalStrings(names, tt.want) {
				t.Fatalf("FilterSkillsForActivePaths(%v) = %v, want %v", tt.activePaths, names, tt.want)
			}
		})
	}
}
