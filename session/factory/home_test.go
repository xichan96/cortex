package factory

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	agentskills "github.com/xichan96/cortex/agent/skills"
	"github.com/xichan96/cortex/session/factory/internal/homecfg"
)

func writeFactoryTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func writeFactoryTestSkill(t *testing.T, dir, name, description string) {
	t.Helper()
	writeFactoryTestFile(t, filepath.Join(dir, "SKILL.md"),
		"---\nname: "+name+"\ndescription: "+description+"\n---\n\n# "+name+"\n")
}

func TestComposeSystemPrompt_OrderingAndDedupe(t *testing.T) {
	root, cwd := t.TempDir(), t.TempDir()
	writeFactoryTestFile(t, filepath.Join(root, "SYSTEM.md"), "SYS")
	writeFactoryTestFile(t, filepath.Join(root, "APPEND_SYSTEM.md"), "APP")
	// The user context file duplicates the base prompt and must be skipped;
	// the project context file is new content and must be appended.
	writeFactoryTestFile(t, filepath.Join(root, "AGENTS.md"), "SYS")
	writeFactoryTestFile(t, filepath.Join(cwd, "AGENTS.md"), "CTX")

	env, err := homecfg.Load(HomeConfig{Enabled: true, Root: root, CWD: cwd, ProjectTrust: "never"})
	if err != nil {
		t.Fatalf("homecfg.Load: %v", err)
	}
	f := &dinoFactory{
		config:       &Config{SystemPrompt: "BASE"},
		home:         env,
		cortexSkills: []*agentskills.Skill{{Name: "s", Description: "d"}},
	}

	got := f.composeSystemPrompt("EXTRA")
	positions := []struct {
		name string
		text string
	}{
		{"sys", "SYS"},
		{"app", "APP"},
		{"ctx", "CTX"},
		{"extra", "EXTRA"},
		{"skills", "## Available Skills"},
	}
	last := -1
	for _, p := range positions {
		idx := strings.Index(got, p.text)
		if idx < 0 {
			t.Fatalf("composed prompt missing %q:\n%s", p.name, got)
		}
		if idx <= last {
			t.Errorf("%s appears out of order (index %d, previous %d):\n%s", p.name, idx, last, got)
		}
		last = idx
	}
	if strings.Count(got, "SYS") != 1 {
		t.Errorf("context file already present in the base should be skipped, got %d SYS occurrences", strings.Count(got, "SYS"))
	}
	if strings.Contains(got, "BASE") {
		t.Error("SYSTEM.md should replace the configured base prompt")
	}
}

func TestNewDinoFactory_HomeSkillsLoaded(t *testing.T) {
	root := t.TempDir()
	cwd := t.TempDir()
	writeFactoryTestSkill(t, filepath.Join(root, "skills", "global-skill"), "global-skill", "global skill")
	writeFactoryTestSkill(t, filepath.Join(cwd, ".cortex", "skills", "project-skill"), "project-skill", "project skill")

	cfg := getTestConfig()
	cfg.Home = HomeConfig{Enabled: true, Root: root, CWD: cwd, ProjectTrust: "always"}
	cfg.Skills.AutoLoad = true

	factory, err := NewDinoFactory(cfg)
	if err != nil {
		t.Fatalf("NewDinoFactory: %v", err)
	}
	defer factory.Shutdown(context.Background())

	names := make(map[string]bool)
	for _, s := range factory.GetSkills() {
		names[s.Name] = true
	}
	if !names["global-skill"] || !names["project-skill"] {
		t.Fatalf("loaded skills = %v, want global-skill and project-skill", names)
	}
}
