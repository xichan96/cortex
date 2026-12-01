package task

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/types"
)

// fakeManager implements Manager without any session/agentapi dependency.
type fakeManager struct {
	events  []Event
	stream  chan Event // when non-nil, Subscribe returns it instead of events
	subErr  error
	sendErr error

	mu           sync.Mutex
	sent         []OutboundMessage
	sentConv     string
	cancelCalls  int
	unsubscribed bool
}

func (m *fakeManager) Subscribe(_ context.Context, _, _ string) (<-chan Event, func(), error) {
	if m.subErr != nil {
		return nil, nil, m.subErr
	}
	ch := m.stream
	if ch == nil {
		ch = make(chan Event, len(m.events))
		for _, ev := range m.events {
			ch <- ev
		}
		close(ch)
	}
	return ch, func() {
		m.mu.Lock()
		m.unsubscribed = true
		m.mu.Unlock()
	}, nil
}

func (m *fakeManager) SendMessage(_ context.Context, _, convID string, msg OutboundMessage) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sendErr != nil {
		return m.sendErr
	}
	m.sent = append(m.sent, msg)
	m.sentConv = convID
	return nil
}

func (m *fakeManager) CancelTurn(context.Context, string, string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cancelCalls++
	return nil
}

func event(t *testing.T, eventType string, seq int64, payload any) Event {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	return Event{Type: eventType, Seq: &seq, Data: raw}
}

func textEvent(t *testing.T, eventType string, seq int64, parts ...string) Event {
	t.Helper()
	payloadParts := make([]map[string]any, 0, len(parts))
	for _, content := range parts {
		payloadParts = append(payloadParts, map[string]any{"type": PartTypeText, "content": content})
	}
	return event(t, eventType, seq, map[string]any{"state": "final", "parts": payloadParts})
}

func TestRunRejectsInvalidRequest(t *testing.T) {
	tests := []struct {
		name string
		req  Request
		want string
	}{
		{name: "nil manager", req: Request{}, want: "nil manager"},
		{name: "empty conversation", req: Request{Manager: &fakeManager{}}, want: "conversation id required"},
		{name: "blank conversation", req: Request{Manager: &fakeManager{}, ConversationID: "  "}, want: "conversation id required"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Run(context.Background(), tc.req)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want containing %q", err, tc.want)
			}
		})
	}
}

func TestRunHappyPath(t *testing.T) {
	tests := []struct {
		name         string
		events       []Event
		baseline     int64
		parts        []types.MessagePart
		wantContent  string
		wantTokens   int64
		wantStop     string
		wantTextPart string
	}{
		{
			name: "default instruction becomes a text part",
			events: []Event{
				event(t, EventMessageNew, 2, map[string]any{"message": map[string]any{
					"id": "a1", "sender": map[string]any{"type": PrincipalAgent},
				}}),
				event(t, EventUsage, 3, map[string]any{"message_id": "a1", "tokens": 7}),
				textEvent(t, EventMessageFinalize, 4, "hello ", "world"),
			},
			wantContent:  "hello world",
			wantTokens:   7,
			wantStop:     "final",
			wantTextPart: "do it",
		},
		{
			name: "explicit parts replace instruction",
			events: []Event{
				textEvent(t, EventMessageFinalize, 2, "ok"),
			},
			parts:        []types.MessagePart{types.TextPart{Text: "explicit"}},
			wantContent:  "ok",
			wantStop:     "final",
			wantTextPart: "explicit",
		},
		{
			name: "baseline filters replayed frames",
			events: []Event{
				textEvent(t, EventMessageFinalize, 5, "stale"),
				textEvent(t, EventMessageFinalize, 9, "fresh"),
			},
			baseline:    5,
			wantContent: "fresh",
			wantStop:    "final",
		},
		{
			name: "usage for another message is ignored",
			events: []Event{
				event(t, EventMessageNew, 2, map[string]any{"message": map[string]any{
					"id": "a1", "sender": map[string]any{"type": PrincipalAgent},
				}}),
				event(t, EventUsage, 3, map[string]any{"message_id": "a1", "tokens": 7}),
				event(t, EventUsage, 4, map[string]any{"message_id": "other", "tokens": 100}),
				textEvent(t, EventMessageFinalize, 5, "done"),
			},
			wantContent:  "done",
			wantTokens:   7,
			wantStop:     "final",
			wantTextPart: "do it",
		},
		{
			name: "usage before message.new is counted",
			events: []Event{
				event(t, EventUsage, 2, map[string]any{"message_id": "", "tokens": 3}),
				textEvent(t, EventMessageFinalize, 3, "done"),
			},
			wantContent:  "done",
			wantTokens:   3,
			wantStop:     "final",
			wantTextPart: "do it",
		},
		{
			name: "failed finalize uses the reason",
			events: []Event{
				event(t, EventMessageFinalize, 2, map[string]any{"state": MessageStateFailed, "reason": "rate_limited"}),
			},
			wantStop: "rate_limited",
		},
		{
			name: "failed finalize without reason falls back to unknown",
			events: []Event{
				event(t, EventMessageFinalize, 2, map[string]any{"state": MessageStateFailed}),
			},
			wantStop: FailReasonUnknown,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mgr := &fakeManager{events: tc.events}
			res, err := Run(context.Background(), Request{
				Manager:        mgr,
				UserID:         "u1",
				ConversationID: "c1",
				Instruction:    "do it",
				ClientMsgID:    "cm1",
				BaselineSeq:    tc.baseline,
				Parts:          tc.parts,
			})
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if res.Content != tc.wantContent || res.Tokens != tc.wantTokens || res.StopReason != tc.wantStop {
				t.Fatalf("result = %+v, want content=%q tokens=%d stop=%q", res, tc.wantContent, tc.wantTokens, tc.wantStop)
			}
			if !mgr.unsubscribed {
				t.Fatal("unsubscribe was not called")
			}
			if len(mgr.sent) != 1 || mgr.sentConv != "c1" || mgr.sent[0].ClientMsgID != "cm1" {
				t.Fatalf("sent = %+v conv=%q", mgr.sent, mgr.sentConv)
			}
			if tc.wantTextPart != "" {
				got, ok := mgr.sent[0].Parts[0].(types.TextPart)
				if !ok || got.Text != tc.wantTextPart {
					t.Fatalf("sent part = %#v, want TextPart{%q}", mgr.sent[0].Parts[0], tc.wantTextPart)
				}
			}
		})
	}
}

func TestRunPropagatesErrors(t *testing.T) {
	subErr := errors.New("subscribe failed")
	sendErr := errors.New("send failed")
	tests := []struct {
		name string
		mgr  *fakeManager
		want error
	}{
		{name: "subscribe error", mgr: &fakeManager{subErr: subErr}, want: subErr},
		{name: "send error", mgr: &fakeManager{sendErr: sendErr}, want: sendErr},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Run(context.Background(), Request{
				Manager: tc.mgr, ConversationID: "c1", Instruction: "x",
			})
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestRunCancellationCancelsTurn(t *testing.T) {
	mgr := &fakeManager{stream: make(chan Event)}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := Run(ctx, Request{
			Manager: mgr, ConversationID: "c1", Instruction: "x",
		})
		done <- err
	}()

	// Give Run time to subscribe and send before cancelling.
	deadline := time.Now().Add(2 * time.Second)
	for {
		mgr.mu.Lock()
		sent := len(mgr.sent)
		mgr.mu.Unlock()
		if sent == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Run did not send the message")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after cancellation")
	}
	if mgr.cancelCalls != 1 {
		t.Fatalf("CancelTurn calls = %d, want 1", mgr.cancelCalls)
	}
}
