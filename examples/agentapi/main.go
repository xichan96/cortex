// Package main is a minimal, runnable agentapi host.
//
// It shows the full injection surface: an in-memory ConversationStore, an
// echo RuntimeFactory (no LLM key needed), a system-prompt callback and the
// HTTP/WS routes. Replace echoRuntime with a dino-backed runtime in a real
// product.
package main

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/xichan96/cortex/agentapi"
	"github.com/xichan96/cortex/dino/session"
	proto "github.com/xichan96/cortex/dino/session/proto"
)

func main() {
	store := newMemoryStore()
	api, err := agentapi.New(agentapi.Options{
		Store:   store,
		Runtime: &echoFactory{},
		SystemPrompt: func(context.Context, *agentapi.Conversation) string {
			return "You are a concise demo agent."
		},
		BasePath: "/api",
		Authorize: agentapi.AuthorizerFunc(func(context.Context, *http.Request) (string, error) {
			return "demo", nil
		}),
	})
	if err != nil {
		log.Fatal(err)
	}
	defer api.Close(context.Background())

	mux := http.NewServeMux()
	mux.Handle("/api/", api)
	// Set explicit timeouts even in an example: copying a bare ListenAndServe
	// into production leaves the server open to slow-header/connection abuse.
	srv := &http.Server{
		Addr:              "127.0.0.1:8080",
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	log.Println("agentapi example: http://127.0.0.1:8080/api  (POST /api/conversations)")
	log.Fatal(srv.ListenAndServe())
}

// echoFactory creates one echo runtime per conversation. A real host returns a
// dino session configured with its provider, tools and system prompt.
type echoFactory struct {
	mu sync.Mutex
	by map[string]*echoRuntime
}

func (f *echoFactory) NewSession(_ context.Context, cfg agentapi.SessionConfig) (agentapi.SessionRuntime, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.by == nil {
		f.by = map[string]*echoRuntime{}
	}
	if rt := f.by[cfg.Conversation.ID]; rt != nil {
		return rt, nil
	}
	rt := &echoRuntime{events: make(chan *session.Event, 16)}
	f.by[cfg.Conversation.ID] = rt
	return rt, nil
}

type echoRuntime struct {
	events chan *session.Event
}

func (r *echoRuntime) ID() string { return "echo" }
func (r *echoRuntime) Send(_ context.Context, parts []proto.AgentMessagePart) (string, error) {
	var text []string
	for _, p := range parts {
		if p.Type == proto.AgentPartTypeText {
			text = append(text, p.Content)
		}
	}
	go func() {
		r.events <- &session.Event{Type: session.EventTypeMessage, Content: "echo: " + strings.Join(text, " ")}
		r.events <- &session.Event{Type: session.EventTypeDone}
	}()
	return "", nil
}
func (r *echoRuntime) Cancel(context.Context) error  { return nil }
func (r *echoRuntime) Events() <-chan *session.Event { return r.events }
func (r *echoRuntime) Close(context.Context) error   { return nil }

// memoryStore is intentionally small: enough for the demo and a template for
// replacing GORM/SQLite with any persistence.
type memoryStore struct {
	mu    sync.Mutex
	convs map[string]*agentapi.Conversation
	msgs  map[string][]*proto.Message
	seq   map[string]int64
}

func newMemoryStore() *memoryStore {
	return &memoryStore{
		convs: map[string]*agentapi.Conversation{},
		msgs:  map[string][]*proto.Message{},
		seq:   map[string]int64{},
	}
}

func (s *memoryStore) CreateConversation(_ context.Context, owner string, req agentapi.CreateConversation) (*agentapi.Conversation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := fmt.Sprintf("c%d", len(s.convs)+1)
	now := time.Now()
	c := &agentapi.Conversation{
		ID: id, UserID: owner, Title: req.Title, Model: req.Model,
		SystemPrompt: req.SystemPrompt, State: "active", CreatedAt: now, UpdatedAt: now,
	}
	s.convs[id] = c
	return c, nil
}

func (s *memoryStore) GetConversation(_ context.Context, user, id string) (*agentapi.Conversation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.convs[id]
	if c == nil || c.UserID != user {
		return nil, agentapi.ErrNotFound
	}
	c.LastSeq = s.seq[id]
	return c, nil
}

func (s *memoryStore) ListConversations(_ context.Context, user string) ([]*agentapi.Conversation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*agentapi.Conversation, 0, len(s.convs))
	for _, c := range s.convs {
		if c.UserID == user {
			c.LastSeq = s.seq[c.ID]
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (s *memoryStore) UpdateConversation(_ context.Context, user, id string, p agentapi.UpdateConversation) (*agentapi.Conversation, error) {
	c, err := s.GetConversation(context.Background(), user, id)
	if err != nil {
		return nil, err
	}
	if p.Title != nil {
		c.Title = *p.Title
	}
	if p.Model != nil {
		c.Model = *p.Model
	}
	if p.SystemPrompt != nil {
		c.SystemPrompt = *p.SystemPrompt
	}
	c.UpdatedAt = time.Now()
	return c, nil
}

func (s *memoryStore) DeleteConversation(_ context.Context, user, id string) error {
	if _, err := s.GetConversation(context.Background(), user, id); err != nil {
		return err
	}
	s.mu.Lock()
	delete(s.convs, id)
	delete(s.msgs, id)
	delete(s.seq, id)
	s.mu.Unlock()
	return nil
}

func (s *memoryStore) Append(_ context.Context, conv string, m *proto.Message) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq[conv]++
	m.Seq = s.seq[conv]
	if m.ID == "" {
		m.ID = fmt.Sprintf("m%d", m.Seq)
	}
	s.msgs[conv] = append(s.msgs[conv], m)
	return nil
}

func (s *memoryStore) GetByID(_ context.Context, conv, id string) (*proto.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range s.msgs[conv] {
		if m.ID == id {
			return m, nil
		}
	}
	return nil, agentapi.ErrNotFound
}

func (s *memoryStore) GetByClientMsgID(_ context.Context, conv, cid string) (*proto.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range s.msgs[conv] {
		if m.ClientMsgID == cid {
			return m, nil
		}
	}
	return nil, agentapi.ErrNotFound
}

func (s *memoryStore) GetPage(_ context.Context, conv string, since, before *int64, limit int) ([]*proto.Message, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows := append([]*proto.Message(nil), s.msgs[conv]...)
	sort.Slice(rows, func(i, j int) bool { return rows[i].Seq < rows[j].Seq })
	out := make([]*proto.Message, 0, len(rows))
	for _, m := range rows {
		if since != nil && m.Seq <= *since {
			continue
		}
		if before != nil && m.Seq >= *before {
			continue
		}
		out = append(out, m)
	}
	if limit > 0 && len(out) > limit {
		return out[:limit], true, nil
	}
	return out, false, nil
}

func (s *memoryStore) UpdateContent(_ context.Context, id, content, parts string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, rows := range s.msgs {
		for _, m := range rows {
			if m.ID == id {
				m.Content, m.Parts = content, parts
			}
		}
	}
	return nil
}

func (s *memoryStore) UpdateState(_ context.Context, id, state, reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, rows := range s.msgs {
		for _, m := range rows {
			if m.ID == id {
				m.State, m.Reason = state, reason
			}
		}
	}
	return nil
}

func (s *memoryStore) UpdateUsage(_ context.Context, id, usage string) error {
	return nil
}

func (s *memoryStore) MarkRead(_ context.Context, user, conv string, seq int64) error {
	c, err := s.GetConversation(context.Background(), user, conv)
	if err != nil {
		return err
	}
	s.mu.Lock()
	c.LastReadSeq = seq
	s.mu.Unlock()
	return nil
}

func (s *memoryStore) MaxSeq(_ context.Context, conv string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.seq[conv], nil
}

func (s *memoryStore) FailStaleStreamingBefore(context.Context, time.Time, []string, string) (int64, error) {
	return 0, nil
}
