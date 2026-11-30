package preamble

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xichan96/cortex/agent/context/attachment"
)

type fakeSkills struct {
	found    map[string]Skill
	expanded map[string]SkillExpansion
}

func (f *fakeSkills) LookupSkill(_ context.Context, name string) (Skill, bool) {
	skill, ok := f.found[name]
	return skill, ok
}

func (f *fakeSkills) ExpandSkill(_ context.Context, name, _ string, _ int) (SkillExpansion, error) {
	return f.expanded[name], nil
}

func TestBuildEmptyItemsReturnsPrefix(t *testing.T) {
	builder := &Builder{}
	if got := builder.Build(context.Background(), Request{Prefix: "PREFIX"}); got != "PREFIX" {
		t.Fatalf("empty build = %q", got)
	}
	var nilBuilder *Builder
	if got := nilBuilder.Build(context.Background(), Request{Prefix: "P"}); got != "P" {
		t.Fatalf("nil builder = %q", got)
	}
}

func TestBuildFileSkillResearchReference(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("hello file"), 0o600); err != nil {
		t.Fatal(err)
	}
	skills := &fakeSkills{found: map[string]Skill{"alpha": {Name: "alpha"}}}
	builder := &Builder{Skills: skills}

	items := []attachment.Attachment{
		{Kind: attachment.KindFile, Ref: "a.txt"},
		{Kind: attachment.KindFile, Ref: "missing.txt"},
		{Kind: attachment.KindSkill, Ref: "alpha"},
		{Kind: attachment.KindSkill, Ref: "beta", Title: "Beta"},
		{Kind: attachment.KindResearch, Ref: "r1", Title: "Search", Content: "snippet"},
		{Kind: attachment.KindReference, Ref: "m#1", Title: "pic"},
		{Kind: attachment.KindReference, Ref: "m#2", Title: "broken"},
	}
	got := builder.Build(context.Background(), Request{
		Items:       items,
		Roots:       []string{root},
		RefFailures: map[string]string{"m#2": "gone"},
	})
	for _, want := range []string{
		"hello file",
		"read failed",
		"### Skill: alpha",
		"this skill is fixed",
		"### Skill: Beta",
		"skill not found",
		"### Research: Search",
		"snippet",
		"### Reference: pic",
		"image attached to this turn",
		"### Reference: broken",
		"image not attached: gone",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("preamble missing %q:\n%s", want, got)
		}
	}
}

func TestBuildTruncatesAfterBudget(t *testing.T) {
	builder := &Builder{}
	items := []attachment.Attachment{
		{Kind: attachment.KindResearch, Ref: "a", Content: strings.Repeat("a", 40)},
		{Kind: attachment.KindResearch, Ref: "b", Content: strings.Repeat("b", 40)},
		{Kind: attachment.KindResearch, Ref: "c", Content: strings.Repeat("c", 40)},
	}
	got := builder.Build(context.Background(), Request{Items: items, MaxRunes: 120})
	if !strings.Contains(got, "Attachment budget exceeded") {
		t.Fatalf("missing truncation note:\n%s", got)
	}
	if strings.Contains(got, strings.Repeat("c", 40)) {
		t.Fatalf("later item should be omitted:\n%s", got)
	}
	if !strings.Contains(got, "【End of attachments】") {
		t.Fatalf("footer missing after truncation:\n%s", got)
	}
}

func TestBuildLocalizedRenderer(t *testing.T) {
	builder := &Builder{Renderer: Renderer{
		Header:            "HEAD\n",
		Footer:            "\nEND\n",
		FileHeading:       func(ref string) string { return "[F:" + ref + "]\n" },
		ReferenceHeading:  func(string) string { return "[R]\n" },
		ReferenceAttached: "ok\n",
	}}
	got := builder.Build(context.Background(), Request{Items: []attachment.Attachment{
		{Kind: attachment.KindReference, Ref: "m#1"},
	}})
	if got != "HEAD\n[R]\nok\n\nEND\n" {
		t.Fatalf("localized render = %q", got)
	}
}

func TestRendererDefaults(t *testing.T) {
	r := Renderer{}.withDefaults()
	if r.Header == "" || r.Footer == "" || r.Truncated == "" ||
		r.FileHeading("x") == "" || r.FileUnavailable == "" ||
		r.SkillHeading("x") == "" || r.SkillAvailable == "" || r.SkillUnavailable == "" ||
		r.ResearchHeading("x") == "" || r.ReferenceHeading("x") == "" ||
		r.ReferenceAttached == "" || r.ReferenceFailed("x") == "" {
		t.Fatalf("default renderer has empty fields: %#v", r)
	}
}
