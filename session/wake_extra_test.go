package session

import (
	"context"
	"testing"
)

// TestOnSubagentCompletionWithoutWake covers the nil-wake early return.
func TestOnSubagentCompletionWithoutWake(t *testing.T) {
	s := &Session{running: true}
	s.onSubagentCompletion() // must not panic
}

// TestOnSubagentCompletionStoppedSession verifies a stopped session ignores
// wake signals and leaves the mailbox payload untouched (it is only consumed
// by Collect when a turn can actually run).
func TestOnSubagentCompletionStoppedSession(t *testing.T) {
	prov := &streamProvider{}
	src := newFakeWakeSource()
	s := NewSession(SessionOptions{
		ID:     "wake-stopped",
		Agent:  newTestEngine(t, prov),
		Ctx:    context.Background(),
		Config: DefaultConfig(),
		Wake:   src,
	})
	t.Cleanup(s.Close)

	s.Stop()

	src.fire(WakePayload{TaskID: "t1", Text: "done"})
	s.onSubagentCompletion()

	if got := prov.streamCount(); got != 0 {
		t.Fatalf("provider ran %d turns, want 0 on a stopped session", got)
	}
	// The payload is left in the mailbox because Collect was never called.
	if got := src.Collect(); len(got) != 1 {
		t.Fatalf("payloads = %+v, want the unread one", got)
	}
}

// TestOnSubagentCompletionBudgetExhausted pins the budget guard: payloads are
// collected (consumed) but no turn is run, so the parent cannot be flooded
// once its budget is used up.
func TestOnSubagentCompletionBudgetExhausted(t *testing.T) {
	prov := &streamProvider{}
	src := newFakeWakeSource()
	s := NewSession(SessionOptions{
		ID:     "wake-budget",
		Agent:  newTestEngine(t, prov),
		Ctx:    context.Background(),
		Config: DefaultConfig(),
		Budget: &turnBudgetFake{can: false},
		Wake:   src,
	})
	t.Cleanup(s.Close)

	src.fire(WakePayload{TaskID: "t1", Text: "done"})
	s.onSubagentCompletion()

	if got := prov.streamCount(); got != 0 {
		t.Fatalf("provider ran %d turns, want 0 when budget is exhausted", got)
	}
	if got := src.Collect(); len(got) != 0 {
		t.Fatalf("payloads not consumed: %+v", got)
	}
}
