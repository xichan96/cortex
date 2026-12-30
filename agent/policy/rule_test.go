package policy

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestDefaultRulesLoad(t *testing.T) {
	rules := DefaultRules()
	if len(rules) == 0 {
		t.Fatal("DefaultRules returned no rules")
	}
	for _, r := range rules {
		if r.Source != SourceBuiltin {
			t.Errorf("rule %s: Source = %q, want %q", r.ID, r.Source, SourceBuiltin)
		}
	}
}

func TestLoadRejectsBrokenRules(t *testing.T) {
	cases := []struct {
		name string
		yaml string
		want string
	}{
		{
			name: "empty",
			yaml: "   ",
			want: "empty",
		},
		{
			name: "missing id",
			yaml: "rules:\n  - pattern: [ls]\n    decision: allow\n",
			want: "missing an id",
		},
		{
			name: "duplicate id",
			yaml: "rules:\n  - id: a\n    pattern: [ls]\n    decision: allow\n  - id: a\n    pattern: [pwd]\n    decision: allow\n",
			want: "duplicate rule id",
		},
		{
			name: "empty pattern",
			yaml: "rules:\n  - id: a\n    pattern: []\n    decision: allow\n",
			want: "empty pattern",
		},
		{
			name: "bad decision",
			yaml: "rules:\n  - id: a\n    pattern: [ls]\n    decision: maybe\n",
			want: "unknown decision",
		},
		{
			name: "bad argv_regex",
			yaml: "rules:\n  - id: a\n    pattern: [ls]\n    argv_regex: '('\n    decision: allow\n",
			want: "invalid argv_regex",
		},
		{
			name: "match example does not match",
			yaml: "rules:\n  - id: a\n    pattern: [git, push]\n    decision: allow\n    match: [ls -la]\n",
			want: "did not match",
		},
		{
			name: "not_match example matches",
			yaml: "rules:\n  - id: a\n    pattern: [git, push]\n    decision: allow\n    not_match: [git push origin main]\n",
			want: "unexpectedly matched",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load([]byte(tc.yaml))
			if err == nil {
				t.Fatalf("Load(%s) succeeded, want error containing %q", tc.name, tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestLoadAcceptsJSONAndYAML(t *testing.T) {
	jsonRules := `{"rules":[{"id":"ls","pattern":["ls"],"decision":"allow","match":["ls -la"]}]}`
	rs, err := Load([]byte(jsonRules))
	if err != nil {
		t.Fatalf("JSON load: %v", err)
	}
	if len(rs.Rules) != 1 || rs.Rules[0].ID != "ls" {
		t.Fatalf("JSON rules = %+v", rs.Rules)
	}

	yamlRules := "rules:\n  - id: ls\n    pattern: [ls]\n    decision: allow\n    match: [ls -la]\n"
	rs, err = Load([]byte(yamlRules))
	if err != nil {
		t.Fatalf("YAML load: %v", err)
	}
	if len(rs.Rules) != 1 || rs.Rules[0].Decision != DecisionAllow {
		t.Fatalf("YAML rules = %+v", rs.Rules)
	}
}

func TestEngineEvaluate(t *testing.T) {
	engine := NewEngine(DefaultRules())

	cases := []struct {
		cmd  string
		want Decision
	}{
		{"ls -la /tmp", DecisionAllow},
		{"git status", DecisionAllow},
		{"rm -rf /tmp/x", DecisionPrompt},
		{"rm -rf /", DecisionForbidden},
		{"sudo apt install x", DecisionForbidden},
		{"bash -c 'id'", DecisionForbidden},
		{"cat ~/.ssh/id_rsa", DecisionForbidden},
		{"curl -s http://10.0.0.5/admin", DecisionPrompt},
		{"echo $(id)", DecisionPrompt},
		{"some-unknown-tool --flag", DecisionPrompt},
		{"", DecisionPrompt},
	}
	for _, tc := range cases {
		res := engine.Evaluate(tc.cmd, EvalOptions{})
		if res.Decision != tc.want {
			t.Errorf("Evaluate(%q) = %s, want %s (%s)", tc.cmd, res.Decision, tc.want, res.Summary())
		}
	}
}

func TestEngineAbsolutePathNormalization(t *testing.T) {
	engine := NewEngine(DefaultRules())
	res := engine.Evaluate("/bin/ls -la", EvalOptions{})
	if res.Decision != DecisionAllow {
		t.Fatalf("/bin/ls should be normalized to ls and allowed: %s", res.Summary())
	}
}

func TestEngineRedirectEscalation(t *testing.T) {
	engine := NewEngine(DefaultRules())
	res := engine.Evaluate("echo hi > /etc/hosts", EvalOptions{WorkspaceDir: t.TempDir()})
	if res.Decision < DecisionPrompt {
		t.Fatalf("redirect outside workspace should escalate: %s", res.Summary())
	}
}

func yamlNode(t *testing.T, src string) *yaml.Node {
	t.Helper()
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(src), &doc); err != nil {
		t.Fatalf("parse yaml: %v", err)
	}
	if len(doc.Content) == 0 {
		t.Fatal("empty yaml document")
	}
	return doc.Content[0]
}

func TestPatternElemShapes(t *testing.T) {
	var p Pattern
	if err := p.UnmarshalYAML(yamlNode(t, `["rm", ["-rf", "-r"]]`)); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(p) != 2 || len(p[1].Alts) != 2 {
		t.Fatalf("pattern = %+v", p)
	}
	if !p.Match([]string{"rm", "-rf", "/tmp"}) {
		t.Fatal("rm -rf /tmp should match")
	}
	if p.Match([]string{"rm", "/tmp"}) {
		t.Fatal("rm /tmp should not match")
	}
	if got := p.Render(); got[0] != "rm" || got[1] != "[-rf|-r]" {
		t.Fatalf("Render = %v", got)
	}
}
