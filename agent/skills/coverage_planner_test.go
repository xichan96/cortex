package skills

import (
	"context"
	"strings"
	"testing"
)

func TestPlannerContextCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	plan, err := NewPlanner(NewRegistry()).Plan(ctx, "anything")
	if err == nil {
		t.Fatal("expected context cancellation error")
	}
	if plan != nil {
		t.Fatalf("plan = %+v, want nil", plan)
	}
}

func TestPlannerNoMatches(t *testing.T) {
	r := NewRegistry()
	r.Register(&Skill{Name: "alpha", Triggers: []Trigger{{Type: "keyword", Pattern: "alpha"}}})

	plan, err := NewPlanner(r).Plan(context.Background(), "nothing relevant here")
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if plan == nil || len(plan.Steps) != 0 {
		t.Fatalf("plan = %+v, want an empty plan", plan)
	}
}

func TestPlannerMissingDependency(t *testing.T) {
	r := NewRegistry()
	r.Register(&Skill{
		Name:         "needs-ghost",
		Triggers:     []Trigger{{Type: "keyword", Pattern: "ghost"}},
		Dependencies: []string{"ghost"},
	})

	plan, err := NewPlanner(r).Plan(context.Background(), "run ghost")
	if err == nil {
		t.Fatalf("Plan = %+v, want a missing-dependency error", plan)
	}
	if !strings.Contains(err.Error(), "ghost") || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("error = %q, want it to name the missing dependency", err)
	}
}

func TestPlannerCircularDependencyStops(t *testing.T) {
	r := NewRegistry()
	r.Register(&Skill{
		Name:         "cycle-a",
		Triggers:     []Trigger{{Type: "keyword", Pattern: "cycle-a"}},
		Dependencies: []string{"cycle-b"},
	})
	r.Register(&Skill{
		Name:         "cycle-b",
		Triggers:     []Trigger{{Type: "keyword", Pattern: "cycle-b"}},
		Dependencies: []string{"cycle-a"},
	})

	plan, err := NewPlanner(r).Plan(context.Background(), "cycle-a and cycle-b")
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if plan == nil {
		t.Fatal("plan = nil, want a non-nil empty plan")
	}
	if len(plan.Steps) != 0 {
		t.Fatalf("steps = %+v, want none when every remaining skill is blocked", plan.Steps)
	}
}

func TestGetSkillNames(t *testing.T) {
	got := getSkillNames(map[string]*Skill{
		"alpha": {},
		"beta":  {},
	})
	if len(got) != 2 {
		t.Fatalf("getSkillNames = %v, want 2 names", got)
	}
	seen := map[string]bool{}
	for _, name := range got {
		seen[name] = true
	}
	if !seen["alpha"] || !seen["beta"] {
		t.Fatalf("getSkillNames = %v, want alpha and beta", got)
	}
	if got := getSkillNames(nil); len(got) != 0 {
		t.Fatalf("getSkillNames(nil) = %v, want empty", got)
	}
}
