package session

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/xichan96/cortex/agent/engine"
)

func TestEventPredicates(t *testing.T) {
	tests := []struct {
		name    string
		event   *Event
		is      func(*Event) bool
		wantYes bool
	}{
		{"message", &Event{Type: EventTypeMessage}, (*Event).IsMessage, true},
		{"thinking", &Event{Type: EventTypeThinking}, (*Event).IsThinking, true},
		{"tool_call", &Event{Type: EventTypeToolCall}, (*Event).IsToolCall, true},
		{"tool_result", &Event{Type: EventTypeToolResult}, (*Event).IsToolResult, true},
		{"error", &Event{Type: EventTypeError}, (*Event).IsError, true},
		{"done", &Event{Type: EventTypeDone}, (*Event).IsDone, true},
		{"approval", &Event{Type: EventTypeApproval}, (*Event).IsApproval, true},
		{"approved", &Event{Type: EventTypeApproved}, (*Event).IsApproval, true},
		{"token_usage", &Event{Type: EventTypeTokenUsage}, (*Event).IsTokenUsage, true},
		{"plan", &Event{Type: EventTypePlan}, (*Event).IsPlan, true},
		{"mismatch", &Event{Type: EventTypeDone}, (*Event).IsMessage, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.is(tt.event); got != tt.wantYes {
				t.Fatalf("predicate = %v, want %v", got, tt.wantYes)
			}
		})
	}
}

func TestEventString(t *testing.T) {
	ev := &Event{Type: EventTypeMessage, Content: "hello", SessionID: "s1"}
	got := ev.String()
	if !strings.Contains(got, `"type":"message"`) || !strings.Contains(got, `"content":"hello"`) {
		t.Fatalf("String() = %q", got)
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(got), &decoded); err != nil {
		t.Fatalf("String() is not valid JSON: %v", err)
	}

	var nilEvent *Event
	if s := nilEvent.String(); s != "" {
		t.Fatalf("nil event String() = %q", s)
	}
}

func TestSessionEmitHelpers(t *testing.T) {
	s := newTurnHelperSession("emit", nil)

	s.EmitApprovalRequest("req-1", "bash", `{"cmd":"ls"}`)
	s.NotifyCompaction("threshold", engine.CompactResult{Compacted: 3, Kept: 2, SummaryLen: 9, UsedLLM: true})
	s.emitPlan(&Plan{Goal: "g", Steps: []PlanStep{{Index: 0, Tool: "bash", Input: map[string]any{"cmd": "ls"}}}})

	evs := drainEvents(s)
	if len(evs) != 4 {
		t.Fatalf("events = %+v", evs)
	}
	if evs[0].Type != EventTypeApproval || !evs[0].ApprovalPending ||
		evs[0].RequestID != "req-1" || evs[0].ToolName != "bash" || evs[0].Content != `{"cmd":"ls"}` {
		t.Errorf("approval event = %+v", evs[0])
	}
	if evs[1].Type != EventTypeCompaction || evs[1].Compaction == nil ||
		evs[1].Compaction.Reason != "threshold" || evs[1].Compaction.Compacted != 3 ||
		evs[1].Compaction.Kept != 2 || evs[1].Compaction.SummaryLen != 9 || !evs[1].Compaction.UsedLLM {
		t.Errorf("compaction event = %+v", evs[1])
	}
	if evs[2].Type != EventTypePlan || evs[2].Plan == nil || evs[2].Plan.Goal != "g" {
		t.Errorf("plan event = %+v", evs[2])
	}
	if evs[3].Type != EventTypePlanStep || !strings.Contains(evs[3].Content, "bash") {
		t.Errorf("plan step event = %+v", evs[3])
	}
	for i, ev := range evs {
		if ev.SessionID != "emit" || ev.Timestamp.IsZero() {
			t.Errorf("event %d missing session/timestamp: %+v", i, ev)
		}
	}
}

// TestNotifyCompactionNilSession pins the nil guard (exercised by factory code
// that captures the session before Start).
func TestNotifyCompactionNilSession(t *testing.T) {
	var s *Session
	s.NotifyCompaction("threshold", engine.CompactResult{})
}

func TestObserverLifecycle(t *testing.T) {
	s := newTurnHelperSession("obs", nil)
	var seen int
	id := s.Subscribe(ObserverFunc(func(ev *Event) {
		if ev != nil {
			seen++
		}
	}))
	s.emit(&Event{Type: EventTypeMessage, Content: "one"})
	if seen != 1 {
		t.Fatalf("observer saw %d events, want 1", seen)
	}
	s.Unsubscribe(id)
	s.emit(&Event{Type: EventTypeMessage, Content: "two"})
	if seen != 1 {
		t.Fatalf("unsubscribed observer still saw events: %d", seen)
	}
	drainEvents(s)
}

func TestDeltaString(t *testing.T) {
	if got := deltaString("par"); got != "par" {
		t.Errorf("string delta = %q", got)
	}
	if got := deltaString(42); got != "" {
		t.Errorf("non-string delta = %q", got)
	}
}
