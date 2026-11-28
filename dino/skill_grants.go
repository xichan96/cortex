package dino

import "sync"

// skillGrantStore holds the tools a skill declared in allowed-tools, keyed by
// session. The approval authorizer consults it to skip the "ask" step for
// tools the currently loaded skill already declared.
//
// Grants are session-scoped: loading a skill once pre-approves its declared
// tools for the rest of that session. Only tools that would otherwise be
// "ask" are affected; deny rules still win in permissionAuthorizer.
//
// The store is only created when Skills.PreApproveAllowedTools is enabled.
type skillGrantStore struct {
	mu        sync.RWMutex
	bySession map[string]map[string]struct{}
}

func newSkillGrantStore() *skillGrantStore {
	return &skillGrantStore{bySession: make(map[string]map[string]struct{})}
}

// Grant records tools for a session. Empty session or tools are ignored.
func (s *skillGrantStore) Grant(sessionID string, tools []string) {
	if s == nil || sessionID == "" || len(tools) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	set := s.bySession[sessionID]
	if set == nil {
		set = make(map[string]struct{}, len(tools))
		s.bySession[sessionID] = set
	}
	for _, tool := range tools {
		if tool != "" {
			set[tool] = struct{}{}
		}
	}
}

// Allowed reports whether the tool was granted for the session.
func (s *skillGrantStore) Allowed(sessionID, tool string) bool {
	if s == nil || sessionID == "" || tool == "" {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, ok := s.bySession[sessionID][tool]
	return ok
}

// Reset drops all grants for one session (used when the session closes or the
// host wants to revoke skill-derived approvals).
func (s *skillGrantStore) Reset(sessionID string) {
	if s == nil || sessionID == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.bySession, sessionID)
}
