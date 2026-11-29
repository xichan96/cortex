package dino

import (
	"context"
	"strings"
	"testing"

	"github.com/xichan96/cortex/agent/approval"
	"github.com/xichan96/cortex/agent/pipeline"
)

// reasonSender answers every approval request with a fixed decision + reason.
type reasonSender struct {
	store    *ApprovalStore
	approved bool
	reason   string
}

func (s reasonSender) SendToolApprovalRequest(_, requestID, _, _ string) {
	go s.store.RespondWithReason(requestID, s.approved, s.reason)
}

func (s reasonSender) SendToolApprovalResponse(_, _, _ string, _ bool) {}

func TestApprovalStoreRespondWithReason(t *testing.T) {
	store := NewApprovalStore(0)
	store.SetSender(reasonSender{store: store, approved: false, reason: "命令不在只读白名单；请改用 Read/Write 工具"})

	approved, reason, err := store.RequestApprovalWithReason(context.Background(), "s1", "Bash", `{"command":"rm x"}`)
	if err != nil {
		t.Fatalf("RequestApprovalWithReason: %v", err)
	}
	if approved {
		t.Fatal("approved = true, want denial")
	}
	if !strings.Contains(reason, "只读白名单") {
		t.Fatalf("reason = %q, want host reason", reason)
	}

	// The reason-less API keeps working and still sees the decision.
	store2 := NewApprovalStore(0)
	store2.SetSender(reasonSender{store: store2, approved: false, reason: "ignored"})
	approved, err = store2.RequestApproval(context.Background(), "s1", "Bash", "{}")
	if err != nil || approved {
		t.Fatalf("RequestApproval = %v/%v, want false/nil", approved, err)
	}
}

// TestPipelineDenialReasonReachesModel pins the wire from the approval broker
// to the blocked tool result: hosts can tell the model *why* it was denied.
func TestPipelineDenialReasonReachesModel(t *testing.T) {
	tool := &countingPipeTool{name: "ask_tool"}
	broker := &recordingApprovalBroker{
		decision: approval.ActionDeny,
		reason:   "需要写权限：请改用 Write 工具",
	}
	p := pipeline.New(pipeline.Config{Authorizer: newPermissionAuthorizer(nil, []string{"ask_tool"}, broker)})

	res, err := p.ExecuteOne(context.Background(), &pipeline.Call{ID: "c-reason", Name: tool.name, Tool: tool})
	if err != nil {
		t.Fatalf("ExecuteOne: %v", err)
	}
	if !res.IsError {
		t.Fatalf("denied tool must return an error result, got %q", res.Text())
	}
	if !strings.Contains(res.Text(), "需要写权限") {
		t.Fatalf("result = %q, want host denial reason", res.Text())
	}
	if tool.CallCount() != 0 {
		t.Fatalf("tool calls = %d, want 0", tool.CallCount())
	}
}
