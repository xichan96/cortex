package sessionproto

import "testing"

func TestApprovalRegistryPendingAndAnswer(t *testing.T) {
	r := NewApprovalRegistry()
	r.Record("a", ApprovalDecision{Tool: "Bash", Pending: true, SessionID: "s1"})
	r.Record("b", ApprovalDecision{Tool: "Write", Pending: true, SessionID: "s1"})
	if r.Pending() != 2 {
		t.Fatalf("pending = %d, want 2", r.Pending())
	}

	if !r.Answer("a", true) {
		t.Fatal("answer should find the request")
	}
	if r.Pending() != 1 {
		t.Fatalf("pending after answer = %d, want 1", r.Pending())
	}
	d, ok := r.Get("a")
	if !ok || d.Pending || !d.Approved {
		t.Fatalf("decision = %+v ok=%v", d, ok)
	}
	if r.Answer("missing", false) {
		t.Fatal("unknown request must not be answered")
	}
}

func TestApprovalRegistryClearSession(t *testing.T) {
	r := NewApprovalRegistry()
	r.Record("a", ApprovalDecision{SessionID: "s1", Pending: true})
	r.Record("b", ApprovalDecision{SessionID: "s1", Approved: true})
	r.Record("c", ApprovalDecision{SessionID: "s2", Pending: true})

	r.ClearSession("s1")
	if r.Pending() != 1 {
		t.Fatalf("pending = %d, want 1", r.Pending())
	}
	if _, ok := r.Get("a"); ok {
		t.Fatal("s1 record must be cleared")
	}
	if _, ok := r.Get("c"); !ok {
		t.Fatal("s2 record must survive")
	}
	r.ClearSession("")
	if _, ok := r.Get("c"); !ok {
		t.Fatal("empty session id must be ignored")
	}
}
