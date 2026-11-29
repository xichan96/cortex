package approval

import "testing"

func TestSessionMemoryStoreIsolatesSessions(t *testing.T) {
	s := NewSessionMemoryStore()
	rec := PermissionRecord{Tool: "Bash", Pattern: "git push", Scope: ScopeSession, Decision: ActionAllow}
	if err := s.PutSession("a", rec); err != nil {
		t.Fatalf("PutSession(a): %v", err)
	}
	if _, ok := s.LookupSession("a", "Bash", "git push"); !ok {
		t.Fatal("decision missing for the granting session")
	}
	for _, sid := range []string{"b", ""} {
		if _, ok := s.LookupSession(sid, "Bash", "git push"); ok {
			t.Fatalf("decision leaked to session %q", sid)
		}
	}
	if err := s.PutSession("", rec); err == nil {
		t.Fatal("PutSession must reject an empty session")
	}
	if err := s.Put(rec); err != ErrStoreUnavailable {
		t.Fatalf("unscoped Put = %v, want ErrStoreUnavailable", err)
	}
	s.ForgetSession("a")
	if _, ok := s.LookupSession("a", "Bash", "git push"); ok {
		t.Fatal("ForgetSession left the decision behind")
	}
}

func TestScopeStoreSessionScopeIsPerSession(t *testing.T) {
	ss := NewScopeStore(NewSessionMemoryStore(), nil, nil)
	req := ApprovalRequest{SessionID: "a", ToolName: "Bash", Rule: "git push"}
	if err := ss.Remember(req, ApprovalResponse{Decision: ActionAllow, Scope: ScopeSession, Remember: true}); err != nil {
		t.Fatalf("Remember: %v", err)
	}
	if _, ok := ss.LookupRequest(req); !ok {
		t.Fatal("session decision not found for the granting session")
	}
	if _, ok := ss.LookupRequest(ApprovalRequest{SessionID: "b", ToolName: "Bash", Rule: "git push"}); ok {
		t.Fatal("session decision leaked to another session")
	}
	if _, ok := ss.Lookup("Bash", "git push"); ok {
		t.Fatal("session-agnostic Lookup must not mix sessions")
	}

	// A decision without a session cannot be session-scoped.
	err := ss.Remember(
		ApprovalRequest{ToolName: "Bash", Rule: "*"},
		ApprovalResponse{Decision: ActionAllow, Scope: ScopeSession, Remember: true},
	)
	if err != ErrStoreUnavailable {
		t.Fatalf("Remember without session = %v, want ErrStoreUnavailable", err)
	}

	// Workspace scope stays session-independent.
	ws := NewScopeStore(NewSessionMemoryStore(), NewMemoryStore(), nil)
	wsReq := ApprovalRequest{ToolName: "Write", Rule: "/tmp/a.txt"}
	if err := ws.Remember(wsReq, ApprovalResponse{Decision: ActionAllow, Scope: ScopeWorkspace, Remember: true}); err != nil {
		t.Fatalf("Remember workspace: %v", err)
	}
	if _, ok := ws.LookupRequest(ApprovalRequest{SessionID: "any", ToolName: "Write", Rule: "/tmp/a.txt"}); !ok {
		t.Fatal("workspace decision must not depend on the session")
	}
	if _, ok := ws.Lookup("Write", "/tmp/a.txt"); !ok {
		t.Fatal("workspace decision must be visible to session-agnostic Lookup")
	}
}
