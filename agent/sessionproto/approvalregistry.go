package sessionproto

import "sync"

// ApprovalDecision is the bookkeeping record for one tool approval request.
type ApprovalDecision struct {
	Tool      string
	Approved  bool
	Pending   bool
	Reason    string
	Arguments string
	SessionID string
}

// ApprovalRegistry tracks approval requests that are waiting for, or have
// already received, a decision. It is intentionally content-light: reasons and
// arguments are for diagnostics, not protocol frames.
type ApprovalRegistry struct {
	mu    sync.Mutex
	items map[string]ApprovalDecision
}

// NewApprovalRegistry returns an empty in-process registry.
func NewApprovalRegistry() *ApprovalRegistry {
	return &ApprovalRegistry{items: make(map[string]ApprovalDecision)}
}

// Record stores or replaces a decision.
func (r *ApprovalRegistry) Record(requestID string, d ApprovalDecision) {
	if r == nil || requestID == "" {
		return
	}
	r.mu.Lock()
	r.items[requestID] = d
	r.mu.Unlock()
}

// Answer marks a pending request as decided and reports whether it existed.
func (r *ApprovalRegistry) Answer(requestID string, approved bool) bool {
	if r == nil || requestID == "" {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	d, ok := r.items[requestID]
	if !ok {
		return false
	}
	d.Pending = false
	d.Approved = approved
	r.items[requestID] = d
	return true
}

// Get returns a decision without changing it.
func (r *ApprovalRegistry) Get(requestID string) (ApprovalDecision, bool) {
	if r == nil {
		return ApprovalDecision{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	d, ok := r.items[requestID]
	return d, ok
}

// Pending is the number of requests still waiting for a decision.
func (r *ApprovalRegistry) Pending() int {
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

// ClearSession drops every record belonging to a session, including pending
// requests that will never be answered after the session closes.
func (r *ApprovalRegistry) ClearSession(sessionID string) {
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
