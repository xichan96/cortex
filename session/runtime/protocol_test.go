package sessionruntime

import (
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func TestEventEncodeDecodeRoundTrip(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	payload, err := json.Marshal(ToolExecutionEndPayload{
		ToolCallID: "t1",
		ToolName:   "echo",
		Result:     json.RawMessage(`{"ok":true}`),
	})
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	in := Event{
		Type:      EventToolExecutionEnd,
		SessionID: "s1",
		TurnID:    "turn-1",
		Seq:       7,
		Timestamp: now,
		Payload:   payload,
	}
	raw, err := EncodeEvent(in)
	if err != nil {
		t.Fatalf("EncodeEvent: %v", err)
	}
	out, err := DecodeEvent(raw)
	if err != nil {
		t.Fatalf("DecodeEvent: %v", err)
	}
	if out.Type != in.Type || out.SessionID != in.SessionID || out.TurnID != in.TurnID || out.Seq != in.Seq {
		t.Fatalf("decoded event = %+v", out)
	}
	if !out.Timestamp.Equal(now) {
		t.Fatalf("timestamp = %s, want %s", out.Timestamp, now)
	}

	var decoded ToolExecutionEndPayload
	if err := out.DecodePayload(&decoded); err != nil {
		t.Fatalf("DecodePayload: %v", err)
	}
	if decoded.ToolCallID != "t1" || decoded.ToolName != "echo" {
		t.Fatalf("payload = %+v", decoded)
	}
}

func TestDecodePayloadNilIsNoop(t *testing.T) {
	var dst struct{ Seen bool }
	if err := (Event{Type: EventAgentStart}).DecodePayload(&dst); err != nil {
		t.Fatalf("nil payload: %v", err)
	}
	if dst.Seen {
		t.Fatal("nil payload must not modify the destination")
	}
	if err := (Event{Payload: json.RawMessage(`not-json`)}).DecodePayload(&dst); err == nil {
		t.Fatal("malformed payload must fail")
	}
}

func TestDecodeEventRejectsMalformedJSON(t *testing.T) {
	if _, err := DecodeEvent([]byte("{")); err == nil {
		t.Fatal("malformed JSON must fail")
	}
}

// The wire values are part of the protocol; changing them breaks clients.
func TestProtocolWireValues(t *testing.T) {
	cases := []struct {
		got  string
		want string
	}{
		{string(DispositionStarted), "started"},
		{string(DispositionQueued), "queued"},
		{string(DispositionHandled), "handled"},
		{string(BehaviorSteer), "steer"},
		{string(BehaviorFollowUp), "followUp"},
		{string(EventAgentSettled), "agent_settled"},
		{string(EventTurnStart), "turn_start"},
		{string(EventMessageUpdate), "message_update"},
		{string(EntryMessage), "message"},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("wire value = %q, want %q", c.got, c.want)
		}
	}
}

func TestStateSnapshotJSON(t *testing.T) {
	raw, err := json.Marshal(StateSnapshot{SessionID: "s1", IsStreaming: true, PendingToolCalls: 2})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got["session_id"] != "s1" || got["is_streaming"] != true || got["pending_tool_calls"] != float64(2) {
		t.Fatalf("snapshot json = %v", got)
	}
}

func TestEntryModelJSON(t *testing.T) {
	parent := "e1"
	entry := Entry{
		Type:      EntryMessage,
		ID:        "e2",
		ParentID:  &parent,
		Timestamp: time.Unix(0, 0).UTC(),
		Message:   &Message{Role: "user", Text: "hi"},
	}
	raw, err := json.Marshal(entry)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var got Entry
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Type != EntryMessage || got.ID != "e2" || got.ParentID == nil || *got.ParentID != "e1" {
		t.Fatalf("entry = %+v", got)
	}
	if got.Message == nil || got.Message.Role != "user" || got.Message.Text != "hi" {
		t.Fatalf("entry message = %+v", got.Message)
	}
}

// The runtime contract must stay implementable without the deleted
// agent/runtime package.
func TestRuntimeErrorsAreDistinct(t *testing.T) {
	errs := []error{ErrBusy, ErrNotStreaming, ErrClosed, ErrEntryNotFound}
	for i := range errs {
		for j := range errs {
			if i != j && errors.Is(errs[i], errs[j]) {
				t.Errorf("errors %d and %d are not distinct", i, j)
			}
		}
	}
}
