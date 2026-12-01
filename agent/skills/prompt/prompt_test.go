package prompt

import (
	"strings"
	"testing"
)

func TestBuildSystemPromptInjectionEmpty(t *testing.T) {
	t.Parallel()

	if got := BuildSystemPromptInjection(nil); got != "" {
		t.Fatalf("nil skills = %q, want empty", got)
	}
	if got := BuildSystemPromptInjection([]Entry{}); got != "" {
		t.Fatalf("empty skills = %q, want empty", got)
	}
}

func TestBuildSystemPromptInjectionFullEntry(t *testing.T) {
	t.Parallel()

	got := BuildSystemPromptInjection([]Entry{{
		Name:         "deploy",
		Description:  "Ship the service",
		Path:         "/skills/deploy/SKILL.md",
		WhenToUse:    "when releasing",
		Paths:        []string{"deploy/**", "k8s/*.yaml"},
		AllowedTools: []string{"Bash", "Read"},
	}})

	wants := []string{
		"\n\n",
		injectionHeader,
		"- Name: deploy\n",
		"  Description: Ship the service\n",
		"  Definition File: /skills/deploy/SKILL.md\n",
		"  When to use: when releasing\n",
		"  Active when path matches: deploy/**, k8s/*.yaml\n",
		"  Allowed tools: Bash, Read\n",
		usageProtocol,
	}
	for _, want := range wants {
		if !strings.Contains(got, want) {
			t.Errorf("prompt missing %q\n%s", want, got)
		}
	}
	if !strings.HasSuffix(got, usageProtocol) {
		t.Errorf("usage protocol must terminate the prompt")
	}
}

func TestBuildSystemPromptInjectionOmitsEmptyOptionalFields(t *testing.T) {
	t.Parallel()

	got := BuildSystemPromptInjection([]Entry{{
		Name: "minimal",
		Path: "/skills/minimal/SKILL.md",
	}})

	for _, unwanted := range []string{"  Description:", "  When to use:", "  Active when path matches:", "  Allowed tools:"} {
		if strings.Contains(got, unwanted) {
			t.Errorf("prompt unexpectedly contains %q\n%s", unwanted, got)
		}
	}
	if !strings.Contains(got, "- Name: minimal\n") {
		t.Errorf("prompt missing name\n%s", got)
	}
	if !strings.Contains(got, "  Definition File: /skills/minimal/SKILL.md\n") {
		t.Errorf("prompt missing definition file\n%s", got)
	}
}

func TestBuildSystemPromptInjectionMultipleEntriesPreserveOrder(t *testing.T) {
	t.Parallel()

	got := BuildSystemPromptInjection([]Entry{
		{Name: "first", Path: "/a"},
		{Name: "second", Path: "/b"},
	})

	first := strings.Index(got, "- Name: first")
	second := strings.Index(got, "- Name: second")
	if first < 0 || second < 0 || first > second {
		t.Fatalf("entries out of order (first=%d second=%d)\n%s", first, second, got)
	}
	if strings.Count(got, "Definition File:") != 2 {
		t.Fatalf("expected two definition lines\n%s", got)
	}
}

func TestBuildSystemPromptInjectionWithTriggersEmpty(t *testing.T) {
	t.Parallel()

	if got := BuildSystemPromptInjectionWithTriggers(nil); got != "" {
		t.Fatalf("nil skills = %q, want empty", got)
	}
	if got := BuildSystemPromptInjectionWithTriggers([]*EntryWithTriggers{}); got != "" {
		t.Fatalf("empty skills = %q, want empty", got)
	}
}

func TestBuildSystemPromptInjectionWithTriggersFullEntry(t *testing.T) {
	t.Parallel()

	got := BuildSystemPromptInjectionWithTriggers([]*EntryWithTriggers{{
		Name:        "deploy",
		Description: "Ship the service",
		Triggers: []Trigger{
			{Type: "keyword", Pattern: "deploy"},
			{Type: "glob", Pattern: "*.yaml"},
		},
		WhenToUse:    "when releasing",
		Paths:        []string{"deploy/**"},
		AllowedTools: []string{"Bash"},
	}})

	wants := []string{
		"\n\n",
		triggersHeader,
		"### deploy\n",
		"Ship the service\n",
		"Triggers: keyword:deploy, glob:*.yaml\n",
		"When to use: when releasing\n",
		"Active when path matches: deploy/**\n",
		"Allowed tools: Bash\n",
		triggersFooter,
	}
	for _, want := range wants {
		if !strings.Contains(got, want) {
			t.Errorf("prompt missing %q\n%s", want, got)
		}
	}
	if !strings.HasSuffix(got, triggersFooter) {
		t.Errorf("triggers footer must terminate the prompt")
	}
}

func TestBuildSystemPromptInjectionWithTriggersOmitsEmptyFields(t *testing.T) {
	t.Parallel()

	got := BuildSystemPromptInjectionWithTriggers([]*EntryWithTriggers{{
		Name:        "minimal",
		Description: "",
	}})

	for _, unwanted := range []string{"Triggers:", "When to use:", "Active when path matches:", "Allowed tools:"} {
		if strings.Contains(got, unwanted) {
			t.Errorf("prompt unexpectedly contains %q\n%s", unwanted, got)
		}
	}
	if !strings.Contains(got, "### minimal\n") {
		t.Errorf("prompt missing heading\n%s", got)
	}
}

func TestBuildSystemPromptInjectionWithTriggersMultipleEntries(t *testing.T) {
	t.Parallel()

	got := BuildSystemPromptInjectionWithTriggers([]*EntryWithTriggers{
		{Name: "first", Description: "one"},
		{Name: "second", Description: "two", Triggers: []Trigger{{Type: "keyword", Pattern: "two"}}},
	})

	first := strings.Index(got, "### first")
	second := strings.Index(got, "### second")
	if first < 0 || second < 0 || first > second {
		t.Fatalf("entries out of order (first=%d second=%d)\n%s", first, second, got)
	}
}
