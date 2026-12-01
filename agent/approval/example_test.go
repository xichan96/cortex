package approval_test

import (
	"context"
	"fmt"

	"github.com/xichan96/cortex/agent/approval"
)

// ExampleFuncBroker_Request adapts a plain function into a Broker and asks it
// for two decisions.
func ExampleFuncBroker_Request() {
	broker := approval.FuncBroker(func(_ context.Context, req approval.ApprovalRequest) (approval.ApprovalResponse, error) {
		if req.ToolName == "bash" {
			return approval.ApprovalResponse{Decision: approval.ActionAllow, Scope: approval.ScopeOnce}, nil
		}
		return approval.ApprovalResponse{Decision: approval.ActionDeny, Reason: "read-only policy"}, nil
	})

	allowed, err := broker.Request(context.Background(), approval.ApprovalRequest{ToolName: "bash"})
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	denied, err := broker.Request(context.Background(), approval.ApprovalRequest{ToolName: "write"})
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	fmt.Println(allowed.Allowed(), denied.Allowed(), denied.Decision)
	// Output: true false deny
}
