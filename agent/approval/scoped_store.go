package approval

import "time"

// ScopeStore routes remembered decisions to the store that owns each scope:
// session decisions stay in memory, workspace decisions go to the project's
// permissions.json, and always decisions go to the user's permissions.json.
//
// It is a convenience for hosts; the pipeline only depends on Store/Broker.
type ScopeStore struct {
	Session   Store
	Workspace Store
	Always    Store
	Now       func() time.Time
}

// NewScopeStore builds a ScopeStore from optional stores. Any nil store means
// that scope cannot be remembered (Remember returns ErrStoreUnavailable).
func NewScopeStore(session, workspace, always Store) *ScopeStore {
	return &ScopeStore{Session: session, Workspace: workspace, Always: always}
}

func (s *ScopeStore) storeFor(scope ApprovalScope) Store {
	if s == nil {
		return nil
	}
	switch scope {
	case ScopeSession:
		return s.Session
	case ScopeWorkspace:
		return s.Workspace
	case ScopeAlways:
		return s.Always
	default:
		return nil
	}
}

// Remember persists an approved response according to its scope. It is a no-op
// when the response was not marked Remember or uses ScopeOnce.
func (s *ScopeStore) Remember(req ApprovalRequest, resp ApprovalResponse) error {
	if !resp.Remember || !resp.Scope.Rememberable() {
		return nil
	}
	store := s.storeFor(resp.Scope)
	if store == nil {
		return ErrStoreUnavailable
	}
	pattern := req.Rule
	if pattern == "" {
		pattern = "*"
	}
	rec := PermissionRecord{
		Tool:     req.ToolName,
		Pattern:  pattern,
		Scope:    resp.Scope,
		Decision: resp.Decision,
		Source:   "user",
	}
	if s.Now != nil {
		rec.CreatedAt = s.Now().UTC()
	} else {
		rec.CreatedAt = time.Now().UTC()
	}
	if scoped, ok := store.(SessionScopedStore); ok {
		if req.SessionID == "" {
			return ErrStoreUnavailable
		}
		return scoped.PutSession(req.SessionID, rec)
	}
	return store.Put(rec)
}

// Lookup checks session, then workspace, then always, returning the first
// remembered record. The pattern falls back to "*" when empty. A
// SessionScopedStore session store holds decisions per session, so this
// session-agnostic view skips it; use LookupRequest when the session is known.
func (s *ScopeStore) Lookup(tool, pattern string) (PermissionRecord, bool) {
	return s.lookUp("", tool, pattern)
}

// LookupRequest is Lookup using the request's tool, rule and session as the
// key. A session-scoped store only matches records remembered by the same
// session.
func (s *ScopeStore) LookupRequest(req ApprovalRequest) (PermissionRecord, bool) {
	return s.lookUp(req.SessionID, req.ToolName, req.Rule)
}

func (s *ScopeStore) lookUp(sessionID, tool, pattern string) (PermissionRecord, bool) {
	if s == nil {
		return PermissionRecord{}, false
	}
	for _, store := range []Store{s.Session, s.Workspace, s.Always} {
		if store == nil {
			continue
		}
		if scoped, ok := store.(SessionScopedStore); ok {
			// A session-scoped store is only meaningful with a session ID.
			// Falling back to its unscoped Lookup would mix sessions.
			if sessionID == "" {
				continue
			}
			if rec, ok := scoped.LookupSession(sessionID, tool, pattern); ok {
				return rec, true
			}
			continue
		}
		if rec, ok := store.Lookup(tool, pattern); ok {
			return rec, true
		}
	}
	return PermissionRecord{}, false
}
