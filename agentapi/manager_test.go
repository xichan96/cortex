package agentapi

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/xichan96/cortex/dino/session"
	"github.com/xichan96/cortex/dino/session/proto"
)

type runtimeStore struct {
	mu   sync.Mutex
	conv *Conversation
	msgs []*sessionproto.Message
	seq  int64
	read int64
}

func newRuntimeStore() *runtimeStore {
	return &runtimeStore{conv: &Conversation{ID: "c1", UserID: "u1", Title: "t"}}
}
func (s *runtimeStore) CreateConversation(context.Context, string, CreateConversation) (*Conversation, error) {
	return s.conv, nil
}
func (s *runtimeStore) GetConversation(_ context.Context, user, id string) (*Conversation, error) {
	if user != s.conv.UserID || id != s.conv.ID {
		return nil, ErrNotFound
	}
	return s.conv, nil
}
func (s *runtimeStore) ListConversations(context.Context, string) ([]*Conversation, error) {
	return []*Conversation{s.conv}, nil
}
func (s *runtimeStore) UpdateConversation(context.Context, string, string, UpdateConversation) (*Conversation, error) {
	return s.conv, nil
}
func (s *runtimeStore) DeleteConversation(context.Context, string, string) error { return nil }
func (s *runtimeStore) Append(_ context.Context, conv string, m *sessionproto.Message) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	m.Seq = s.seq
	if m.ID == "" {
		m.ID = "m" + string(rune('0'+s.seq))
	}
	s.msgs = append(s.msgs, m)
	return nil
}
func (s *runtimeStore) GetByID(context.Context, string, string) (*sessionproto.Message, error) {
	return nil, ErrNotFound
}
func (s *runtimeStore) GetByClientMsgID(context.Context, string, string) (*sessionproto.Message, error) {
	return nil, ErrNotFound
}
func (s *runtimeStore) GetPage(_ context.Context, _ string, since, _ *int64, limit int) ([]*sessionproto.Message, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []*sessionproto.Message{}
	for _, m := range s.msgs {
		if since != nil && m.Seq <= *since {
			continue
		}
		out = append(out, m)
	}
	return out, false, nil
}
func (s *runtimeStore) UpdateContent(_ context.Context, id, content, parts string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range s.msgs {
		if m.ID == id {
			m.Content, m.Parts = content, parts
		}
	}
	return nil
}
func (s *runtimeStore) UpdateState(_ context.Context, id, state, reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range s.msgs {
		if m.ID == id {
			m.State, m.Reason = state, reason
		}
	}
	return nil
}
func (s *runtimeStore) UpdateUsage(context.Context, string, string) error { return nil }
func (s *runtimeStore) MarkRead(_ context.Context, _, _ string, seq int64) error {
	s.read = seq
	return nil
}
func (s *runtimeStore) MaxSeq(context.Context, string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.seq, nil
}
func (s *runtimeStore) FailStaleStreamingBefore(context.Context, time.Time, []string, string) (int64, error) {
	return 0, nil
}

type fakeRuntime struct {
	events chan *session.Event
	sent   []sessionproto.AgentMessagePart
	cancel bool
}

func (f *fakeRuntime) ID() string { return "r1" }
func (f *fakeRuntime) Send(_ context.Context, parts []sessionproto.AgentMessagePart) (string, error) {
	f.sent = parts
	go func() {
		f.events <- &session.Event{Type: session.EventTypeMessage, Content: "hi"}
		f.events <- &session.Event{Type: session.EventTypeDone}
	}()
	return "", nil
}
func (f *fakeRuntime) Cancel(context.Context) error  { f.cancel = true; return nil }
func (f *fakeRuntime) Events() <-chan *session.Event { return f.events }
func (f *fakeRuntime) Close(context.Context) error   { return nil }

type fakeFactory struct{ rt *fakeRuntime }

func (f fakeFactory) NewSession(context.Context, SessionConfig) (SessionRuntime, error) {
	return f.rt, nil
}

func TestManagerSendAndFinalize(t *testing.T) {
	store := newRuntimeStore()
	rt := &fakeRuntime{events: make(chan *session.Event, 4)}
	mgr, err := NewManager(Options{Store: store, Runtime: fakeFactory{rt: rt}})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close(context.Background())

	ch, unsub, err := mgr.Subscribe(context.Background(), "u1", "c1")
	if err != nil {
		t.Fatal(err)
	}
	defer unsub()

	ack, err := mgr.SendMessage(context.Background(), "u1", "c1", &sessionproto.MessageSendData{
		ClientMsgID: "cm1",
		ConvID:      "c1",
		Parts:       []sessionproto.AgentMessagePart{{Idx: 0, Type: sessionproto.AgentPartTypeText, Content: "hello"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if ack.Seq == 0 || ack.MessageID == "" {
		t.Fatalf("ack = %+v", ack)
	}

	deadline := time.After(2 * time.Second)
	sawFinalize := false
	for !sawFinalize {
		select {
		case env := <-ch:
			if env.Type == sessionproto.AgentEventMessageFinalize {
				sawFinalize = true
			}
		case <-deadline:
			t.Fatalf("no finalize; msgs=%+v", store.msgs)
		}
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if len(store.msgs) != 2 {
		t.Fatalf("messages = %d: %+v", len(store.msgs), store.msgs)
	}
	if store.msgs[1].Role != "assistant" || store.msgs[1].Content != "hi" || store.msgs[1].State != sessionproto.AgentMessageStateFinal {
		t.Fatalf("assistant = %+v", store.msgs[1])
	}
}
