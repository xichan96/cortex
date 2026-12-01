package utils

import (
	"reflect"
	"sync"
	"testing"
)

func TestPermEvaluatorEvaluate(t *testing.T) {
	t.Parallel()

	rs := PermRuleset{
		{Permission: "read", Action: PermActionAllow},
		{Permission: "edit", Action: PermActionDeny},
		{Permission: "Bash", Action: PermActionAsk},
	}

	tests := []struct {
		name       string
		permission string
		input      map[string]interface{}
		want       PermAction
	}{
		{name: "allow rule", permission: "read", want: PermActionAllow},
		{name: "deny rule", permission: "edit", want: PermActionDeny},
		{name: "ask rule", permission: "Bash", want: PermActionAsk},
		{name: "unknown permission fails closed", permission: "unknown", want: PermActionDeny},
		{name: "unknown with input fails closed", permission: "unknown", input: map[string]interface{}{"path": "x"}, want: PermActionDeny},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := NewPermEvaluator(rs).Evaluate(tt.permission, tt.input); got != tt.want {
				t.Fatalf("Evaluate(%q, %v) = %q, want %q", tt.permission, tt.input, got, tt.want)
			}
		})
	}
}

func TestPermEvaluatorWildcardPermission(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		rules PermRuleset
		perm  string
		want  PermAction
	}{
		{
			name:  "wildcard allow covers unknown tool",
			rules: PermRuleset{{Permission: "*", Action: PermActionAllow}},
			perm:  "anything",
			want:  PermActionAllow,
		},
		{
			name: "specific rule wins over earlier wildcard",
			rules: PermRuleset{
				{Permission: "*", Action: PermActionAllow},
				{Permission: "Bash", Action: PermActionDeny},
			},
			perm: "Bash",
			want: PermActionDeny, // specific rules take precedence over "*"
		},
		{
			name: "specific rule wins case-insensitively",
			rules: PermRuleset{
				{Permission: "*", Action: PermActionAllow},
				{Permission: "edit", Action: PermActionDeny},
			},
			perm: "Edit",
			want: PermActionDeny,
		},
		{
			name: "later wildcard cannot override earlier specific rule",
			rules: PermRuleset{
				{Permission: "Bash", Action: PermActionDeny},
				{Permission: "*", Action: PermActionAllow},
			},
			perm: "Bash",
			want: PermActionDeny,
		},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := NewPermEvaluator(tt.rules).Evaluate(tt.perm, nil); got != tt.want {
				t.Fatalf("Evaluate(%q) = %q, want %q", tt.perm, got, tt.want)
			}
		})
	}
}

func TestPermEvaluatorFirstMatchWins(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		rules PermRuleset
		want  PermAction
	}{
		{
			name: "deny before allow",
			rules: PermRuleset{
				{Permission: "x", Action: PermActionDeny},
				{Permission: "x", Action: PermActionAllow},
			},
			want: PermActionDeny,
		},
		{
			name: "allow before deny",
			rules: PermRuleset{
				{Permission: "x", Action: PermActionAllow},
				{Permission: "x", Action: PermActionDeny},
			},
			want: PermActionAllow,
		},
		{
			name: "ask before allow",
			rules: PermRuleset{
				{Permission: "x", Action: PermActionAsk},
				{Permission: "x", Action: PermActionAllow},
			},
			want: PermActionAsk,
		},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := NewPermEvaluator(tt.rules).Evaluate("x", nil); got != tt.want {
				t.Fatalf("Evaluate() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestPermEvaluatorExtraDefaultWithInput(t *testing.T) {
	t.Parallel()

	// A rule with only an Extra "*" default applies only when input is
	// non-nil; without input there is nothing to match and the evaluator
	// falls through to deny.
	rs := PermRuleset{
		{Permission: "exec", Extra: map[string]interface{}{"*": string(PermActionAllow)}},
	}
	ev := NewPermEvaluator(rs)

	if got := ev.Evaluate("exec", map[string]interface{}{"command": "ls"}); got != PermActionAllow {
		t.Fatalf("Evaluate(with input) = %q, want allow", got)
	}
	if got := ev.Evaluate("exec", nil); got != PermActionDeny {
		t.Fatalf("Evaluate(nil input) = %q, want deny", got)
	}
}

func TestPermEvaluatorExtraPatternsBeatDefault(t *testing.T) {
	t.Parallel()

	rs := PermRuleset{
		{Permission: "read", Extra: map[string]interface{}{
			"*":             string(PermActionAllow),
			"*.env":         string(PermActionAsk),
			"*.env.example": string(PermActionAllow),
		}},
	}
	ev := NewPermEvaluator(rs)

	tests := []struct {
		path string
		want PermAction
	}{
		{"main.go", PermActionAllow},
		{"/repo/.env", PermActionAsk},
		{"/repo/.env.example", PermActionAllow}, // longest pattern wins
	}
	for _, tt := range tests {
		if got := ev.Evaluate("read", map[string]interface{}{"path": tt.path}); got != tt.want {
			t.Fatalf("Evaluate(read, %q) = %q, want %q", tt.path, got, tt.want)
		}
	}
}

func TestPermEvaluatorExternalDirectory(t *testing.T) {
	t.Parallel()

	// Existing factory semantics: an external_directory rule asking for
	// confirmation keeps asking even with a path in the input.
	rs := PermRuleset{
		{Permission: "external_directory", Action: PermActionAsk, Extra: map[string]interface{}{"*": string(PermActionAllow)}},
	}
	if got := NewPermEvaluator(rs).Evaluate("external_directory", map[string]interface{}{"path": "/outside"}); got != PermActionAsk {
		t.Fatalf("Evaluate(external_directory) = %q, want ask", got)
	}
}

func TestPermEvaluatorMerge(t *testing.T) {
	t.Parallel()

	ev := NewPermEvaluator(PermRuleset{{Permission: "read", Action: PermActionAllow}})
	ev.Merge(PermRuleset{
		{Permission: "edit", Action: PermActionDeny},
		{Permission: "read", Action: PermActionDeny},
	})

	if got := len(ev.Ruleset); got != 3 {
		t.Fatalf("Ruleset length = %d, want 3", got)
	}
	if got := ev.Evaluate("edit", nil); got != PermActionDeny {
		t.Fatalf("merged edit = %q, want deny", got)
	}
	// Merged rules append after the existing ones, so the original allow wins.
	if got := ev.Evaluate("read", nil); got != PermActionAllow {
		t.Fatalf("read = %q, want original allow to win", got)
	}
}

func TestPermEvaluatorConcurrent(t *testing.T) {
	t.Parallel()

	ev := NewPermEvaluator(PermRuleset{{Permission: "read", Action: PermActionAllow}})
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			switch i % 2 {
			case 0:
				for j := 0; j < 100; j++ {
					if got := ev.Evaluate("read", nil); got != PermActionAllow {
						t.Errorf("Evaluate() = %q, want allow", got)
						return
					}
				}
			default:
				ev.Merge(PermRuleset{{Permission: "tool", Action: PermActionAsk}})
			}
		}()
	}
	wg.Wait()
}

func TestPermEvaluatePattern(t *testing.T) {
	t.Parallel()

	rs := PermRuleset{
		{Permission: "read", Action: PermActionDeny, Pattern: "*.env"},
		{Permission: "read", Action: PermActionAllow},
		{Permission: "*", Action: PermActionAsk},
	}

	tests := []struct {
		name       string
		permission string
		target     string
		want       PermAction
		wantPerm   string
	}{
		{name: "pattern matches first", permission: "read", target: ".env", want: PermActionDeny, wantPerm: "read"},
		{name: "falls through to plain rule", permission: "read", target: "main.go", want: PermActionAllow, wantPerm: "read"},
		{name: "wildcard permission", permission: "other", target: "main.go", want: PermActionAsk, wantPerm: "*"},
		{name: "wildcard catches unknown permission", permission: "missing", target: "main.go", want: PermActionAsk, wantPerm: "*"},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rule := PermEvaluate(tt.permission, tt.target, rs)
			if rule.Action != tt.want || rule.Permission != tt.wantPerm {
				t.Fatalf("PermEvaluate(%q, %q) = %+v, want action %q permission %q",
					tt.permission, tt.target, rule, tt.want, tt.wantPerm)
			}
		})
	}

	// Without a wildcard rule an unknown permission fails closed.
	rule := PermEvaluate("missing", "main.go", rs[:2])
	if rule.Action != PermActionDeny || rule.Permission != "missing" {
		t.Fatalf("PermEvaluate(unknown) = %+v, want deny/missing", rule)
	}
}

func TestPermFromConfig(t *testing.T) {
	t.Parallel()

	ruleset := PermFromConfig(map[string]interface{}{
		"read":  "allow",
		"edit":  "deny",
		"Bash":  "ask",
		"exec":  map[string]interface{}{"*": "deny"},
		"other": map[string]interface{}{"pattern:*_test.go": "ask"},
	})

	byPerm := make(map[string]PermRule, len(ruleset))
	for _, rule := range ruleset {
		byPerm[rule.Permission] = rule
	}

	if got := len(ruleset); got != 5 {
		t.Fatalf("len(ruleset) = %d, want 5: %+v", got, ruleset)
	}
	for perm, want := range map[string]PermAction{
		"read":  PermActionAllow,
		"edit":  PermActionDeny,
		"Bash":  PermActionAsk,
		"exec":  PermActionDeny,
		"other": PermAction(""), // pattern-only rule has no action of its own
	} {
		if got := byPerm[perm].Action; got != want {
			t.Fatalf("%s action = %q, want %q", perm, got, want)
		}
	}
	if got := byPerm["other"].Pattern; got != "*_test.go" {
		t.Fatalf("pattern = %q, want *_test.go", got)
	}

	// A wildcard permission is always appended last so specific rules win.
	wild := PermFromConfig(map[string]interface{}{
		"*":    "allow",
		"read": "deny",
	})
	if len(wild) != 2 || wild[0].Permission != "read" || wild[1].Permission != "*" {
		t.Fatalf("wildcard ordering = %+v, want read then *", wild)
	}
}

func TestPermFromAllowDenyAsk(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		denied  []string
		ask     []string
		allowed []string
		want    PermRuleset
	}{
		{
			name: "empty",
			want: nil,
		},
		{
			name:    "order is deny ask allow wildcard",
			denied:  []string{"Bash"},
			ask:     []string{"Edit"},
			allowed: []string{"Read"},
			want: PermRuleset{
				{Permission: "Bash", Action: PermActionDeny},
				{Permission: "Edit", Action: PermActionAsk},
				{Permission: "Read", Action: PermActionAllow},
				{Permission: "*", Action: PermActionDeny},
			},
		},
		{
			name:   "no wildcard when allow list empty",
			denied: []string{"Bash"},
			want:   PermRuleset{{Permission: "Bash", Action: PermActionDeny}},
		},
		{
			name:    "wildcard with only allow list",
			allowed: []string{"Read", "Glob"},
			want: PermRuleset{
				{Permission: "Read", Action: PermActionAllow},
				{Permission: "Glob", Action: PermActionAllow},
				{Permission: "*", Action: PermActionDeny},
			},
		},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := PermFromAllowDenyAsk(tt.denied, tt.ask, tt.allowed)
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("PermFromAllowDenyAsk() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestPermMerge(t *testing.T) {
	t.Parallel()

	a := PermRuleset{{Permission: "a", Action: PermActionAllow}}
	b := PermRuleset{{Permission: "b", Action: PermActionDeny}}
	c := PermRuleset{{Permission: "c", Action: PermActionAsk}}

	got := PermMerge(a, b, c)
	want := PermRuleset{
		{Permission: "a", Action: PermActionAllow},
		{Permission: "b", Action: PermActionDeny},
		{Permission: "c", Action: PermActionAsk},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("PermMerge() = %+v, want %+v", got, want)
	}

	if empty := PermMerge(); len(empty) != 0 {
		t.Fatalf("PermMerge() = %+v, want nil", empty)
	}
}
