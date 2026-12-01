package agentapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/approval"
	"github.com/xichan96/cortex/agent/engine"
	"github.com/xichan96/cortex/agent/pipeline"
	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/agentapi"
	"github.com/xichan96/cortex/agentapi/sessionruntime"
	"github.com/xichan96/cortex/session"
	"github.com/xichan96/cortex/session/proto"
)

// memStore is a minimal, concurrency-safe agentapi.ConversationStore. It
// allocates per-conversation sequence numbers and applies content/state
// updates in place, so the test can assert exactly what persistence and a
// reconnect would observe.
type memStore struct {
	mu     sync.Mutex
	nextID int
	convs  map[string]*agentapi.Conversation
	msgs   map[string][]*sessionproto.Message
	byID   map[string]*sessionproto.Message
}

func newMemStore() *memStore {
	return &memStore{
		convs: map[string]*agentapi.Conversation{},
		msgs:  map[string][]*sessionproto.Message{},
		byID:  map[string]*sessionproto.Message{},
	}
}

func (s *memStore) CreateConversation(_ context.Context, owner string, req agentapi.CreateConversation) (*agentapi.Conversation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextID++
	conv := &agentapi.Conversation{
		ID:           fmt.Sprintf("conv-%d", s.nextID),
		UserID:       owner,
		Title:        req.Title,
		Model:        req.Model,
		SystemPrompt: req.SystemPrompt,
		Metadata:     req.Metadata,
		CreatedAt:    time.Now(),
		UpdatedAt:    time.Now(),
	}
	s.convs[conv.ID] = conv
	cp := *conv
	return &cp, nil
}

func (s *memStore) GetConversation(_ context.Context, user, id string) (*agentapi.Conversation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	conv, ok := s.convs[id]
	if !ok || conv.UserID != user {
		return nil, agentapi.ErrNotFound
	}
	cp := *conv
	cp.LastSeq = int64(len(s.msgs[id]))
	return &cp, nil
}

func (s *memStore) ListConversations(_ context.Context, user string) ([]*agentapi.Conversation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*agentapi.Conversation, 0)
	for _, conv := range s.convs {
		if conv.UserID == user {
			cp := *conv
			cp.LastSeq = int64(len(s.msgs[conv.ID]))
			out = append(out, &cp)
		}
	}
	return out, nil
}

func (s *memStore) UpdateConversation(_ context.Context, user, id string, patch agentapi.UpdateConversation) (*agentapi.Conversation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	conv, ok := s.convs[id]
	if !ok || conv.UserID != user {
		return nil, agentapi.ErrNotFound
	}
	if patch.Title != nil {
		conv.Title = *patch.Title
	}
	if patch.Model != nil {
		conv.Model = *patch.Model
	}
	if patch.SystemPrompt != nil {
		conv.SystemPrompt = *patch.SystemPrompt
	}
	if patch.Metadata != nil {
		conv.Metadata = *patch.Metadata
	}
	conv.UpdatedAt = time.Now()
	cp := *conv
	return &cp, nil
}

func (s *memStore) DeleteConversation(_ context.Context, user, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	conv, ok := s.convs[id]
	if !ok || conv.UserID != user {
		return agentapi.ErrNotFound
	}
	delete(s.convs, id)
	for _, row := range s.msgs[id] {
		delete(s.byID, row.ID)
	}
	delete(s.msgs, id)
	return nil
}

func (s *memStore) Append(_ context.Context, convID string, msg *sessionproto.Message) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows := s.msgs[convID]
	msg.ConversationID = convID
	msg.Seq = int64(len(rows) + 1)
	if msg.ID == "" {
		msg.ID = fmt.Sprintf("%s-m%d", convID, msg.Seq)
	}
	if msg.CreatedAt.IsZero() {
		msg.CreatedAt = time.Now()
	}
	if msg.UpdatedAt.IsZero() {
		msg.UpdatedAt = msg.CreatedAt
	}
	stored := *msg
	rows = append(rows, &stored)
	s.msgs[convID] = rows
	s.byID[stored.ID] = &stored
	return nil
}

func (s *memStore) GetByID(_ context.Context, convID, id string) (*sessionproto.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row, ok := s.byID[id]
	if !ok || row.ConversationID != convID {
		return nil, agentapi.ErrNotFound
	}
	cp := *row
	return &cp, nil
}

func (s *memStore) GetByClientMsgID(_ context.Context, convID, clientMsgID string) (*sessionproto.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, row := range s.msgs[convID] {
		if row.ClientMsgID == clientMsgID {
			cp := *row
			return &cp, nil
		}
	}
	return nil, agentapi.ErrNotFound
}

func (s *memStore) GetPage(_ context.Context, convID string, sinceSeq, beforeSeq *int64, limit int) ([]*sessionproto.Message, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows := s.msgs[convID]
	out := make([]*sessionproto.Message, 0, len(rows))
	for _, row := range rows {
		if sinceSeq != nil && row.Seq <= *sinceSeq {
			continue
		}
		if beforeSeq != nil && row.Seq >= *beforeSeq {
			continue
		}
		cp := *row
		out = append(out, &cp)
	}
	hasMore := false
	if limit > 0 && len(out) > limit {
		out = out[:limit]
		hasMore = true
	}
	return out, hasMore, nil
}

func (s *memStore) UpdateContent(_ context.Context, id, content, parts string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	row, ok := s.byID[id]
	if !ok {
		return agentapi.ErrNotFound
	}
	row.Content, row.Parts = content, parts
	row.UpdatedAt = time.Now()
	return nil
}

func (s *memStore) UpdateState(_ context.Context, id, state, reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	row, ok := s.byID[id]
	if !ok {
		return agentapi.ErrNotFound
	}
	row.State, row.Reason = state, reason
	row.UpdatedAt = time.Now()
	return nil
}

func (s *memStore) UpdateUsage(_ context.Context, id, usage string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if row, ok := s.byID[id]; ok {
		row.Usage = usage
	}
	return nil
}

func (s *memStore) MarkRead(_ context.Context, user, convID string, seq int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	conv, ok := s.convs[convID]
	if !ok || conv.UserID != user {
		return agentapi.ErrNotFound
	}
	conv.LastReadSeq = seq
	return nil
}

func (s *memStore) MaxSeq(_ context.Context, convID string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return int64(len(s.msgs[convID])), nil
}

func (s *memStore) FailStaleStreamingBefore(context.Context, time.Time, []string, string) (int64, error) {
	return 0, nil
}

// layerEchoTool is the tool the fake model calls.
type layerEchoTool struct {
	calls atomic.Int32
}

func (t *layerEchoTool) Name() string        { return "echo" }
func (t *layerEchoTool) Description() string { return "echoes the text argument" }
func (t *layerEchoTool) Schema() map[string]interface{} {
	return map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"text": map[string]interface{}{"type": "string"},
		},
	}
}

func (t *layerEchoTool) Execute(_ context.Context, input map[string]interface{}) (interface{}, error) {
	t.calls.Add(1)
	text, _ := input["text"].(string)
	return "echo: " + text, nil
}

func (t *layerEchoTool) Metadata() types.ToolMetadata {
	return types.ToolMetadata{ToolType: "builtin", Risk: types.RiskLow}
}

// layerLLM returns one tool call on the first iteration and a final answer on
// the second. Everything is in-process and deterministic.
type layerLLM struct {
	calls atomic.Int32
}

func (p *layerLLM) Chat(context.Context, []types.Message) (types.Message, error) {
	return types.Message{Content: "unused"}, nil
}

func (p *layerLLM) ChatStream(ctx context.Context, messages []types.Message) (<-chan types.StreamMessage, error) {
	return p.ChatWithToolsStream(ctx, messages, nil)
}

func (p *layerLLM) ChatWithTools(context.Context, []types.Message, []types.Tool) (types.Message, error) {
	return types.Message{Content: "unused"}, nil
}

func (p *layerLLM) ChatWithToolsStream(context.Context, []types.Message, []types.Tool) (<-chan types.StreamMessage, error) {
	ch := make(chan types.StreamMessage, 4)
	if p.calls.Add(1) == 1 {
		ch <- types.StreamMessage{
			Type: "tool_calls",
			ToolCalls: []types.ToolCall{{
				ID:   "call-1",
				Type: "function",
				Function: types.ToolFunction{
					Name:      "echo",
					Arguments: map[string]interface{}{"text": "hello"},
				},
			}},
		}
		ch <- types.StreamMessage{Usage: &types.Usage{PromptTokens: 3, CompletionTokens: 1, TotalTokens: 4}}
	} else {
		ch <- types.StreamMessage{
			Type:    "chunk",
			Content: "final: echo:hello",
			Usage:   &types.Usage{PromptTokens: 5, CompletionTokens: 5, TotalTokens: 10},
		}
		ch <- types.StreamMessage{Type: "end"}
	}
	close(ch)
	return ch, nil
}

func (p *layerLLM) GetModelName() string { return "layer-fake" }

func (p *layerLLM) GetModelMetadata() types.ModelMetadata {
	return types.ModelMetadata{Name: "layer-fake"}
}

// TestCrossLayerCompleteTurn drives one full turn across every layer:
// agentapi -> session -> engine -> tool pipeline/approval -> tools, then
// asserts persistence and both broker and HTTP replay.
func TestCrossLayerCompleteTurn(t *testing.T) {
	ctx := context.Background()
	store := newMemStore()

	tool := &layerEchoTool{}
	llm := &layerLLM{}

	var approvalMu sync.Mutex
	var approvalRequests []approval.ApprovalRequest
	approvalBroker := approval.FuncBroker(func(_ context.Context, req approval.ApprovalRequest) (approval.ApprovalResponse, error) {
		approvalMu.Lock()
		approvalRequests = append(approvalRequests, req)
		approvalMu.Unlock()
		return approval.ApprovalResponse{Decision: approval.ActionAllow, Scope: approval.ScopeOnce}, nil
	})
	toolPipeline := pipeline.New(pipeline.Config{
		Authorizer: pipeline.BrokerAuthorizer{Broker: approvalBroker, Timeout: 2 * time.Second},
		Limits:     pipeline.Limits{DefaultTimeout: 2 * time.Second},
	})

	cfg := types.NewAgentConfig()
	cfg.MaxIterations = 4
	cfg.ChunkMergeFlushInterval = -1 // deliver chunks immediately

	factory := sessionruntime.NewFactory(sessionruntime.Config{
		Open: func(_ context.Context, sc agentapi.SessionConfig) (sessionruntime.Session, error) {
			eng, err := engine.NewAgentEngine(llm, engine.Options{
				Tools:        []types.Tool{tool},
				Config:       cfg,
				ToolPipeline: toolPipeline,
				SessionID:    sc.Conversation.ID,
			})
			if err != nil {
				return nil, err
			}
			sess := session.NewSession(session.SessionOptions{
				ID:     sc.Conversation.ID,
				Agent:  eng,
				Config: session.DefaultConfig(),
			})
			sess.Start()
			return sess, nil
		},
	})

	manager, err := agentapi.NewManager(agentapi.Options{Store: store, Runtime: factory})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer manager.Close(context.Background())

	authorize := agentapi.AuthorizerFunc(func(context.Context, *http.Request) (string, error) {
		return "u1", nil
	})
	handler, err := agentapi.New(agentapi.Options{
		Store:     store,
		Runtime:   factory,
		WSHost:    manager,
		Authorize: authorize,
	})
	if err != nil {
		t.Fatalf("New handler: %v", err)
	}
	defer handler.Close(context.Background())

	// --- send: create the conversation through the HTTP route ---------------
	srv := httptest.NewServer(handler)
	defer srv.Close()

	resp, err := http.Post(srv.URL+"/conversations", "application/json", strings.NewReader(`{"title":"integration"}`))
	if err != nil {
		t.Fatalf("POST /conversations: %v", err)
	}
	var created struct {
		Code int                   `json:"code"`
		Data agentapi.Conversation `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		_ = resp.Body.Close()
		t.Fatalf("decode conversation: %v", err)
	}
	_ = resp.Body.Close()
	if created.Code != 0 || created.Data.ID == "" {
		t.Fatalf("create conversation = %+v", created)
	}
	convID := created.Data.ID

	// Subscribe before sending so no frame is missed.
	frames, unsubscribe, err := manager.Subscribe(ctx, "u1", convID)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	defer unsubscribe()

	ack, err := manager.SendMessage(ctx, "u1", convID, &sessionproto.MessageSendData{
		ClientMsgID: "client-1",
		ConvID:      convID,
		Parts: []sessionproto.AgentMessagePart{{
			Idx:     0,
			Type:    sessionproto.AgentPartTypeText,
			Content: "hello",
		}},
	})
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	if ack.Seq <= 0 || ack.MessageID == "" {
		t.Fatalf("ack = %+v, want a persisted user message", ack)
	}

	// --- observe: tool call + finalize --------------------------------------
	var sawToolCall bool
	var final sessionproto.MessageFinalizeData
	deadline := time.After(10 * time.Second)
waitLoop:
	for {
		select {
		case env, ok := <-frames:
			if !ok {
				t.Fatal("broker channel closed before the turn finalized")
			}
			switch env.Type {
			case sessionproto.AgentEventToolCall:
				sawToolCall = true
			case sessionproto.AgentEventMessageFinalize:
				if err := json.Unmarshal(env.Data, &final); err != nil {
					t.Fatalf("decode finalize: %v", err)
				}
				break waitLoop
			}
		case <-deadline:
			t.Fatal("turn did not finalize within 10s")
		}
	}
	if !sawToolCall {
		t.Fatal("no tool_call frame observed")
	}
	if final.State != sessionproto.AgentMessageStateFinal {
		t.Fatalf("final state = %q, want %q", final.State, sessionproto.AgentMessageStateFinal)
	}

	// The final parts must carry both the tool call and the answer text.
	var text strings.Builder
	sawCompletedTool := false
	for _, part := range final.Parts {
		switch part.Type {
		case sessionproto.AgentPartTypeText:
			text.WriteString(part.Content)
		case sessionproto.AgentPartTypeToolCall:
			if part.Content == "echo" && part.Status != nil && *part.Status == sessionproto.AgentToolStateCompleted {
				sawCompletedTool = true
			}
			if part.Result != nil && strings.Contains(*part.Result, "echo: hello") {
				sawCompletedTool = true
			}
		}
	}
	if !strings.Contains(text.String(), "final: echo:hello") {
		t.Fatalf("final text = %q, want the model answer", text.String())
	}
	if !sawCompletedTool {
		t.Fatalf("final parts = %+v, want a completed echo tool call", final.Parts)
	}

	// --- approval + tool execution ------------------------------------------
	if got := tool.calls.Load(); got != 1 {
		t.Fatalf("tool executions = %d, want 1", got)
	}
	if got := llm.calls.Load(); got != 2 {
		t.Fatalf("model calls = %d, want 2 (tool round + final answer)", got)
	}
	approvalMu.Lock()
	reqs := append([]approval.ApprovalRequest(nil), approvalRequests...)
	approvalMu.Unlock()
	if len(reqs) != 1 {
		t.Fatalf("approval requests = %d, want 1", len(reqs))
	}
	if reqs[0].ToolName != "echo" || reqs[0].Args["text"] != "hello" {
		t.Fatalf("approval request = %+v, want echo/hello", reqs[0])
	}

	// --- persistence ---------------------------------------------------------
	userRow, err := store.GetByClientMsgID(ctx, convID, "client-1")
	if err != nil {
		t.Fatalf("user row: %v", err)
	}
	if userRow.Content != "hello" || userRow.Seq != ack.Seq {
		t.Fatalf("user row = %+v", userRow)
	}
	assistantRow, err := store.GetByID(ctx, convID, final.MessageID)
	if err != nil {
		t.Fatalf("assistant row: %v", err)
	}
	if assistantRow.State != sessionproto.AgentMessageStateFinal {
		t.Fatalf("assistant state = %q, want final", assistantRow.State)
	}
	if !strings.Contains(assistantRow.Content, "final: echo:hello") {
		t.Fatalf("assistant content = %q", assistantRow.Content)
	}
	if !strings.Contains(assistantRow.Parts, "echo") {
		t.Fatalf("assistant parts = %q, want the tool call", assistantRow.Parts)
	}

	// --- reconnect/replay: a fresh broker subscriber ------------------------
	replay, unsubscribeReplay, err := manager.Subscribe(ctx, "u1", convID)
	if err != nil {
		t.Fatalf("re-subscribe: %v", err)
	}
	defer unsubscribeReplay()

	replayDeadline := time.After(2 * time.Second)
	replayedFinalize := false
	for !replayedFinalize {
		select {
		case env, ok := <-replay:
			if !ok {
				t.Fatal("replay channel closed before the finalize frame")
			}
			if env.Type == sessionproto.AgentEventMessageFinalize {
				replayedFinalize = true
			}
		case <-replayDeadline:
			t.Fatal("reconnect replay did not include message.finalize")
		}
	}

	// --- reconnect/replay: HTTP history after a full restart ----------------
	manager.Close(ctx)
	restarted, err := agentapi.New(agentapi.Options{Store: store, Authorize: authorize})
	if err != nil {
		t.Fatalf("restart handler: %v", err)
	}
	defer restarted.Close(ctx)

	rec := httptest.NewRecorder()
	restarted.ServeHTTP(rec, httptest.NewRequest(http.MethodGet,
		"/conversations/"+convID+"/messages?since_seq=0&limit=100", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("messages status = %d body=%s", rec.Code, rec.Body.String())
	}
	var page struct {
		Code int                  `json:"code"`
		Data agentapi.MessagePage `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode messages: %v", err)
	}
	if len(page.Data.Messages) < 2 {
		t.Fatalf("messages = %+v, want user + assistant", page.Data.Messages)
	}
	last := page.Data.Messages[len(page.Data.Messages)-1]
	if last.State != sessionproto.AgentMessageStateFinal || last.Role != "assistant" {
		t.Fatalf("last message = %+v, want a final assistant message", last)
	}
	var replayedParts []sessionproto.AgentMessagePart
	if err := json.Unmarshal([]byte(last.Parts), &replayedParts); err != nil {
		t.Fatalf("decode replayed parts: %v", err)
	}
	var replayed strings.Builder
	for _, part := range replayedParts {
		if part.Type == sessionproto.AgentPartTypeText {
			replayed.WriteString(part.Content)
		}
	}
	if !strings.Contains(replayed.String(), "final: echo:hello") {
		t.Fatalf("replayed parts = %+v", replayedParts)
	}
}
