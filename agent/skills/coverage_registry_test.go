package skills

import (
	"context"
	"testing"
)

func TestRegistryRegisterIndexesTriggers(t *testing.T) {
	r := NewRegistry()
	skill := &Skill{
		Name: "deploy",
		Triggers: []Trigger{
			{Type: "command", Pattern: " Deploy "},
			{Type: "command", Pattern: "/status"},
			{Type: "keyword", Pattern: " Database "},
			{Type: "regex", Pattern: `deploy (\w+)`},
			{Type: "regex", Pattern: `[`}, // invalid: ignored, not registered
			{Type: "unknown", Pattern: "ignored"},
		},
	}
	r.Register(skill)

	if got, ok := r.LookupCommand("/deploy"); !ok || got != skill {
		t.Errorf("LookupCommand(/deploy) = %v, %v", got, ok)
	}
	if got, ok := r.LookupCommand("/STATUS"); !ok || got != skill {
		t.Errorf("LookupCommand(/STATUS) = %v, %v", got, ok)
	}
	if _, ok := r.LookupCommand("deploy"); ok {
		t.Error("LookupCommand without a leading slash should miss")
	}

	if got, ok := r.LookupKeyword("please inspect the DATABASE now"); !ok || got != skill {
		t.Errorf("LookupKeyword = %v, %v", got, ok)
	}
	if _, ok := r.LookupKeyword("unrelated text"); ok {
		t.Error("LookupKeyword should miss unrelated text")
	}

	matched, groups := r.MatchRegex("please deploy prod now")
	if matched != skill {
		t.Fatalf("MatchRegex skill = %v, want deploy", matched)
	}
	if len(groups) != 2 || groups[1] != "prod" {
		t.Errorf("MatchRegex groups = %v, want capture of prod", groups)
	}
	if matched, groups := r.MatchRegex("nothing to see"); matched != nil || groups != nil {
		t.Errorf("MatchRegex(miss) = %v, %v", matched, groups)
	}

	if len(r.patterns) != 1 {
		t.Fatalf("registered %d regex patterns, want 1 (invalid pattern skipped)", len(r.patterns))
	}
}

func TestRegistryAllAndLoadSkills(t *testing.T) {
	r := NewRegistry()
	skills := []Skill{
		{Name: "alpha"},
		{Name: "beta", Triggers: []Trigger{{Type: "keyword", Pattern: "beta"}}},
	}
	r.LoadSkills(skills)

	all := r.All()
	if len(all) != 2 {
		t.Fatalf("All() = %d skills, want 2", len(all))
	}
	if _, ok := r.Get("alpha"); !ok {
		t.Error("LoadSkills did not register alpha")
	}
	if _, ok := r.Get("missing"); ok {
		t.Error("Get(missing) should miss")
	}
}

func TestRegistryMatchAllDeduplicates(t *testing.T) {
	r := NewRegistry()
	cmdSkill := &Skill{Name: "deploy", Triggers: []Trigger{{Type: "command", Pattern: "/deploy"}}}
	kwSkill := &Skill{Name: "database", Triggers: []Trigger{{Type: "keyword", Pattern: "database"}}}
	dual := &Skill{Name: "dual", Triggers: []Trigger{
		{Type: "keyword", Pattern: "dual"},
		{Type: "regex", Pattern: `dual`},
	}}
	r.LoadSkills([]Skill{*cmdSkill, *kwSkill, *dual})

	matches := r.MatchAll("/deploy database and dual")
	got := make(map[string]bool, len(matches))
	for _, s := range matches {
		got[s.Name] = true
	}
	for _, want := range []string{"deploy", "database", "dual"} {
		if !got[want] {
			t.Errorf("MatchAll missing %q; got %v", want, namesOf(matches))
		}
	}
	if len(matches) != 3 {
		t.Errorf("MatchAll returned %d skills, want 3 (same skill matched twice must be deduped): %v", len(matches), namesOf(matches))
	}

	if matches := r.MatchAll("nothing relevant"); len(matches) != 0 {
		t.Errorf("MatchAll(nothing) = %v, want empty", namesOf(matches))
	}
}

func TestRegistryLoadFromDirs(t *testing.T) {
	r := NewRegistry()
	if err := r.LoadFromDirs(context.Background(), nil, []string{"testdata"}); err != nil {
		t.Fatalf("LoadFromDirs: %v", err)
	}
	if _, ok := r.Get("pdf-tools"); !ok {
		t.Error("pdf-tools not registered")
	}
	if skill, ok := r.LookupCommand("/legacy"); !ok || skill.Name != "legacy-skill" {
		t.Errorf("LookupCommand(/legacy) = %v, %v", skill, ok)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := r.LoadFromDirs(ctx, nil, []string{"testdata"}); err == nil {
		t.Fatal("expected context cancellation error")
	}
}

func namesOf(skills []*Skill) []string {
	out := make([]string, 0, len(skills))
	for _, s := range skills {
		out = append(out, s.Name)
	}
	return out
}
