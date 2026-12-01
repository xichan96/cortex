package stream

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/types"
)

// recordingToolCallback records the calls forwarded by Callback.
type recordingToolCallback struct {
	mu    sync.Mutex
	Calls []string
}

func (c *recordingToolCallback) record(s string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.Calls = append(c.Calls, s)
}

func (c *recordingToolCallback) OnToolCall(name, id string, _ map[string]interface{}) {
	c.record("OnToolCall:" + name)
}
func (c *recordingToolCallback) OnToolInputStart(name, id string, _ map[string]interface{}) {
	c.record("OnToolInputStart:" + name)
}
func (c *recordingToolCallback) OnToolInputEnd(name, id string, _ map[string]interface{}) {
	c.record("OnToolInputEnd:" + name)
}
func (c *recordingToolCallback) OnToolResult(name, id string, _ interface{}) {
	c.record("OnToolResult:" + name)
}
func (c *recordingToolCallback) OnToolError(name, id string, _ error) {
	c.record("OnToolError:" + name)
}

// TestCallback_ForwardsEvents checks the event stream and user callback both
// observe every lifecycle event, in order.
func TestCallback_ForwardsEvents(t *testing.T) {
	user := &recordingToolCallback{}
	var events []*types.ToolEvent
	cb := NewToolCallback(user, func(r types.StreamResult) {
		if r.Type != "tool_event" || r.ToolEvent == nil {
			t.Errorf("unexpected stream result: %+v", r)
		}
		events = append(events, r.ToolEvent)
	})

	cb.OnToolCall("t", "call_1", nil)
	cb.OnToolInputStart("t", "call_1", nil)
	cb.OnToolInputEnd("t", "call_1", nil)
	cb.OnToolResult("t", "call_1", "out")

	wantUser := []string{"OnToolCall:t", "OnToolInputStart:t", "OnToolInputEnd:t", "OnToolResult:t"}
	if len(user.Calls) != len(wantUser) {
		t.Fatalf("user calls = %v", user.Calls)
	}
	for i := range wantUser {
		if user.Calls[i] != wantUser[i] {
			t.Fatalf("user call %d = %q, want %q", i, user.Calls[i], wantUser[i])
		}
	}
	wantEvents := []string{
		types.StreamEventToolCall,
		types.StreamEventToolInputStart,
		types.StreamEventToolInputEnd,
		types.StreamEventToolResult,
	}
	if len(events) != len(wantEvents) {
		t.Fatalf("events = %d, want %d", len(events), len(wantEvents))
	}
	for i := range wantEvents {
		if events[i].Event != wantEvents[i] {
			t.Fatalf("event %d = %q, want %q", i, events[i].Event, wantEvents[i])
		}
	}
}

// TestCallback_Close drops subsequent events and clears start times.
func TestCallback_Close(t *testing.T) {
	user := &recordingToolCallback{}
	sent := 0
	cb := NewToolCallback(user, func(types.StreamResult) { sent++ })
	cb.mu.Lock()
	cb.toolCallState["call_1"] = time.Now()
	cb.mu.Unlock()

	cb.Close()

	if !cb.closed {
		t.Fatal("Close must mark the callback closed")
	}
	if len(cb.toolCallState) != 0 {
		t.Fatalf("Close must clear toolCallState, got %d", len(cb.toolCallState))
	}
	cb.OnToolCall("t", "call_2", nil)
	if sent != 0 {
		t.Fatalf("closed callback sent %d events, want 0", sent)
	}
	// The user callback is still invoked: Close stops stream events only.
	if len(user.Calls) != 1 {
		t.Fatalf("user callback calls = %v", user.Calls)
	}
}

// TestCallback_DurationTracked checks OnToolResult/OnToolError report the time
// since OnToolInputStart and forget the start time.
func TestCallback_DurationTracked(t *testing.T) {
	var events []*types.ToolEvent
	cb := NewToolCallback(nil, func(r types.StreamResult) { events = append(events, r.ToolEvent) })

	cb.OnToolInputStart("t", "call_1", nil)
	time.Sleep(time.Millisecond)
	cb.OnToolResult("t", "call_1", "out")
	if got := events[len(events)-1].Duration; got < time.Millisecond {
		t.Fatalf("result duration = %v, want >= 1ms", got)
	}
	cb.mu.Lock()
	_, stillThere := cb.toolCallState["call_1"]
	cb.mu.Unlock()
	if stillThere {
		t.Fatal("start time must be deleted after the result")
	}

	cb.OnToolInputStart("t", "call_2", nil)
	cb.OnToolError("t", "call_2", errors.New("boom"))
	if got := events[len(events)-1]; got.Event != types.StreamEventToolError || got.Error != "boom" {
		t.Fatalf("unexpected error event: %+v", got)
	}
}
