package dino

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/approval"
	"github.com/xichan96/cortex/agent/pipeline"
	"github.com/xichan96/cortex/dino/permission"
)

func TestSkillGrantStore(t *testing.T) {
	s := newSkillGrantStore()
	s.Grant("a", []string{"Bash", "Read"})
	s.Grant("", []string{"Write"})
	if !s.Allowed("a", "Bash") || !s.Allowed("a", "Read") {
		t.Fatal("granted tools missing")
	}
	if s.Allowed("a", "Write") || s.Allowed("b", "Bash") || s.Allowed("", "Write") {
		t.Fatal("unexpected grant match")
	}
	s.Reset("a")
	if s.Allowed("a", "Bash") {
		t.Fatal("reset did not drop grants")
	}
}

// TestPermissionAuthorizerPreApprovesGrantedAskTool pins the semantics:
// allowed-tools skips the approval ask, but only for the "ask" bucket. An
// explicit deny still blocks.
func TestPermissionAuthorizerPreApprovesGrantedAskTool(t *testing.T) {
	var asks atomic.Int32
	broker := approval.FuncBroker(func(context.Context, approval.ApprovalRequest) (approval.ApprovalResponse, error) {
		asks.Add(1)
		return approval.ApprovalResponse{Decision: approval.ActionAllow}, nil
	})
	grants := newSkillGrantStore()
	auth := &permissionAuthorizer{
		evaluator: permission.NewEvaluator(permission.Ruleset{
			{Permission: "Bash", Action: permission.ActionAsk},
		}),
		broker:  broker,
		timeout: time.Second,
		grants:  grants,
	}
	call := &pipeline.Call{Name: "Bash", SessionID: "s1"}

	if d, err := auth.Authorize(context.Background(), call); err != nil || d.Action != pipeline.ActionContinue {
		t.Fatalf("initial authorize = %+v, %v", d, err)
	}
	if asks.Load() != 1 {
		t.Fatalf("broker asks = %d, want 1", asks.Load())
	}

	grants.Grant("s1", []string{"Bash"})
	if d, err := auth.Authorize(context.Background(), call); err != nil || d.Action != pipeline.ActionContinue {
		t.Fatalf("granted authorize = %+v, %v", d, err)
	}
	if asks.Load() != 1 {
		t.Fatalf("granted tool asked again: asks = %d", asks.Load())
	}

	// Deny is evaluated before the grant check (action != Ask), so it blocks.
	denyAuth := &permissionAuthorizer{
		evaluator: permission.NewEvaluator(permission.Ruleset{
			{Permission: "Bash", Action: permission.ActionDeny},
		}),
		grants: grants,
	}
	if d, err := denyAuth.Authorize(context.Background(), call); err != nil || d.Action != pipeline.ActionBlock {
		t.Fatalf("deny authorize = %+v, %v", d, err)
	}
}
