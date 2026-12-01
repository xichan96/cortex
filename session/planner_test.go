package session

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func newPlanner(t *testing.T, reply string, autoApprove bool, schemas []map[string]interface{}) *PlannerHelper {
	t.Helper()
	return NewPlannerHelper(true, "think first", autoApprove, &plannerTestProvider{reply: reply}, schemas)
}

func TestPlannerDisabled(t *testing.T) {
	p := NewPlannerHelper(true, "p", false, nil, nil)
	if p.IsEnabled() {
		t.Fatal("planner without an LLM provider must be disabled")
	}
	plan, err := p.CreatePlan(context.Background(), "hi")
	if plan != nil || err != nil {
		t.Fatalf("CreatePlan = (%+v, %v), want nil/nil", plan, err)
	}
	if p.ShouldEnterPlanMode("please plan this") {
		t.Error("disabled planner must not request plan mode")
	}
}

func TestPlannerCreatePlanVariants(t *testing.T) {
	const planJSON = `{"plan":{"goal":"g","reasoning":"r","steps":[{"index":0,"tool":"bash","input":{"cmd":"ls"}}]}}`

	t.Run("fenced JSON", func(t *testing.T) {
		p := newPlanner(t, "```json\n"+planJSON+"\n```", false, nil)
		plan, err := p.CreatePlan(context.Background(), "go")
		if err != nil {
			t.Fatalf("CreatePlan: %v", err)
		}
		if plan.Goal != "g" || plan.Reasoning != "r" || len(plan.Steps) != 1 || plan.Steps[0].Tool != "bash" {
			t.Fatalf("plan = %+v", plan)
		}
	})

	t.Run("bare steps array", func(t *testing.T) {
		p := newPlanner(t, `[{"index":0,"tool":"bash","input":{}}]`, false, nil)
		plan, err := p.CreatePlan(context.Background(), "original input")
		if err != nil {
			t.Fatalf("CreatePlan: %v", err)
		}
		if plan.Goal != "original input" || len(plan.Steps) != 1 {
			t.Fatalf("plan = %+v", plan)
		}
	})

	t.Run("no steps", func(t *testing.T) {
		p := newPlanner(t, `{"plan":{"goal":"g","steps":[]}}`, false, nil)
		if _, err := p.CreatePlan(context.Background(), "go"); err == nil {
			t.Fatal("expected an error for an empty plan")
		}
	})

	t.Run("invalid JSON", func(t *testing.T) {
		p := newPlanner(t, "not json", false, nil)
		if _, err := p.CreatePlan(context.Background(), "go"); err == nil {
			t.Fatal("expected a parse error")
		}
	})

	t.Run("provider error", func(t *testing.T) {
		p := NewPlannerHelper(true, "p", false, &plannerTestProvider{err: errors.New("llm down")}, nil)
		if _, err := p.CreatePlan(context.Background(), "go"); err == nil || !strings.Contains(err.Error(), "llm down") {
			t.Fatalf("err = %v, want provider error", err)
		}
	})

	t.Run("tool schema prompt", func(t *testing.T) {
		p := newPlanner(t, planJSON, false, []map[string]interface{}{
			{"name": "bash", "description": "run commands"},
			{"name": 1},                // malformed schema: ignored
			{"description": "no name"}, // malformed schema: ignored
		})
		prompt := p.buildSystemPrompt()
		if !strings.Contains(prompt, "- bash: run commands") {
			t.Fatalf("prompt missing tool schema line:\n%s", prompt)
		}
	})
}

func TestPlannerModes(t *testing.T) {
	plan := &Plan{Goal: "g"}

	t.Run("auto approve flag", func(t *testing.T) {
		p := newPlanner(t, "", true, nil)
		if !p.RequestApproval(context.Background(), plan) {
			t.Fatal("autoApprove planner must approve")
		}
	})

	t.Run("mode auto", func(t *testing.T) {
		p := newPlanner(t, "", false, nil)
		p.SetMode(PlanModeAuto)
		if p.GetMode() != PlanModeAuto {
			t.Fatalf("GetMode = %q", p.GetMode())
		}
		if !p.RequestApproval(context.Background(), plan) {
			t.Fatal("PlanModeAuto must approve")
		}
	})

	t.Run("mode never", func(t *testing.T) {
		p := newPlanner(t, "", false, nil)
		p.SetMode(PlanModeNever)
		if p.RequestApproval(context.Background(), plan) {
			t.Fatal("PlanModeNever must reject")
		}
	})

	t.Run("mode ask approves", func(t *testing.T) {
		p := newPlanner(t, "", false, nil)
		go p.Approve(true)
		if !p.RequestApproval(context.Background(), plan) {
			t.Fatal("Approve(true) should approve the plan")
		}
	})

	t.Run("approval channel rejects", func(t *testing.T) {
		p := newPlanner(t, "", false, nil)
		ch := p.ApprovalChan()
		ch <- PlanApproval{Approved: false}
		if p.RequestApproval(context.Background(), plan) {
			t.Fatal("rejection via ApprovalChan should reject")
		}
	})

	t.Run("context cancel rejects", func(t *testing.T) {
		p := newPlanner(t, "", false, nil)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if p.RequestApproval(ctx, plan) {
			t.Fatal("canceled context must reject")
		}
	})

	t.Run("deadline rejects", func(t *testing.T) {
		p := newPlanner(t, "", false, nil)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Millisecond)
		defer cancel()
		if p.RequestApproval(ctx, plan) {
			t.Fatal("expired deadline must reject")
		}
	})
}

func TestPlannerShouldEnterPlanMode(t *testing.T) {
	p := newPlanner(t, "", false, nil)
	if !p.ShouldEnterPlanMode("please Design the API") {
		t.Error("keyword 'design' (case-insensitive) should trigger plan mode")
	}
	if !p.ShouldEnterPlanMode("给我一个计划") {
		t.Error("Chinese keyword should trigger plan mode")
	}
	if p.ShouldEnterPlanMode("just say hi") {
		t.Error("unrelated input must not trigger plan mode")
	}
}

func TestSessionApprovePlan(t *testing.T) {
	p := newPlanner(t, "", false, nil)
	s := newTurnHelperSession("approve", nil)
	s.planner = p
	s.ApprovePlan(true)
	if !p.RequestApproval(context.Background(), nil) {
		t.Fatal("ApprovePlan(true) did not reach the planner")
	}

	// A session without a planner is a no-op.
	plain := newTurnHelperSession("approve-none", nil)
	plain.ApprovePlan(true)
}
