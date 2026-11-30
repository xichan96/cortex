package preamble

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/xichan96/cortex/agent/types"
)

type recordingSkills struct {
	found     bool
	skill     Skill
	lookups   []string
	expandErr error
	expansion SkillExpansion
	called    bool
	name      string
	args      string
	maxBytes  int
}

func (r *recordingSkills) LookupSkill(_ context.Context, name string) (Skill, bool) {
	r.lookups = append(r.lookups, name)
	return r.skill, r.found
}

func (r *recordingSkills) ExpandSkill(_ context.Context, name, args string, maxBytes int) (SkillExpansion, error) {
	r.called = true
	r.name, r.args, r.maxBytes = name, args, maxBytes
	return r.expansion, r.expandErr
}

func TestExpanderReplacesArgs(t *testing.T) {
	provider := &recordingSkills{
		found: true,
		skill: Skill{Name: "alpha", Path: "/skills/alpha/SKILL.md", AllowedTools: []string{"Read"}},
		expansion: SkillExpansion{
			Text: "<skill>body</skill>",
		},
	}
	var observed ExpandInfo
	expander := &Expander{
		Provider: provider,
		Observe:  func(_ context.Context, info ExpandInfo) { observed = info },
	}
	input := []types.MessagePart{
		types.TextPart{Text: "  /skill:alpha do it  "},
		types.TextPart{Text: "tail"},
	}
	got := expander.Expand(context.Background(), input)
	if got.Skill != "alpha" {
		t.Fatalf("skill = %q", got.Skill)
	}
	if len(got.Parts) != 2 {
		t.Fatalf("parts = %d", len(got.Parts))
	}
	if text, ok := got.Parts[0].(types.TextPart); !ok || text.Text != "do it" {
		t.Fatalf("command should be replaced by args: %#v", got.Parts[0])
	}
	if text, ok := got.Parts[1].(types.TextPart); !ok || text.Text != "tail" {
		t.Fatalf("tail changed: %#v", got.Parts[1])
	}
	if len(got.Extra) != 1 {
		t.Fatalf("extra = %d", len(got.Extra))
	}
	if text, ok := got.Extra[0].(types.TextPart); !ok || text.Text != "<skill>body</skill>" {
		t.Fatalf("extra = %#v", got.Extra[0])
	}
	if provider.name != "alpha" || provider.args != "do it" || provider.maxBytes != DefaultMaxSkillBytes {
		t.Fatalf("provider call = (%q,%q,%d)", provider.name, provider.args, provider.maxBytes)
	}
	// The caller's slice must not be mutated.
	if text := input[0].(types.TextPart); text.Text != "  /skill:alpha do it  " {
		t.Fatalf("input mutated: %#v", input[0])
	}
	if observed.Skill != "alpha" || observed.Path != "/skills/alpha/SKILL.md" ||
		observed.Err != nil || len(observed.AllowedTools) != 1 || observed.Duration < 0 {
		t.Fatalf("observer = %#v", observed)
	}
}

func TestExpanderWithoutArgsRemovesCommand(t *testing.T) {
	provider := &recordingSkills{found: true, expansion: SkillExpansion{Text: "BODY"}}
	expander := &Expander{Provider: provider}
	got := expander.Expand(context.Background(), []types.MessagePart{
		types.TextPart{Text: "/skill:alpha"},
		types.TextPart{Text: "keep"},
	})
	if len(got.Parts) != 1 {
		t.Fatalf("parts = %d, want command removed", len(got.Parts))
	}
	if text := got.Parts[0].(types.TextPart); text.Text != "keep" {
		t.Fatalf("remaining part = %#v", got.Parts[0])
	}
	if provider.args != "" {
		t.Fatalf("args = %q", provider.args)
	}
}

func TestExpanderNotFound(t *testing.T) {
	provider := &recordingSkills{found: false}
	var observed ExpandInfo
	expander := &Expander{
		Provider: provider,
		Observe:  func(_ context.Context, info ExpandInfo) { observed = info },
	}
	input := []types.MessagePart{types.TextPart{Text: "/skill:missing x"}}
	got := expander.Expand(context.Background(), input)
	if got.Skill != "missing" {
		t.Fatalf("skill = %q", got.Skill)
	}
	if provider.called {
		t.Fatal("ExpandSkill should not be called when lookup fails")
	}
	if len(got.Parts) != 1 || got.Parts[0].(types.TextPart).Text != "/skill:missing x" {
		t.Fatalf("parts should be unchanged: %#v", got.Parts)
	}
	if len(got.Extra) != 1 || !strings.Contains(got.Extra[0].(types.TextPart).Text, "not found") {
		t.Fatalf("extra = %#v", got.Extra)
	}
	if observed.Err == nil || observed.Skill != "missing" {
		t.Fatalf("observer = %#v", observed)
	}
}

func TestExpanderFailureAndCustomWording(t *testing.T) {
	provider := &recordingSkills{found: true, expandErr: errors.New("boom"), expansion: SkillExpansion{}}
	expander := &Expander{
		Provider: provider,
		MaxBytes: 128,
		Failure:  func(err error) string { return "FAIL:" + err.Error() },
	}
	got := expander.Expand(context.Background(), []types.MessagePart{types.TextPart{Text: "/skill:a b"}})
	if got.Extra[0].(types.TextPart).Text != "FAIL:boom" {
		t.Fatalf("custom failure = %#v", got.Extra[0])
	}
	if provider.maxBytes != 128 {
		t.Fatalf("maxBytes = %d", provider.maxBytes)
	}
	if len(got.Parts) != 1 || got.Parts[0].(types.TextPart).Text != "/skill:a b" {
		t.Fatalf("parts should be unchanged on failure: %#v", got.Parts)
	}
}

func TestExpanderObserverReportsTruncation(t *testing.T) {
	provider := &recordingSkills{found: true, expansion: SkillExpansion{Text: "x", Truncated: true}}
	var observed ExpandInfo
	expander := &Expander{
		Provider: provider,
		Observe:  func(_ context.Context, info ExpandInfo) { observed = info },
	}
	expander.Expand(context.Background(), []types.MessagePart{types.TextPart{Text: "/skill:a"}})
	if !observed.Truncated {
		t.Fatalf("observer = %#v", observed)
	}
}

func TestExpanderIgnoresNonCommands(t *testing.T) {
	provider := &recordingSkills{found: true}
	expander := &Expander{Provider: provider}
	cases := [][]types.MessagePart{
		nil,
		{types.ImageDataPart{Data: []byte{1}}},
		{types.TextPart{Text: "hello"}},
		{types.TextPart{Text: "/skill:"}},
		{types.TextPart{Text: "/skill:   "}},
	}
	for i, parts := range cases {
		got := expander.Expand(context.Background(), parts)
		if got.Skill != "" || len(got.Extra) != 0 {
			t.Fatalf("case %d expanded unexpectedly: %#v", i, got)
		}
	}
	if len(provider.lookups) != 0 {
		t.Fatalf("provider should not be called: %#v", provider.lookups)
	}
}

func TestExpanderNilProviderReturnsInput(t *testing.T) {
	input := []types.MessagePart{types.TextPart{Text: "/skill:a"}}
	var nilExpander *Expander
	got := nilExpander.Expand(context.Background(), input)
	if len(got.Parts) != 1 || got.Skill != "" {
		t.Fatalf("nil expander = %#v", got)
	}
	got = (&Expander{}).Expand(context.Background(), input)
	if len(got.Parts) != 1 || got.Skill != "" {
		t.Fatalf("nil provider = %#v", got)
	}
}
