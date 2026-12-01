package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xichan96/cortex/agent/skills"
	"github.com/xichan96/cortex/agent/types"
)

func writeRawSkill(t *testing.T, root, name, frontmatter, body string) string {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	doc := "---\nname: " + name + "\n" + frontmatter + "---\n\n" + body
	path := filepath.Join(dir, skills.SkillFileName)
	if err := os.WriteFile(path, []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestSkillToolExecute(t *testing.T) {
	skillList := []*skills.Skill{
		{Name: "alpha", Content: "ALPHA BODY", Path: "/skills/alpha/SKILL.md"},
		{Name: "beta", Content: "BETA BODY", Path: "/skills/beta/SKILL.md"},
	}
	tool := NewSkillTool(skillList)

	if tool.Name() != "skill" {
		t.Fatalf("Name = %q", tool.Name())
	}
	if tool.Description() == "" {
		t.Fatal("empty description")
	}
	schema := tool.Schema()
	if schema["type"] != "object" {
		t.Fatalf("schema = %#v", schema)
	}
	if md := tool.Metadata(); md.ToolType != "builtin" || md.Priority != 5 {
		t.Fatalf("metadata = %+v", md)
	}

	cases := []struct {
		name     string
		input    map[string]interface{}
		wantErr  string
		contains []string
	}{
		{
			name:    "missing name",
			input:   map[string]interface{}{},
			wantErr: "skill_name is required",
		},
		{
			name:    "blank name",
			input:   map[string]interface{}{"skill_name": "   "},
			wantErr: "skill_name is required",
		},
		{
			name:    "unknown",
			input:   map[string]interface{}{"skill_name": "gamma"},
			wantErr: "skill not found: gamma",
		},
		{
			name:     "no input",
			input:    map[string]interface{}{"skill_name": "alpha"},
			contains: []string{"Skill: alpha", "ALPHA BODY", "Skill directory"},
		},
		{
			name:     "case insensitive",
			input:    map[string]interface{}{"skill_name": "BETA"},
			contains: []string{"Skill: beta", "BETA BODY"},
		},
		{
			name:     "with input",
			input:    map[string]interface{}{"skill_name": "alpha", "input": "do the thing"},
			contains: []string{"ALPHA BODY", "Input: do the thing"},
		},
		{
			name:     "alternate input key",
			input:    map[string]interface{}{"skillName": "alpha", "task": "task text"},
			contains: []string{"ALPHA BODY", "Input: task text"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := tool.Execute(context.Background(), tc.input)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want containing %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			s, ok := out.(string)
			if !ok {
				t.Fatalf("result = %T", out)
			}
			for _, want := range tc.contains {
				if !strings.Contains(s, want) {
					t.Errorf("output missing %q:\n%s", want, s)
				}
			}
		})
	}
}

func TestLazySkillConstructorsAndSetters(t *testing.T) {
	root := t.TempDir()
	writeToolSkill(t, root, "alpha", "BODY")
	ix, _, err := skills.LoadIndex(context.Background(), []string{root}, skills.DiscoverOptions{})
	if err != nil {
		t.Fatal(err)
	}

	a := NewLazySkillTool(ix)
	if a == nil || a.Name() != "skill" || a.Description() == "" || a.Schema() == nil {
		t.Fatal("NewLazySkillTool returned an unusable tool")
	}
	if md := a.Metadata(); md.ToolType != "builtin" || md.Priority != 5 {
		t.Fatalf("metadata = %+v", md)
	}

	b := NewLazySkillToolWithLimit(ix, 4).(*LazySkillTool)
	if b.maxBodyBytes != 4 {
		t.Fatalf("limit = %d", b.maxBodyBytes)
	}

	b.SetObserver(func(SkillInvocation) {})
	if b.observer == nil {
		t.Fatal("SetObserver did not install the observer")
	}
	hidden := false
	b.SetSessionFilter(func(string, *skills.Entry) bool { return hidden })
	if b.sessionFilter == nil {
		t.Fatal("SetSessionFilter did not install the filter")
	}

	// Nil-receiver setters are no-ops, not panics.
	var nilTool *LazySkillTool
	nilTool.SetObserver(nil)
	nilTool.SetSessionFilter(nil)
}

func TestLazySkillExecuteErrors(t *testing.T) {
	// Nil index.
	var events []SkillInvocation
	tool := NewLazySkillToolWithOptions(nil, LazySkillOptions{
		Observer: func(inv SkillInvocation) { events = append(events, inv) },
	})
	if _, err := tool.Execute(context.Background(), map[string]interface{}{"skill_name": "x"}); err == nil {
		t.Fatal("nil index must error")
	}
	if len(events) != 1 || events[0].Err == nil {
		t.Fatalf("observer events = %+v", events)
	}

	// Cancelled context.
	root := t.TempDir()
	writeToolSkill(t, root, "alpha", "BODY")
	ix, _, err := skills.LoadIndex(context.Background(), []string{root}, skills.DiscoverOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := NewLazySkillTool(ix).Execute(ctx, map[string]interface{}{"skill_name": "alpha"}); err == nil {
		t.Fatal("cancelled context must error")
	}

	// Missing skill name.
	if _, err := NewLazySkillTool(ix).Execute(context.Background(), map[string]interface{}{}); err == nil {
		t.Fatal("missing skill_name must error")
	}

	// Unknown skill.
	if _, err := NewLazySkillTool(ix).Execute(context.Background(), map[string]interface{}{"skill_name": "nope"}); err == nil {
		t.Fatal("unknown skill must error")
	}
}

func TestLazySkillCaseInsensitiveAndTruncation(t *testing.T) {
	root := t.TempDir()
	writeToolSkill(t, root, "alpha", "ALPHA-BODY-0123456789")
	ix, _, err := skills.LoadIndex(context.Background(), []string{root}, skills.DiscoverOptions{})
	if err != nil {
		t.Fatal(err)
	}

	out, err := NewLazySkillTool(ix).Execute(context.Background(), map[string]interface{}{"skill_name": "ALPHA"})
	if err != nil {
		t.Fatalf("case-insensitive lookup: %v", err)
	}
	if !strings.Contains(out.(string), "ALPHA-BODY") {
		t.Fatalf("output = %q", out)
	}

	limited, err := NewLazySkillToolWithLimit(ix, 5).Execute(context.Background(), map[string]interface{}{"skill_name": "alpha"})
	if err != nil {
		t.Fatalf("limited: %v", err)
	}
	if !strings.Contains(limited.(string), "Truncated: body capped at 5 bytes") {
		t.Fatalf("truncation notice missing:\n%s", limited)
	}

	// A body without a trailing newline is still closed cleanly.
	out, err = NewLazySkillTool(ix).Execute(context.Background(), map[string]interface{}{
		"skill_name": "alpha",
		"input":      "args here",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.(string), "<args>args here</args>") {
		t.Fatalf("args missing:\n%s", out)
	}
}

func TestLazySkillSessionFilter(t *testing.T) {
	root := t.TempDir()
	writeToolSkill(t, root, "alpha", "BODY")
	ix, _, err := skills.LoadIndex(context.Background(), []string{root}, skills.DiscoverOptions{})
	if err != nil {
		t.Fatal(err)
	}
	tool := NewLazySkillToolWithOptions(ix, LazySkillOptions{
		SessionFilter: func(sessionID string, _ *skills.Entry) bool { return sessionID != "blocked" },
	})

	blocked := types.WithSessionID(context.Background(), "blocked")
	if _, err := tool.Execute(blocked, map[string]interface{}{"skill_name": "alpha"}); err == nil {
		t.Fatal("filtered skill must look unknown")
	}
	allowed := types.WithSessionID(context.Background(), "ok")
	if _, err := tool.Execute(allowed, map[string]interface{}{"skill_name": "alpha"}); err != nil {
		t.Fatalf("visible skill: %v", err)
	}
	// No session id bypasses the filter.
	if _, err := tool.Execute(context.Background(), map[string]interface{}{"skill_name": "alpha"}); err != nil {
		t.Fatalf("no session: %v", err)
	}
}

func TestLazySkillGrantRequiresSessionAndTools(t *testing.T) {
	root := t.TempDir()
	writeToolSkill(t, root, "alpha", "BODY") // declares allowed-tools [Bash, Read]
	writeRawSkill(t, root, "plain", "description: no tools\n", "PLAIN BODY")
	ix, _, err := skills.LoadIndex(context.Background(), []string{root}, skills.DiscoverOptions{})
	if err != nil {
		t.Fatal(err)
	}

	var grants int
	tool := NewLazySkillToolWithOptions(ix, LazySkillOptions{
		Grant: func(string, []string) { grants++ },
	})
	// No session id: no grant.
	if _, err := tool.Execute(context.Background(), map[string]interface{}{"skill_name": "alpha"}); err != nil {
		t.Fatal(err)
	}
	if grants != 0 {
		t.Fatalf("grant without session = %d", grants)
	}
	// Session but no allowed tools: no grant.
	ctx := types.WithSessionID(context.Background(), "s1")
	if _, err := tool.Execute(ctx, map[string]interface{}{"skill_name": "plain"}); err != nil {
		t.Fatal(err)
	}
	if grants != 0 {
		t.Fatalf("grant for tool-less skill = %d", grants)
	}
	// Session and tools: exactly one grant.
	if _, err := tool.Execute(ctx, map[string]interface{}{"skill_name": "alpha"}); err != nil {
		t.Fatal(err)
	}
	if grants != 1 {
		t.Fatalf("grant count = %d", grants)
	}
}

func TestLazySkillLoadFailure(t *testing.T) {
	root := t.TempDir()
	path := writeToolSkillAt(t, root, "alpha", "BODY")
	ix, _, err := skills.LoadIndex(context.Background(), []string{root}, skills.DiscoverOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// Remove the file after indexing: the body load fails recoverably.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	var events []SkillInvocation
	tool := NewLazySkillToolWithOptions(ix, LazySkillOptions{
		Observer: func(inv SkillInvocation) { events = append(events, inv) },
	})
	_, err = tool.Execute(context.Background(), map[string]interface{}{"skill_name": "alpha"})
	if err == nil || !strings.Contains(err.Error(), "could not be loaded") {
		t.Fatalf("err = %v", err)
	}
	if len(events) != 1 || events[0].Err == nil {
		t.Fatalf("observer = %+v", events)
	}
}

// writeToolSkillAt is writeToolSkill but returns the file path.
func writeToolSkillAt(t *testing.T, root, name, body string) string {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	doc := "---\nname: " + name + "\ndescription: test skill\nallowed-tools: [Bash, Read]\n---\n\n" + body
	path := filepath.Join(dir, skills.SkillFileName)
	if err := os.WriteFile(path, []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestFormatSkillExpansionVariants(t *testing.T) {
	entry := &skills.Entry{
		Name:    "fmt-skill",
		Path:    "/skills/fmt/SKILL.md",
		BaseDir: "/skills/fmt",
		Spec: &skills.Spec{
			Name:         "fmt-skill",
			AllowedTools: []string{"Bash", "Read"},
			Cortex:       skills.CortexMetadata{Paths: []string{"**/*.go", "docs/**"}},
		},
	}

	plain := FormatSkillExpansion(entry, "BODY\n", "")
	for _, want := range []string{
		"Skill: fmt-skill\n",
		"Location: /skills/fmt/SKILL.md\n",
		"Skill directory (resolve relative paths from here): /skills/fmt\n",
		"Allowed tools: Bash, Read\n",
		"Paths: **/*.go, docs/**\n",
		"Policy: ",
		"<skill name=\"fmt-skill\" location=\"/skills/fmt/SKILL.md\">\nBODY\n</skill>",
	} {
		if !strings.Contains(plain, want) {
			t.Errorf("expansion missing %q:\n%s", want, plain)
		}
	}
	if strings.Contains(plain, "<args>") {
		t.Fatalf("unexpected args: %s", plain)
	}

	withArgs := FormatSkillExpansion(entry, "BODY", "do it")
	if !strings.Contains(withArgs, "\n<args>do it</args>") {
		t.Fatalf("args missing:\n%s", withArgs)
	}

	truncated := FormatSkillExpansionLimited(entry, "BODY", "", 10, true)
	if !strings.Contains(truncated, "Truncated: body capped at 10 bytes") {
		t.Fatalf("truncation notice missing:\n%s", truncated)
	}

	// A body that does not end in a newline is still separated from the tag.
	noNewline := FormatSkillExpansion(&skills.Entry{Name: "n", Path: "/p"}, "TAIL", "")
	if !strings.Contains(noNewline, "TAIL\n</skill>") {
		t.Fatalf("closing tag formatting:\n%s", noNewline)
	}

	// An entry with no constraints omits Allowed tools / Paths / Policy.
	bare := FormatSkillExpansion(&skills.Entry{Name: "bare", Path: "/p"}, "b", "")
	for _, absent := range []string{"Allowed tools:", "Paths:", "Policy:"} {
		if strings.Contains(bare, absent) {
			t.Errorf("bare expansion should omit %q:\n%s", absent, bare)
		}
	}
}
