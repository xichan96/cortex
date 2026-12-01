package permission

import (
	"testing"
)

// ruleAction returns the action declared for permission in rs, or "".
func ruleAction(rs Ruleset, permission string) Action {
	for _, rule := range rs {
		if rule.Permission == permission {
			return rule.Action
		}
	}
	return ""
}

func TestBuildAgentRulesetEveryModeDispatches(t *testing.T) {
	modes := []AgentMode{
		ModeBuild, ModePlan, ModeExplore, ModeGeneral, ModeSubagent,
		ModeCompaction, ModeTitle, ModeSummary, AgentMode("unknown-mode"),
	}
	for _, mode := range modes {
		t.Run(string(mode), func(t *testing.T) {
			rs := BuildAgentRuleset(mode)
			if len(rs) == 0 {
				t.Fatal("ruleset is empty")
			}
			// Explore deliberately denies every base rule (read-only mode);
			// all other modes keep the defaults for permissions they do not gate.
			if mode == ModeExplore {
				if got := ruleAction(rs, "*"); got != ActionDeny {
					t.Errorf("wildcard action = %q, want deny in explore mode", got)
				}
				return
			}
			if got := ruleAction(rs, "*"); got != ActionAllow {
				t.Errorf("wildcard action = %q, want allow", got)
			}
			if got := ruleAction(rs, "doom_loop"); got != ActionAsk {
				t.Errorf("doom_loop action = %q, want ask", got)
			}
			if got := ruleAction(rs, "external_directory"); got != ActionAsk {
				t.Errorf("external_directory action = %q, want ask", got)
			}
		})
	}
}

func TestBuildAgentRulesetModeGates(t *testing.T) {
	tests := []struct {
		mode      AgentMode
		permanent string
		want      Action
	}{
		{ModeBuild, "question", ActionAllow},
		{ModeBuild, "plan_enter", ActionAllow},
		{ModeBuild, "plan_exit", ActionDeny},
		{ModePlan, "question", ActionAllow},
		{ModePlan, "plan_enter", ActionDeny},
		{ModePlan, "plan_exit", ActionAllow},
		{ModeCompaction, "question", ActionDeny},
		{ModeTitle, "question", ActionDeny},
		{ModeSummary, "question", ActionDeny},
	}
	for _, tc := range tests {
		t.Run(string(tc.mode)+"/"+tc.permanent, func(t *testing.T) {
			rs := BuildAgentRuleset(tc.mode)
			if got := ruleAction(rs, tc.permanent); got != tc.want {
				t.Fatalf("%s %s = %q, want %q", tc.mode, tc.permanent, got, tc.want)
			}
		})
	}
}

func TestBuildAgentRulesetExploreOverridesEveryDefaultRule(t *testing.T) {
	base := DefaultRuleset()
	rs := BuildAgentRuleset(ModeExplore)

	if len(rs) != len(base)+6 {
		t.Fatalf("ruleset length = %d, want %d (defaults plus six read-only tools)", len(rs), len(base)+6)
	}
	for i, rule := range rs[:len(base)] {
		if rule.Permission == "read" {
			// read is appended below as an allow rule; its base entry keeps
			// the extra patterns and must not be turned into a deny.
			if rule.Action != "" {
				t.Errorf("base read action = %q, want empty", rule.Action)
			}
			continue
		}
		if rule.Action != ActionDeny {
			t.Errorf("base rule %d (%s) action = %q, want deny", i, rule.Permission, rule.Action)
		}
	}
	wantAllowed := []string{"Grep", "Glob", "Bash", "WebFetch", "WebSearch", "read"}
	for i, name := range wantAllowed {
		rule := rs[len(base)+i]
		if rule.Permission != name || rule.Action != ActionAllow {
			t.Errorf("appended rule %d = %+v, want %s allow", i, rule, name)
		}
	}
}

func TestBuildAgentRulesetGeneralAndSubagentDenyTodo(t *testing.T) {
	base := DefaultRuleset()
	for _, mode := range []AgentMode{ModeGeneral, ModeSubagent} {
		got := BuildAgentRuleset(mode)
		if len(got) != len(base) {
			t.Fatalf("%s ruleset length = %d, want %d", mode, len(got), len(base))
		}
		for _, permission := range []string{"todoread", "todowrite"} {
			if action := ruleAction(got, permission); action != ActionDeny {
				t.Errorf("%s %s = %q, want deny", mode, permission, action)
			}
		}
	}
}

func TestDefaultRulesetReadEnvOverrides(t *testing.T) {
	rs := DefaultRuleset()
	var read Rule
	for _, rule := range rs {
		if rule.Permission == "read" {
			read = rule
		}
	}
	if read.Action != "" {
		t.Fatalf("read action = %q, want empty (extra patterns decide)", read.Action)
	}
	tests := map[string]Action{
		"*":             ActionAllow,
		"*.env":         ActionAsk,
		"*.env.*":       ActionAsk,
		"*.env.example": ActionAllow,
	}
	for pattern, want := range tests {
		if got, ok := read.Extra[pattern]; !ok || got != want {
			t.Errorf("read extra[%q] = %v (present=%v), want %q", pattern, got, ok, want)
		}
	}

	ev := NewEvaluator(rs)
	if got := ev.Evaluate("Read", map[string]interface{}{"path": "/repo/main.go"}); got != ActionAllow {
		t.Errorf("read main.go = %q, want allow", got)
	}
	if got := ev.Evaluate("Read", map[string]interface{}{"path": "/repo/.env"}); got != ActionAsk {
		t.Errorf("read .env = %q, want ask", got)
	}
	if got := ev.Evaluate("Read", nil); got != ActionAllow {
		t.Errorf("read nil input = %q, want allow", got)
	}
}

func TestSessionRulesetAllowsWorkflowTools(t *testing.T) {
	ev := NewEvaluator(SessionRuleset())
	for _, permission := range []string{"question", "plan_enter", "plan_exit", "Bash", "Edit"} {
		if got := ev.Evaluate(permission, nil); got != ActionAllow {
			t.Errorf("session %s = %q, want allow", permission, got)
		}
	}
	if got := ev.Evaluate("Read", map[string]interface{}{"path": "/repo/.env"}); got != ActionAsk {
		t.Errorf("session .env read = %q, want ask", got)
	}
	if got := ev.Evaluate("doom_loop", nil); got != ActionAsk {
		t.Errorf("session doom_loop = %q, want ask", got)
	}
}

func TestBuildAgentRulesetEvaluation(t *testing.T) {
	tests := []struct {
		mode       AgentMode
		permission string
		want       Action
	}{
		{ModeBuild, "Edit", ActionAllow},
		{ModePlan, "Edit", ActionDeny},
		{ModePlan, "Read", ActionAllow},
		{ModePlan, "question", ActionAllow},
		{ModeSummary, "question", ActionDeny},
		{ModeBuild, "plan_enter", ActionAllow},
		{ModeGeneral, "todowrite", ActionDeny},
		{ModeSubagent, "todoread", ActionDeny},
		{ModeExplore, "Bash", ActionAllow},
		{ModeExplore, "Edit", ActionDeny},
		{ModeExplore, "Read", ActionAllow},
		{ModeBuild, "unknown_tool", ActionAllow},
	}
	for _, tc := range tests {
		t.Run(string(tc.mode)+"/"+tc.permission, func(t *testing.T) {
			ev := NewEvaluator(BuildAgentRuleset(tc.mode))
			if got := ev.Evaluate(tc.permission, nil); got != tc.want {
				t.Fatalf("%s %s = %q, want %q", tc.mode, tc.permission, got, tc.want)
			}
		})
	}
}

func TestBuildAgentRulesetReturnsIndependentCopies(t *testing.T) {
	first := BuildAgentRuleset(ModeBuild)
	for i := range first {
		first[i].Action = ActionDeny
	}
	second := BuildAgentRuleset(ModeBuild)
	if ruleAction(second, "*") != ActionAllow {
		t.Fatal("mutating one ruleset leaked into a later call")
	}
	if ruleAction(second, "question") != ActionAllow {
		t.Fatal("question gate missing from a fresh ruleset")
	}
}
