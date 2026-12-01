package manager

import (
	"testing"

	agentutils "github.com/xichan96/cortex/agent/utils"
)

func TestNormalizeReadonlyTools(t *testing.T) {
	got := NormalizeReadonlyTools(nil)
	if !equalStrings(got, DefaultReadonlyTools) {
		t.Fatalf("nil tools = %v, want defaults %v", got, DefaultReadonlyTools)
	}
	// 返回副本：修改结果不能污染包级默认值。
	got[0] = "Write"
	if DefaultReadonlyTools[0] == "Write" {
		t.Fatal("NormalizeReadonlyTools returned the default slice itself")
	}

	custom := []string{"Read", "WebSearch"}
	if got := NormalizeReadonlyTools(custom); !equalStrings(got, custom) {
		t.Fatalf("custom tools = %v, want %v", got, custom)
	}

	if got := NormalizeReadonlyTools([]string{"", "Read", ""}); !equalStrings(got, []string{"Read"}) {
		t.Fatalf("blank filtering = %v, want [Read]", got)
	}
	if got := NormalizeReadonlyTools([]string{""}); !equalStrings(got, DefaultReadonlyTools) {
		t.Fatalf("all-blank tools = %v, want defaults", got)
	}
}

func TestNarrowRuleset(t *testing.T) {
	parent := agentutils.PermFromAllowDenyAsk(nil, nil, []string{
		"Read", "Glob", "Grep", "WebFetch", "WebSearch",
		"skill", "dojo_api", "delegate_to_agent",
	})
	child := agentutils.NewPermEvaluator(NarrowRuleset(parent, nil))

	for _, name := range DefaultReadonlyTools {
		if got := child.Evaluate(name, nil); got != agentutils.PermActionAllow {
			t.Fatalf("child must allow %q, got %q", name, got)
		}
	}
	for _, name := range []string{
		"Write", "Edit", "Bash", "skill", "dojo_api",
		"delegate_to_agent", "spawn_agent", "wait_agent",
	} {
		if got := child.Evaluate(name, nil); got != agentutils.PermActionDeny {
			t.Fatalf("child must deny %q, got %q", name, got)
		}
	}

	// 父会话自己的规则集没有被裁剪。
	parentEval := agentutils.NewPermEvaluator(parent)
	for _, name := range []string{"skill", "dojo_api", "delegate_to_agent"} {
		if got := parentEval.Evaluate(name, nil); got != agentutils.PermActionAllow {
			t.Fatalf("parent must keep %q, got %q", name, got)
		}
	}

	// 父 deny Read → 子代理同样 deny（子永不比父更特权）。
	restrictedParent := agentutils.PermFromAllowDenyAsk(
		[]string{"Read"}, nil, []string{"Glob", "Grep", "WebFetch", "WebSearch"},
	)
	restrictedChild := agentutils.NewPermEvaluator(NarrowRuleset(restrictedParent, nil))
	if got := restrictedChild.Evaluate("Read", nil); got != agentutils.PermActionDeny {
		t.Fatalf("child must inherit parent deny for Read, got %q", got)
	}
}

func TestNarrowRulesetCustomWhitelist(t *testing.T) {
	parent := agentutils.PermFromAllowDenyAsk(nil, nil, []string{
		"Read", "Glob", "Grep", "WebFetch", "WebSearch",
	})
	child := agentutils.NewPermEvaluator(NarrowRuleset(parent, []string{"Read", "WebSearch"}))

	for _, name := range []string{"Read", "WebSearch"} {
		if got := child.Evaluate(name, nil); got != agentutils.PermActionAllow {
			t.Fatalf("custom child must allow %q, got %q", name, got)
		}
	}
	for _, name := range []string{"Glob", "Grep", "WebFetch"} {
		if got := child.Evaluate(name, nil); got != agentutils.PermActionDeny {
			t.Fatalf("custom child must deny %q, got %q", name, got)
		}
	}
}

func TestNarrowRulesetEmptyParentDeniesEverything(t *testing.T) {
	// 空父规则集没有 allow 项：只读交集为空，末尾的 * → deny 生效，
	// 子代理拿不到任何工具（与 session 的 restrict-only 语义一致）。
	child := agentutils.NewPermEvaluator(NarrowRuleset(nil, nil))
	for _, name := range DefaultReadonlyTools {
		if got := child.Evaluate(name, nil); got != agentutils.PermActionDeny {
			t.Fatalf("empty-parent child must deny %q, got %q", name, got)
		}
	}
	if got := child.Evaluate("Write", nil); got != agentutils.PermActionDeny {
		t.Fatalf("empty-parent child must deny Write, got %q", got)
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
