package approval

import (
	"log/slog"
	"strings"
	"sync"
)

// PolicyMode is how PolicySender resolves approval requests.
type PolicyMode string

const (
	// ModeManual records the request and waits for an out-of-band answer.
	ModeManual PolicyMode = "manual"
	// ModeAuto decides immediately using the host's policy function.
	ModeAuto PolicyMode = "auto"
)

// NormalizePolicyMode maps arbitrary input to a known mode; unknown values are
// manual (the safe default: never silently allow).
func NormalizePolicyMode(raw string) PolicyMode {
	if strings.EqualFold(strings.TrimSpace(raw), string(ModeAuto)) {
		return ModeAuto
	}
	return ModeManual
}

// PolicyDecision is a host-provided decision for one tool call. workspace is the
// sender's configured write boundary.
type PolicyDecision func(tool, arguments, workspace string) (approved bool, reason string)

// Decision is the bookkeeping record for one approval request.
type Decision struct {
	Tool      string
	Approved  bool
	Pending   bool
	Reason    string
	Arguments string
	SessionID string
}

type decisionRegistry struct {
	mu    sync.Mutex
	items map[string]Decision
}

func newDecisionRegistry() *decisionRegistry {
	return &decisionRegistry{items: make(map[string]Decision)}
}

func (r *decisionRegistry) record(id string, d Decision) {
	if r == nil || id == "" {
		return
	}
	r.mu.Lock()
	r.items[id] = d
	r.mu.Unlock()
}

func (r *decisionRegistry) answer(id string, approved bool) bool {
	if r == nil || id == "" {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	d, ok := r.items[id]
	if !ok {
		return false
	}
	d.Pending = false
	d.Approved = approved
	r.items[id] = d
	return true
}

func (r *decisionRegistry) get(id string) (Decision, bool) {
	if r == nil {
		return Decision{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	d, ok := r.items[id]
	return d, ok
}

func (r *decisionRegistry) pending() int {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, d := range r.items {
		if d.Pending {
			n++
		}
	}
	return n
}

func (r *decisionRegistry) clearSession(sessionID string) {
	if r == nil || sessionID == "" {
		return
	}
	r.mu.Lock()
	for id, d := range r.items {
		if d.SessionID == sessionID {
			delete(r.items, id)
		}
	}
	r.mu.Unlock()
}

// PolicySender implements session's ApprovalSender contract with the two modes
// hosts usually need:
//
//   - manual: record the request and wait for Answer (a human decision);
//   - auto: ask the host's PolicyDecision immediately and reply.
//
// It is transport-neutral: the host supplies the decision function and the
// callback that delivers the reply to the agent runtime.
type PolicySender struct {
	mu            sync.Mutex
	mode          PolicyMode
	workspaceRoot string
	decisions     *decisionRegistry
	decide        PolicyDecision
	respond       func(requestID string, approved bool, reason string)
	remoteWrite   func(sessionID string) bool
	autoSession   func(sessionID string) bool
}

// NewPolicySender returns a sender in manual mode until SetMode is called.
func NewPolicySender(mode string) *PolicySender {
	return &PolicySender{
		mode:      NormalizePolicyMode(mode),
		decisions: newDecisionRegistry(),
	}
}

// SetDecider installs the host policy function used in auto mode.
func (p *PolicySender) SetDecider(fn PolicyDecision) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.decide = fn
}

// SetReply binds the function that delivers decisions to the agent runtime.
func (p *PolicySender) SetReply(fn func(requestID string, approved bool, reason string)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.respond = fn
}

// SetMode updates the approval mode; new requests use it immediately.
func (p *PolicySender) SetMode(mode string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.mode = NormalizePolicyMode(mode)
}

// SetWorkspaceRoot sets the write boundary passed to the decision function.
func (p *PolicySender) SetWorkspaceRoot(root string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.workspaceRoot = root
}

// SetRemoteWrite installs the session→remote-write predicate. Auto mode never
// silently allows remote Write/Edit.
func (p *PolicySender) SetRemoteWrite(fn func(sessionID string) bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.remoteWrite = fn
}

// SetAutoSession installs the session→unattended predicate. Matching sessions
// are auto-decided even when the global mode is manual.
func (p *PolicySender) SetAutoSession(fn func(sessionID string) bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.autoSession = fn
}

// Pending is the number of requests waiting for an answer.
func (p *PolicySender) Pending() int {
	if p == nil {
		return 0
	}
	return p.decisions.pending()
}

// ClearSession drops all records for a session, including pending requests.
func (p *PolicySender) ClearSession(sessionID string) {
	if p == nil || sessionID == "" {
		return
	}
	p.decisions.clearSession(sessionID)
}

// HasDecision reports whether the request is known.
func (p *PolicySender) HasDecision(requestID string) bool {
	if p == nil {
		return false
	}
	_, ok := p.decisions.get(requestID)
	return ok
}

// Decision returns a recorded decision (diagnostics/tests).
func (p *PolicySender) Decision(requestID string) (Decision, bool) {
	if p == nil {
		return Decision{}, false
	}
	return p.decisions.get(requestID)
}

// Answer applies a manual decision and forwards it to the runtime.
func (p *PolicySender) Answer(requestID string, approved bool) bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	respond := p.respond
	p.mu.Unlock()
	if respond == nil {
		return false
	}
	if !p.decisions.answer(requestID, approved) {
		return false
	}
	slog.Info("approval: manual decision", slog.String("request_id", requestID), slog.Bool("approved", approved))
	// A manual decision has no structured reason; keep the generic denial text.
	respond(requestID, approved, "")
	return true
}

// SendToolApprovalRequest implements session.ApprovalSender.
//
// Manual mode only records the request; auto mode decides immediately. An
// unattended session is auto-decided even under a global manual mode so it
// cannot hang until the turn timeout.
func (p *PolicySender) SendToolApprovalRequest(sessionID, requestID, toolName, arguments string) {
	p.mu.Lock()
	mode := p.mode
	autoSession := p.autoSession
	decide := p.decide
	workspace := p.workspaceRoot
	remoteWrite := p.remoteWrite
	respond := p.respond
	p.mu.Unlock()

	if mode != ModeAuto && autoSession != nil && autoSession(sessionID) {
		mode = ModeAuto
	}
	if mode != ModeAuto {
		p.decisions.record(requestID, Decision{
			Tool: toolName, Pending: true, Arguments: arguments, SessionID: sessionID,
		})
		slog.Info("approval: awaiting manual decision", slog.String("tool", toolName), slog.String("request_id", requestID))
		return
	}

	approved, reason := false, "no approval policy configured"
	if decide != nil {
		approved, reason = decide(toolName, arguments, workspace)
	}
	// Remote writes cannot be checked against the local workspace rules; auto
	// mode fails closed and asks the user instead.
	if approved && (toolName == "Write" || toolName == "Edit") && remoteWrite != nil && remoteWrite(sessionID) {
		approved = false
		reason = "写操作落在边缘设备上，auto 模式不自动放行，需要人工审批；请先读取目标路径确认位置，再请用户批准。"
	}

	p.decisions.record(requestID, Decision{
		Tool: toolName, Approved: approved, Reason: reason, Arguments: arguments,
	})
	if approved {
		slog.Info("approval: auto-approved", slog.String("tool", toolName), slog.String("reason", reason))
	} else {
		slog.Warn("approval: auto-denied", slog.String("tool", toolName), slog.String("reason", reason))
	}
	if respond != nil {
		respond(requestID, approved, reason)
	}
}

// SendToolApprovalResponse implements session.ApprovalSender.
func (p *PolicySender) SendToolApprovalResponse(string, string, string, bool) {}
