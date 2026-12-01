package approval

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// --- decision registry / PolicySender accessors ---

func TestDecisionRegistryNilReceiver(t *testing.T) {
	var r *decisionRegistry
	r.record("id", Decision{Tool: "t"})
	if _, ok := r.get("id"); ok {
		t.Fatal("nil registry returned a decision")
	}
	if r.pending() != 0 {
		t.Fatal("nil registry reported pending work")
	}
	if r.answer("id", true) {
		t.Fatal("nil registry answered")
	}
	r.clearSession("s") // must not panic
}

func TestPolicySenderNilReceiver(t *testing.T) {
	var s *PolicySender
	if s.Pending() != 0 {
		t.Fatal("nil sender pending")
	}
	s.ClearSession("s") // must not panic
	if s.HasDecision("x") {
		t.Fatal("nil sender has decision")
	}
	if _, ok := s.Decision("x"); ok {
		t.Fatal("nil sender returned a decision")
	}
	if s.Answer("x", true) {
		t.Fatal("nil sender answered")
	}
	s.SendToolApprovalResponse("s", "r", "t", true) // no-op
}

func TestPolicySenderAccessorsAndModeSwitch(t *testing.T) {
	s := NewPolicySender("manual")
	s.SetMode("AUTO")
	s.SetDecider(func(string, string, string) (bool, string) { return true, "auto" })
	s.SetReply(func(string, bool, string) {})
	s.SendToolApprovalRequest("s1", "r-auto", "Read", "{}")

	if !s.HasDecision("r-auto") {
		t.Fatal("auto decision not recorded")
	}
	d, ok := s.Decision("r-auto")
	if !ok || !d.Approved || d.Reason != "auto" || d.Tool != "Read" || d.Arguments != "{}" {
		t.Fatalf("decision = %+v ok=%v", d, ok)
	}

	s.SetMode("bogus") // unknown modes fall back to manual
	s.SendToolApprovalRequest("s1", "r-manual", "Bash", "{}")
	d, ok = s.Decision("r-manual")
	if !ok || !d.Pending || d.Approved || d.SessionID != "s1" {
		t.Fatalf("manual decision = %+v ok=%v", d, ok)
	}
	if s.Pending() != 1 {
		t.Fatalf("pending = %d, want 1", s.Pending())
	}

	s.ClearSession("s1")
	if s.HasDecision("r-manual") || s.Pending() != 0 {
		t.Fatal("ClearSession left decisions behind")
	}
	s.ClearSession("") // empty ids are ignored

	// Answer without a reply callback cannot deliver and does not consume the
	// record.
	bare := NewPolicySender("manual")
	bare.SendToolApprovalRequest("s2", "r2", "Read", "{}")
	if bare.Answer("r2", true) {
		t.Fatal("Answer without SetReply must fail")
	}
	if d, _ := bare.Decision("r2"); !d.Pending {
		t.Fatalf("failed Answer consumed the record: %+v", d)
	}
}

func TestPolicySenderAutoWithoutDeciderIsDenied(t *testing.T) {
	s := NewPolicySender("auto")
	var reason string
	var approved bool
	s.SetReply(func(_ string, ok bool, why string) { approved, reason = ok, why })
	s.SendToolApprovalRequest("s", "r", "Read", "{}")
	if approved {
		t.Fatal("auto mode without a decider must deny")
	}
	if reason != "no approval policy configured" {
		t.Fatalf("reason = %q", reason)
	}
}

// --- session store union methods ---

func TestSessionMemoryStoreUnionOperations(t *testing.T) {
	s := NewSessionMemoryStore()
	for _, sid := range []string{"a", "b"} {
		if err := s.PutSession(sid, PermissionRecord{Tool: "Bash", Pattern: "ls", Scope: ScopeSession, Decision: ActionAllow}); err != nil {
			t.Fatalf("PutSession(%s): %v", sid, err)
		}
	}

	if _, ok := s.Lookup("Bash", "ls"); !ok {
		t.Fatal("union Lookup missed a session record")
	}
	if got := len(s.List()); got != 2 {
		t.Fatalf("union List = %d records, want 2", got)
	}
	if err := s.Remove("Bash", "ls"); err != nil {
		t.Fatalf("union Remove: %v", err)
	}
	if _, ok := s.Lookup("Bash", "ls"); ok {
		t.Fatal("union Remove left a record behind")
	}
	if got := len(s.List()); got != 0 {
		t.Fatalf("List after Remove = %d, want 0", got)
	}
	if _, ok := s.LookupSession("missing", "Bash", "ls"); ok {
		t.Fatal("LookupSession matched a missing session")
	}
}

// --- brokers ---

func TestCallbackBrokerWithoutFn(t *testing.T) {
	_, err := (CallbackBroker{}).Request(context.Background(), ApprovalRequest{})
	if !errors.Is(err, ErrApprovalUnavailable) {
		t.Fatalf("err = %v, want ErrApprovalUnavailable", err)
	}
}

func TestDenyBrokerDefaultReason(t *testing.T) {
	resp, err := (DenyBroker{}).Request(context.Background(), ApprovalRequest{})
	if err != nil || resp.Allowed() || resp.Reason != "approval denied by policy" {
		t.Fatalf("resp = %+v err=%v", resp, err)
	}
}

// --- bridge internals ---

func TestCancelledErrorWithoutCause(t *testing.T) {
	err := cancelledError("id", nil)
	if !errors.Is(err, ErrBridgeCancelled) {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(err.Error(), "id") {
		t.Fatalf("error lost the request id: %v", err)
	}
}

func TestInterruptedResponse(t *testing.T) {
	if resp := interruptedResponse("t", timeoutError("t")); resp.Cancelled {
		t.Fatalf("timeout marked cancelled: %+v", resp)
	}
	if resp := interruptedResponse("c", cancelledError("c", context.Canceled)); !resp.Cancelled {
		t.Fatalf("cancellation not marked: %+v", resp)
	}
}

func TestBridgeCoreCloseIsIdempotent(t *testing.T) {
	c := newBridgeCore()
	c.close()
	c.close()
	select {
	case <-c.done:
	default:
		t.Fatal("close did not signal done")
	}
}

func TestBridgeCoreSendInterruptions(t *testing.T) {
	c := newBridgeCore()
	out := make(chan BridgeRequest) // unbuffered: only ctx/done/timer can win

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := c.send(ctx, out, BridgeRequest{ID: "x"}, time.Time{}); !errors.Is(err, ErrBridgeCancelled) {
		t.Fatalf("cancelled send = %v", err)
	}

	if err := c.send(context.Background(), out, BridgeRequest{ID: "x"}, time.Now().Add(-time.Second)); !errors.Is(err, ErrBridgeTimeout) {
		t.Fatalf("expired deadline = %v", err)
	}

	closed := newBridgeCore()
	closed.close()
	if err := closed.send(context.Background(), make(chan BridgeRequest), BridgeRequest{ID: "x"}, time.Time{}); !errors.Is(err, ErrBridgeClosed) {
		t.Fatalf("closed send = %v", err)
	}
}

func TestBridgeCoreAwaitInterruptions(t *testing.T) {
	// A response that arrived before an already-expired deadline wins.
	ch := make(chan BridgeResponse, 1)
	ch <- BridgeResponse{ID: "id", Approved: true}
	c := newBridgeCore()
	if resp, err := c.await(context.Background(), "id", ch, time.Now().Add(-time.Second)); err != nil || !resp.Approved {
		t.Fatalf("drained response = %+v err=%v", resp, err)
	}

	// Nothing buffered and the deadline already passed: timeout.
	empty := make(chan BridgeResponse, 1)
	if resp, err := c.await(context.Background(), "id", empty, time.Now().Add(-time.Second)); !errors.Is(err, ErrBridgeTimeout) {
		t.Fatalf("expired await = %+v err=%v", resp, err)
	}

	// A closed response channel reports the bridge as closed.
	closed := make(chan BridgeResponse)
	close(closed)
	if _, err := c.await(context.Background(), "id", closed, time.Time{}); !errors.Is(err, ErrBridgeClosed) {
		t.Fatalf("closed channel = %v", err)
	}
}

func TestDrain(t *testing.T) {
	ch := make(chan BridgeResponse, 1)
	ch <- BridgeResponse{ID: "id"}
	if resp, ok := drain(ch); !ok || resp.ID != "id" {
		t.Fatalf("drain = %+v/%v", resp, ok)
	}
	if _, ok := drain(ch); ok {
		t.Fatal("drain returned an empty channel as ready")
	}
}

func TestDeliverAfterClose(t *testing.T) {
	b := NewMemoryBridge()
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	if err := b.Respond(BridgeResponse{ID: "gone"}); !errors.Is(err, ErrBridgeClosed) {
		t.Fatalf("err = %v, want ErrBridgeClosed", err)
	}
}

// --- scope / file store ---

func TestScopeStoreForUnknownScope(t *testing.T) {
	var nilStore *ScopeStore
	if s := nilStore.storeFor(ScopeOnce); s != nil {
		t.Fatal("nil ScopeStore resolved a store")
	}
	s := NewScopeStore(NewMemoryStore(), nil, nil)
	if got := s.storeFor(ApprovalScope("bogus")); got != nil {
		t.Fatalf("unknown scope resolved %v", got)
	}
}

func TestFileStorePathAndCorruptFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "permissions.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}

	s := NewFileStore(path)
	if s.Path() != path {
		t.Fatalf("Path = %q", s.Path())
	}
	if _, ok := s.Lookup("Bash", "ls"); ok {
		t.Fatal("corrupt file produced a record")
	}
	if err := s.Put(PermissionRecord{Tool: "Bash", Pattern: "ls"}); err == nil {
		t.Fatal("Put over a corrupt file must report the parse error")
	}
	if err := s.Remove("Bash", "ls"); err == nil {
		t.Fatal("Remove over a corrupt file must report the parse error")
	}
}

func TestFileStoreSkipsRecordsWithoutTool(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "permissions.json")
	doc := `{"version":1,"records":[{"pattern":"*","decision":"allow"},{"tool":"Bash","decision":"allow"}]}`
	if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	s := NewFileStore(path)
	records := s.List()
	if len(records) != 1 || records[0].Tool != "Bash" || records[0].Pattern != "*" {
		t.Fatalf("records = %+v", records)
	}
}

func TestFileStoreReadErrorAndWriteFailure(t *testing.T) {
	// A directory where a file is expected is a non-ENOENT read error.
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "permissions.json"), 0o750); err != nil {
		t.Fatal(err)
	}
	s := NewFileStore(filepath.Join(dir, "permissions.json"))
	if err := s.Put(PermissionRecord{Tool: "Bash"}); err == nil {
		t.Fatal("Put must surface the read error")
	}

	// The parent path is a regular file, so save-time MkdirAll fails.
	parent := filepath.Join(t.TempDir(), "parent")
	if err := os.WriteFile(parent, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	s = NewFileStore(filepath.Join(parent, "nested", "permissions.json"))
	if err := s.Put(PermissionRecord{Tool: "Bash"}); err == nil {
		t.Fatal("Put must surface the write error")
	}
}
