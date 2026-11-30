package main

import (
	"log"

	"github.com/xichan96/cortex/agent/policy"
	"github.com/xichan96/cortex/dino"
)

// localApprover resolves tool approvals for the standalone server. The default
// auto mode keeps the server usable without a UI while preserving the Dojo
// policy: read-only Bash and workspace writes are approved, everything else is
// denied. allow/deny are explicit escape hatches for local experiments.
type localApprover struct {
	factory   dino.DinoFactory
	mode      policy.Mode
	workspace string
}

var _ dino.ApprovalSender = (*localApprover)(nil)

func (a *localApprover) SendToolApprovalRequest(sessionID, requestID, toolName, arguments string) {
	approved, reason := policy.Decide(a.mode, toolName, arguments, a.workspace)
	if approved {
		log.Printf("cortex serve: approved tool=%s reason=%s", toolName, reason)
	} else {
		log.Printf("cortex serve: denied tool=%s reason=%s", toolName, reason)
	}
	if a.factory != nil {
		a.factory.RespondToolApprovalWithReason(requestID, approved, reason)
	}
}

func (a *localApprover) SendToolApprovalResponse(_, _, _ string, _ bool) {}
