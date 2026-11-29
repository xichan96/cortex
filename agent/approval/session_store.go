package approval

import "sync"

// SessionScopedStore is a Store whose entries are namespaced by session.
// ScopeStore uses the session-aware methods when the session store implements
// this interface, so one factory serving many sessions does not let a
// session-scoped approval leak into another session.
type SessionScopedStore interface {
	Store
	LookupSession(sessionID, tool, pattern string) (PermissionRecord, bool)
	PutSession(sessionID string, rec PermissionRecord) error
	ForgetSession(sessionID string)
}

// SessionMemoryStore keeps remembered decisions per session in memory. The
// plain Store methods operate on all sessions (union List, Remove everywhere);
// session-aware callers should use LookupSession/PutSession.
type SessionMemoryStore struct {
	mu        sync.RWMutex
	bySession map[string]*MemoryStore
}

// NewSessionMemoryStore returns an empty SessionMemoryStore.
func NewSessionMemoryStore() *SessionMemoryStore {
	return &SessionMemoryStore{bySession: make(map[string]*MemoryStore)}
}

// storeFor returns (creating if needed) the MemoryStore for one session.
// Callers must not hold mu.
func (s *SessionMemoryStore) storeFor(sessionID string) *MemoryStore {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.bySession == nil {
		s.bySession = make(map[string]*MemoryStore)
	}
	m := s.bySession[sessionID]
	if m == nil {
		m = NewMemoryStore()
		s.bySession[sessionID] = m
	}
	return m
}

// LookupSession implements SessionScopedStore. An empty session ID never
// matches: a decision without a session dimension is not session-scoped.
func (s *SessionMemoryStore) LookupSession(sessionID, tool, pattern string) (PermissionRecord, bool) {
	if sessionID == "" {
		return PermissionRecord{}, false
	}
	s.mu.RLock()
	m := s.bySession[sessionID]
	s.mu.RUnlock()
	if m == nil {
		return PermissionRecord{}, false
	}
	return m.Lookup(tool, pattern)
}

// PutSession implements SessionScopedStore.
func (s *SessionMemoryStore) PutSession(sessionID string, rec PermissionRecord) error {
	if sessionID == "" {
		return ErrStoreUnavailable
	}
	return s.storeFor(sessionID).Put(rec)
}

// ForgetSession drops every remembered decision for one session. Hosts call it
// when a session ends so a long-lived factory does not accumulate memory.
func (s *SessionMemoryStore) ForgetSession(sessionID string) {
	s.mu.Lock()
	delete(s.bySession, sessionID)
	s.mu.Unlock()
}

// Lookup implements Store across all sessions. It returns the first match in
// unspecified order; session-aware callers should use LookupSession.
func (s *SessionMemoryStore) Lookup(tool, pattern string) (PermissionRecord, bool) {
	s.mu.RLock()
	stores := make([]*MemoryStore, 0, len(s.bySession))
	for _, m := range s.bySession {
		stores = append(stores, m)
	}
	s.mu.RUnlock()
	for _, m := range stores {
		if rec, ok := m.Lookup(tool, pattern); ok {
			return rec, true
		}
	}
	return PermissionRecord{}, false
}

// Put implements Store. PermissionRecord carries no session dimension, so an
// unscoped Put cannot be honored: writing it to a shared bucket would leak the
// decision into every session. Session-aware callers use PutSession.
func (s *SessionMemoryStore) Put(PermissionRecord) error {
	return ErrStoreUnavailable
}

// Remove implements Store across all sessions.
func (s *SessionMemoryStore) Remove(tool, pattern string) error {
	s.mu.RLock()
	stores := make([]*MemoryStore, 0, len(s.bySession))
	for _, m := range s.bySession {
		stores = append(stores, m)
	}
	s.mu.RUnlock()
	for _, m := range stores {
		_ = m.Remove(tool, pattern)
	}
	return nil
}

// List implements Store across all sessions.
func (s *SessionMemoryStore) List() []PermissionRecord {
	s.mu.RLock()
	stores := make([]*MemoryStore, 0, len(s.bySession))
	for _, m := range s.bySession {
		stores = append(stores, m)
	}
	s.mu.RUnlock()
	out := make([]PermissionRecord, 0)
	for _, m := range stores {
		out = append(out, m.List()...)
	}
	return out
}
