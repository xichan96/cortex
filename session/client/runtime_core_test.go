package client

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/engine"
	agentproviders "github.com/xichan96/cortex/agent/memory/providers"
	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/session"
	"github.com/xichan96/cortex/session/runtime"
)

// newInertSession builds a real session session with no agent and no started run
// loop. ID/Context/Input/Output/Close all work, which is what ClientSession and
// SessionRuntime touch in these unit tests.
func newInertSession(t *testing.T, id string) *session.Session {
	t.Helper()
	return session.NewSession(session.SessionOptions{
		ID:     id,
		Ctx:    context.Background(),
		Config: session.DefaultConfig(),
		Wake:   session.NoWakeSource(),
	})
}

func newDetachedClientSession(t *testing.T, id string, buf int) *ClientSession {
	t.Helper()
	return &ClientSession{
		Session:    newInertSession(t, id),
		inputChan:  make(chan interface{}, buf),
		outputChan: make(chan *Event, buf),
		doneChan:   make(chan struct{}),
		errChan:    make(chan error, 1),
	}
}

type runtimeRecorder struct {
	mu     sync.Mutex
	events []sessionruntime.Event
}

func (r *runtimeRecorder) record(ev sessionruntime.Event) {
	r.mu.Lock()
	r.events = append(r.events, ev)
	r.mu.Unlock()
}

func (r *runtimeRecorder) snapshot() []sessionruntime.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]sessionruntime.Event(nil), r.events...)
}

func waitCond(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("condition not met before timeout")
}

func waitSettled(t *testing.T, rt *SessionRuntime) {
	t.Helper()
	select {
	case <-rt.Settled():
	case <-time.After(3 * time.Second):
		t.Fatal("runtime did not settle")
	}
}

func TestSessionRuntimePromptLifecycle(t *testing.T) {
	cs := newDetachedClientSession(t, "rt-1", 16)
	rt := NewSessionRuntime(cs)
	t.Cleanup(func() { _ = rt.Close(context.Background()) })

	rec := &runtimeRecorder{}
	unsub := rt.Subscribe(rec.record)
	defer unsub()

	disposition, err := rt.Prompt(context.Background(), sessionruntime.PromptInput{
		Text: "hi",
		Images: []sessionruntime.Image{
			{Data: []byte("png"), MIMEType: "image/png"},
			{URL: "https://example.com/x.png", Detail: "auto"},
			{},
		},
	})
	if err != nil || disposition != sessionruntime.DispositionStarted {
		t.Fatalf("Prompt = (%q, %v)", disposition, err)
	}
	var input types.AgentInput
	select {
	case raw := <-cs.inputChan:
		input = raw.(types.AgentInput)
	case <-time.After(2 * time.Second):
		t.Fatal("prompt was not forwarded to the session")
	}
	if input.Text != "hi" || len(input.Parts) != 2 {
		t.Fatalf("forwarded input = %+v", input)
	}
	if data, ok := input.Parts[0].(types.ImageDataPart); !ok || string(data.Data) != "png" {
		t.Fatalf("data image part = %#v", input.Parts[0])
	}
	if urlPart, ok := input.Parts[1].(types.ImageURLPart); !ok || urlPart.URL == "" {
		t.Fatalf("url image part = %#v", input.Parts[1])
	}

	cs.outputChan <- &Event{Type: EventTypeMessage, Content: "he"}
	cs.outputChan <- &Event{Type: EventTypeMessage, Content: "llo"}
	cs.outputChan <- &Event{Type: EventTypeThinking, Thinking: "why"}
	cs.outputChan <- &Event{Type: EventTypeToolStart, ToolName: "echo", ToolCallID: "t1", ToolInput: map[string]interface{}{"x": "y"}}
	cs.outputChan <- &Event{Type: EventTypeToolResult, ToolName: "echo", ToolCallID: "t1", ToolOutput: "ok"}
	cs.outputChan <- &Event{Type: EventTypeDone}
	waitSettled(t, rt)

	state := rt.State()
	if state.SessionID != "rt-1" || state.IsStreaming || state.PendingToolCalls != 0 {
		t.Fatalf("state = %+v", state)
	}

	var starts, messageStarts, updates, toolStarts, toolEnds int
	var finalText string
	var endPayload sessionruntime.AgentEndPayload
	for _, ev := range rec.snapshot() {
		switch ev.Type {
		case sessionruntime.EventAgentStart:
			starts++
		case sessionruntime.EventMessageStart:
			messageStarts++
		case sessionruntime.EventMessageUpdate:
			updates++
		case sessionruntime.EventToolExecutionStart:
			toolStarts++
		case sessionruntime.EventToolExecutionEnd:
			toolEnds++
		case sessionruntime.EventAgentEnd:
			if err := json.Unmarshal(ev.Payload, &endPayload); err != nil {
				t.Fatalf("unmarshal agent end: %v", err)
			}
			if len(endPayload.Messages) == 1 {
				finalText = endPayload.Messages[0].Text
			}
		}
	}
	if starts != 1 || messageStarts != 1 || updates != 3 {
		t.Fatalf("starts=%d messageStarts=%d updates=%d", starts, messageStarts, updates)
	}
	if toolStarts != 1 || toolEnds != 1 {
		t.Fatalf("toolStarts=%d toolEnds=%d", toolStarts, toolEnds)
	}
	if finalText != "hello" {
		t.Fatalf("final text = %q", finalText)
	}

	// A session without an agent has no memory provider: Entries is empty.
	res, err := rt.Entries(context.Background(), sessionruntime.EntryQuery{})
	if err != nil || len(res.Entries) != 0 {
		t.Fatalf("Entries = (%+v, %v)", res, err)
	}
}

func TestSessionRuntimeBusySteerFollowUp(t *testing.T) {
	cs := newDetachedClientSession(t, "rt-2", 8)
	rt := NewSessionRuntime(cs)
	t.Cleanup(func() { _ = rt.Close(context.Background()) })
	ctx := context.Background()

	if _, err := rt.Prompt(ctx, sessionruntime.PromptInput{Text: "first"}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	if _, err := rt.Prompt(ctx, sessionruntime.PromptInput{Text: "again"}); !errors.Is(err, sessionruntime.ErrBusy) {
		t.Fatalf("busy prompt err = %v", err)
	}
	if d, err := rt.Prompt(ctx, sessionruntime.PromptInput{Text: "steer", StreamingBehavior: sessionruntime.BehaviorSteer}); err != nil || d != sessionruntime.DispositionQueued {
		t.Fatalf("steer = (%q, %v)", d, err)
	}
	if d, err := rt.Prompt(ctx, sessionruntime.PromptInput{Text: "follow", StreamingBehavior: sessionruntime.BehaviorFollowUp}); err != nil || d != sessionruntime.DispositionQueued {
		t.Fatalf("follow-up = (%q, %v)", d, err)
	}
	if rt.State().IsStreaming != true {
		t.Fatal("runtime should be streaming")
	}

	// Pending tool calls are tracked until their result arrives.
	cs.outputChan <- &Event{Type: EventTypeToolStart, ToolName: "echo", ToolCallID: "t1"}
	waitCond(t, func() bool { return rt.State().PendingToolCalls == 1 })
	cs.outputChan <- &Event{Type: EventTypeToolResult, ToolName: "echo", ToolCallID: "t1"}
	waitCond(t, func() bool { return rt.State().PendingToolCalls == 0 })

	aborted := make(chan error, 1)
	go func() { aborted <- rt.Abort(context.Background()) }()
	cs.outputChan <- &Event{Type: EventTypeDone}
	select {
	case err := <-aborted:
		if err != nil {
			t.Fatalf("Abort: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Abort did not return after settle")
	}
}

func TestSessionRuntimeAbortContext(t *testing.T) {
	cs := newDetachedClientSession(t, "rt-3", 8)
	rt := NewSessionRuntime(cs)
	t.Cleanup(func() { _ = rt.Close(context.Background()) })

	if _, err := rt.Prompt(context.Background(), sessionruntime.PromptInput{Text: "go"}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := rt.Abort(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Abort err = %v, want context.Canceled", err)
	}
	cs.outputChan <- &Event{Type: EventTypeDone}
	waitSettled(t, rt)
}

func TestSessionRuntimeErrorAndEmptyEvents(t *testing.T) {
	cs := newDetachedClientSession(t, "rt-4", 8)
	rt := NewSessionRuntime(cs)
	t.Cleanup(func() { _ = rt.Close(context.Background()) })

	rec := &runtimeRecorder{}
	unsub := rt.Subscribe(rec.record)
	defer unsub()

	if _, err := rt.Prompt(context.Background(), sessionruntime.PromptInput{Text: "go"}); err != nil {
		t.Fatal(err)
	}
	cs.outputChan <- nil
	cs.outputChan <- &Event{Type: EventTypeThinking}
	cs.outputChan <- &Event{Type: EventTypeMessage}
	cs.outputChan <- &Event{Type: EventTypeError, Error: "boom"}
	waitSettled(t, rt)

	if got := rt.State().Error; got != "boom" {
		t.Fatalf("state error = %q", got)
	}
	var sawUpdate bool
	var endPayload sessionruntime.AgentEndPayload
	for _, ev := range rec.snapshot() {
		if ev.Type == sessionruntime.EventMessageUpdate {
			sawUpdate = true
		}
		if ev.Type == sessionruntime.EventAgentEnd {
			if err := json.Unmarshal(ev.Payload, &endPayload); err != nil {
				t.Fatal(err)
			}
		}
	}
	if sawUpdate {
		t.Fatal("empty message/thinking events must not emit updates")
	}
	if endPayload.Error != "boom" || endPayload.Aborted {
		t.Fatalf("agent end = %+v", endPayload)
	}

	// A new prompt after settling starts a fresh round.
	if d, err := rt.Prompt(context.Background(), sessionruntime.PromptInput{Text: "again"}); err != nil || d != sessionruntime.DispositionStarted {
		t.Fatalf("second prompt = (%q, %v)", d, err)
	}
	cs.outputChan <- &Event{Type: EventTypeDone}
	waitSettled(t, rt)
}

func TestSessionRuntimeEntriesFromMemory(t *testing.T) {
	ctx := context.Background()
	mem := agentproviders.NewSimpleMemoryProvider()
	eng, err := engine.NewAgentEngine(&scriptedProvider{reply: "x"}, engine.Options{Memory: mem})
	if err != nil {
		t.Fatalf("NewAgentEngine: %v", err)
	}
	if err := mem.AddMessage(ctx, types.Message{Role: "user", Content: "one"}); err != nil {
		t.Fatal(err)
	}
	if err := mem.AddMessage(ctx, types.Message{Role: "assistant", Content: "two"}); err != nil {
		t.Fatal(err)
	}
	sess := session.NewSession(session.SessionOptions{
		ID:     "entries",
		Agent:  eng,
		Ctx:    ctx,
		Config: session.DefaultConfig(),
		Wake:   session.NoWakeSource(),
	})
	cs := &ClientSession{
		Session:    sess,
		inputChan:  make(chan interface{}, 4),
		outputChan: make(chan *Event, 4),
		doneChan:   make(chan struct{}),
		errChan:    make(chan error, 1),
	}
	rt := NewSessionRuntime(cs)
	t.Cleanup(func() { _ = rt.Close(ctx) })

	res, err := rt.Entries(ctx, sessionruntime.EntryQuery{})
	if err != nil || len(res.Entries) != 2 {
		t.Fatalf("Entries = (%+v, %v)", res, err)
	}
	if res.Entries[0].Message.Role != "user" || res.Entries[0].Message.Text != "one" {
		t.Fatalf("first entry = %+v", res.Entries[0])
	}

	since, err := rt.Entries(ctx, sessionruntime.EntryQuery{Since: "msg-1"})
	if err != nil || len(since.Entries) != 1 || since.Entries[0].ID != "msg-2" {
		t.Fatalf("since = (%+v, %v)", since, err)
	}
	limited, err := rt.Entries(ctx, sessionruntime.EntryQuery{Limit: 1})
	if err != nil || len(limited.Entries) != 1 || limited.Entries[0].Message.Text != "two" {
		t.Fatalf("limit = (%+v, %v)", limited, err)
	}
	unknown, err := rt.Entries(ctx, sessionruntime.EntryQuery{Since: "missing"})
	if err != nil || len(unknown.Entries) != 2 {
		t.Fatalf("unknown cursor = (%+v, %v)", unknown, err)
	}
}

func TestImagesToParts(t *testing.T) {
	if got := imagesToParts(nil); got != nil {
		t.Fatalf("nil images = %+v", got)
	}
	parts := imagesToParts([]sessionruntime.Image{
		{Data: []byte("d"), MIMEType: "image/png"},
		{URL: "https://x", Detail: "high"},
		{},
	})
	if len(parts) != 2 {
		t.Fatalf("parts = %+v", parts)
	}
}

func TestSessionRuntimeSubscribeUnsubscribe(t *testing.T) {
	cs := newDetachedClientSession(t, "rt-5", 8)
	rt := NewSessionRuntime(cs)
	t.Cleanup(func() { _ = rt.Close(context.Background()) })

	if unsub := rt.Subscribe(nil); unsub == nil {
		t.Fatal("nil subscriber should return a no-op unsubscribe")
	}

	first := &runtimeRecorder{}
	second := &runtimeRecorder{}
	unsubFirst := rt.Subscribe(first.record)
	unsubSecond := rt.Subscribe(second.record)

	cs.outputChan <- &Event{Type: EventTypeMessage, Content: "a"}
	waitCond(t, func() bool { return len(second.snapshot()) >= 2 })
	unsubFirst()

	cs.outputChan <- &Event{Type: EventTypeMessage, Content: "b"}
	waitCond(t, func() bool { return len(second.snapshot()) >= 3 })

	if got := len(first.snapshot()); got != 2 {
		t.Fatalf("first subscriber events = %d, want 2", got)
	}
	unsubSecond()
}

func TestSessionRuntimeCloseAndReopen(t *testing.T) {
	cs := newDetachedClientSession(t, "rt-6", 4)
	rt := NewSessionRuntime(cs)

	if rt.State().SessionID != "rt-6" || rt.State().IsStreaming {
		t.Fatalf("initial state = %+v", rt.State())
	}
	if err := rt.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := rt.Close(context.Background()); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if _, err := rt.Prompt(context.Background(), sessionruntime.PromptInput{Text: "late"}); !errors.Is(err, sessionruntime.ErrClosed) {
		t.Fatalf("prompt after close = %v", err)
	}
}
