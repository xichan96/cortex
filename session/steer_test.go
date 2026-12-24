package session

import (
	"context"
	"sync"
	"testing"

	"github.com/xichan96/cortex/agent/engine"
	"github.com/xichan96/cortex/agent/types"
)

// steerSessionProvider scripts ChatWithToolsStream per call index and records
// the messages of each call.
type steerSessionProvider struct {
	mu      sync.Mutex
	calls   [][]types.Message
	handler func(call int, messages []types.Message) []types.StreamMessage
}

func (p *steerSessionProvider) Chat(context.Context, []types.Message) (types.Message, error) {
	return types.Message{Content: "done"}, nil
}

func (p *steerSessionProvider) ChatStream(ctx context.Context, messages []types.Message) (<-chan types.StreamMessage, error) {
	return p.ChatWithToolsStream(ctx, messages, nil)
}

func (p *steerSessionProvider) ChatWithTools(context.Context, []types.Message, []types.Tool) (types.Message, error) {
	return types.Message{Content: "done"}, nil
}

func (p *steerSessionProvider) ChatWithToolsStream(ctx context.Context, messages []types.Message, _ []types.Tool) (<-chan types.StreamMessage, error) {
	snapshot := append([]types.Message(nil), messages...)
	p.mu.Lock()
	call := len(p.calls)
	p.calls = append(p.calls, snapshot)
	handler := p.handler
	p.mu.Unlock()

	out := []types.StreamMessage{{Type: "chunk", Content: "done"}}
	if handler != nil {
		out = handler(call, snapshot)
	}
	ch := make(chan types.StreamMessage, len(out)+1)
	go func() {
		defer close(ch)
		for _, msg := range out {
			select {
			case ch <- msg:
			case <-ctx.Done():
				return
			}
		}
	}()
	return ch, nil
}

func (p *steerSessionProvider) GetModelName() string { return "steer-session-mock" }
func (p *steerSessionProvider) GetModelMetadata() types.ModelMetadata {
	return types.ModelMetadata{Name: "steer-session-mock"}
}

func (p *steerSessionProvider) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.calls)
}

func (p *steerSessionProvider) messagesAt(i int) []types.Message {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls[i]
}

func drainSessionUntilDone(t *testing.T, sess *Session) []*Event {
	t.Helper()
	var events []*Event
	for ev := range sess.Output() {
		events = append(events, ev)
		if ev.Type == EventTypeDone {
			return events
		}
	}
	t.Fatal("session output closed before done event")
	return nil
}

// TestSessionSteer_InjectsIntoRunningTurn verifies Session.Steer reaches the
// engine while a turn is running, is emitted as an EventTypeSteer event, and
// causes the running turn to run another LLM iteration with the injected text.
func TestSessionSteer_InjectsIntoRunningTurn(t *testing.T) {
	provider := &steerSessionProvider{}
	cfg := types.NewAgentConfig()
	cfg.MaxIterations = 3
	eng := mustEngine(t, provider, engine.Options{Config: cfg})
	sess := newTestSession(t, eng)
	sess.Start()

	var steerErr error
	var errMu sync.Mutex
	provider.handler = func(call int, _ []types.Message) []types.StreamMessage {
		if call == 0 {
			err := sess.Steer(types.NewAgentInput("please adjust"))
			errMu.Lock()
			steerErr = err
			errMu.Unlock()
			return []types.StreamMessage{{Type: "chunk", Content: "first answer"}}
		}
		return []types.StreamMessage{{Type: "chunk", Content: "second answer"}}
	}

	sess.Input() <- types.NewAgentInput("go")
	events := drainSessionUntilDone(t, sess)

	errMu.Lock()
	gotErr := steerErr
	errMu.Unlock()
	if gotErr != nil {
		t.Fatalf("Session.Steer: %v", gotErr)
	}
	if got := provider.callCount(); got != 2 {
		t.Fatalf("LLM calls = %d, want 2", got)
	}
	msgs := provider.messagesAt(1)
	if len(msgs) == 0 || msgs[len(msgs)-1].Role != "user" || msgs[len(msgs)-1].Content != "please adjust" {
		t.Fatalf("second LLM call did not end with the injected user message: %+v", msgs)
	}
	var sawSteer bool
	for _, ev := range events {
		if ev.Type == EventTypeSteer {
			sawSteer = true
			if ev.Content != "please adjust" {
				t.Fatalf("steer event content = %q", ev.Content)
			}
		}
	}
	if !sawSteer {
		t.Fatal("expected an EventTypeSteer event")
	}
}

// TestSessionSteer_WhenIdleStartsNewTurn verifies that Steer with no active
// turn is submitted as a regular new turn.
func TestSessionSteer_WhenIdleStartsNewTurn(t *testing.T) {
	provider := &steerSessionProvider{}
	eng := mustEngine(t, provider, engine.Options{Config: types.NewAgentConfig()})
	sess := newTestSession(t, eng)
	sess.Start()

	if err := sess.Steer(types.NewAgentInput("hello")); err != nil {
		t.Fatalf("Steer: %v", err)
	}
	drainSessionUntilDone(t, sess)

	if got := provider.callCount(); got != 1 {
		t.Fatalf("LLM calls = %d, want 1", got)
	}
	msgs := provider.messagesAt(0)
	if len(msgs) == 0 || msgs[len(msgs)-1].Role != "user" || msgs[len(msgs)-1].Content != "hello" {
		t.Fatalf("idle steer was not submitted as a new turn: %+v", msgs)
	}
}
