package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/skills"
	"github.com/xichan96/cortex/agent/types"
)

func writeToolSkill(t *testing.T, root, name, body string) {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	doc := "---\nname: " + name + "\ndescription: test skill\nallowed-tools: [Bash, Read]\n---\n\n" + body
	if err := os.WriteFile(filepath.Join(dir, skills.SkillFileName), []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLazySkillToolObserverAndGrant(t *testing.T) {
	root := t.TempDir()
	writeToolSkill(t, root, "alpha", "ALPHA-BODY")
	ix, _, err := skills.LoadIndex(context.Background(), []string{root}, skills.DiscoverOptions{})
	if err != nil {
		t.Fatalf("LoadIndex: %v", err)
	}

	var grantedSession string
	var grantedTools []string
	var invocations []SkillInvocation
	tool := NewLazySkillToolWithOptions(ix, LazySkillOptions{
		MaxBodyBytes: 64,
		Grant: func(sessionID string, tools []string) {
			grantedSession, grantedTools = sessionID, tools
		},
		Observer: func(inv SkillInvocation) { invocations = append(invocations, inv) },
	})

	ctx := types.WithSessionID(context.Background(), "session-1")
	out, err := tool.Execute(ctx, map[string]interface{}{"skill_name": "alpha"})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !strings.Contains(out.(string), "ALPHA-BODY") {
		t.Errorf("body missing:\n%s", out)
	}
	if grantedSession != "session-1" || len(grantedTools) != 2 || grantedTools[0] != "Bash" || grantedTools[1] != "Read" {
		t.Errorf("grant = %q %v", grantedSession, grantedTools)
	}
	if len(invocations) != 1 {
		t.Fatalf("invocations = %d", len(invocations))
	}
	inv := invocations[0]
	if inv.Skill != "alpha" || inv.SessionID != "session-1" || inv.Kind != "tool" || inv.Err != nil {
		t.Errorf("invocation = %+v", inv)
	}
	if inv.Path == "" || len(inv.AllowedTools) != 2 || inv.Duration <= 0 || inv.Duration > time.Minute {
		t.Errorf("invocation details = %+v", inv)
	}

	// A failed load must not grant anything and must report the error.
	grantedTools = nil
	if _, err := tool.Execute(ctx, map[string]interface{}{"skill_name": "missing"}); err == nil {
		t.Fatal("missing skill must fail")
	}
	if grantedTools != nil {
		t.Errorf("failed load granted tools: %v", grantedTools)
	}
	if got := invocations[len(invocations)-1]; got.Err == nil || got.Skill != "missing" {
		t.Errorf("failed invocation = %+v", got)
	}
}
