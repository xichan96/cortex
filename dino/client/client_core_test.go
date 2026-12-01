package client

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/engine"
	"github.com/xichan96/cortex/agent/pipeline"
	agentskills "github.com/xichan96/cortex/agent/skills"
	"github.com/xichan96/cortex/agent/types"
	dinoconfig "github.com/xichan96/cortex/dino/config"
	dinomem "github.com/xichan96/cortex/dino/mem"
	cortexsession "github.com/xichan96/cortex/dino/session"
)

// scriptedProvider is a fake LLMProvider. The first call may return tool_calls
// so the engine executes a tool; later calls return plain text.
type scriptedProvider struct {
	mu        sync.Mutex
	reply     string
	reasoning string
	streamErr error
	toolCalls []types.ToolCall
	calls     int
}

func (p *scriptedProvider) Chat(ctx context.Context, messages []types.Message) (types.Message, error) {
	return types.Message{Content: p.reply}, nil
}

func (p *scriptedProvider) ChatStream(ctx context.Context, messages []types.Message) (<-chan types.StreamMessage, error) {
	return p.ChatWithToolsStream(ctx, messages, nil)
}

func (p *scriptedProvider) ChatWithTools(ctx context.Context, messages []types.Message, tools []types.Tool) (types.Message, error) {
	return p.Chat(ctx, messages)
}

func (p *scriptedProvider) ChatWithToolsStream(_ context.Context, _ []types.Message, _ []types.Tool) (<-chan types.StreamMessage, error) {
	p.mu.Lock()
	p.calls++
	call := p.calls
	reply, reasoning, streamErr, toolCalls := p.reply, p.reasoning, p.streamErr, p.toolCalls
	p.mu.Unlock()

	if streamErr != nil {
		return nil, streamErr
	}
	usage := &types.Usage{PromptTokens: 2, CompletionTokens: 3, TotalTokens: 5}
	ch := make(chan types.StreamMessage, 8)
	if reasoning != "" {
		ch <- types.StreamMessage{Type: "reasoning", Reasoning: reasoning}
	}
	if call == 1 && len(toolCalls) > 0 {
		ch <- types.StreamMessage{Type: "tool_calls", ToolCalls: toolCalls}
		ch <- types.StreamMessage{Type: "end", Usage: usage}
		close(ch)
		return ch, nil
	}
	if reply != "" {
		ch <- types.StreamMessage{Type: "chunk", Content: reply, Usage: usage}
	}
	ch <- types.StreamMessage{Type: "end", Usage: usage}
	close(ch)
	return ch, nil
}

func (p *scriptedProvider) GetModelName() string { return "scripted" }
func (p *scriptedProvider) GetModelMetadata() types.ModelMetadata {
	return types.ModelMetadata{Name: "scripted"}
}

func (p *scriptedProvider) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

// echoTool is the minimal Tool needed to exercise the tool-call event path.
type echoTool struct{}

func (echoTool) Name() string                   { return "echo" }
func (echoTool) Description() string            { return "echoes input" }
func (echoTool) Schema() map[string]interface{} { return map[string]interface{}{"type": "object"} }
func (echoTool) Metadata() types.ToolMetadata   { return types.ToolMetadata{} }
func (echoTool) Execute(context.Context, map[string]interface{}) (interface{}, error) {
	return "echoed", nil
}

// fakeDinoFactory implements DinoFactory on top of real dino sessions backed by
// scriptedProvider. Only the session lifecycle methods carry behavior; the rest
// are inert stubs required by the interface.
type fakeDinoFactory struct {
	mu        sync.Mutex
	provider  *scriptedProvider
	tools     []types.Tool
	createErr error
	created   []string
	sessions  map[string]*cortexsession.Session
}

func newFakeDinoFactory(p *scriptedProvider) *fakeDinoFactory {
	return &fakeDinoFactory{provider: p, sessions: make(map[string]*cortexsession.Session)}
}

func (f *fakeDinoFactory) CreateSession(ctx context.Context, sessionID string, opts ...cortexsession.Option) (*cortexsession.Session, error) {
	if f.createErr != nil {
		return nil, f.createErr
	}
	cfg := cortexsession.DefaultConfig()
	for _, opt := range opts {
		opt(cfg)
	}
	agentCfg := types.NewAgentConfig()
	agentCfg.MaxIterations = 3
	agentCfg.MaxCompletionTokens = 128
	eng := engine.NewAgentEngine(f.provider, agentCfg)
	for _, tool := range f.tools {
		eng.AddTool(ctx, tool)
	}
	sess := cortexsession.NewSession(sessionID, eng, nil, ctx, cfg, nil, nil, cortexsession.NoWakeSource())
	sess.Start()

	f.mu.Lock()
	f.created = append(f.created, sessionID)
	f.sessions[sessionID] = sess
	f.mu.Unlock()
	return sess, nil
}

func (f *fakeDinoFactory) GetSession(sessionID string) *cortexsession.Session {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sessions[sessionID]
}

func (f *fakeDinoFactory) CloseSession(sessionID string) {
	f.mu.Lock()
	sess := f.sessions[sessionID]
	delete(f.sessions, sessionID)
	f.mu.Unlock()
	if sess != nil {
		sess.Close()
	}
}

func (f *fakeDinoFactory) CloseAll() {
	f.mu.Lock()
	sessions := f.sessions
	f.sessions = make(map[string]*cortexsession.Session)
	f.mu.Unlock()
	for _, sess := range sessions {
		sess.Close()
	}
}

func (f *fakeDinoFactory) createdCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.created)
}

func (f *fakeDinoFactory) GetTools() []types.Tool { return f.tools }
func (f *fakeDinoFactory) GetSkills() []*Skill    { return nil }
func (f *fakeDinoFactory) SkillIndex() *agentskills.Index {
	return nil
}
func (f *fakeDinoFactory) ReloadSkills(context.Context) error         { return nil }
func (f *fakeDinoFactory) SkillAllowedTools(string) ([]string, bool)  { return nil, false }
func (f *fakeDinoFactory) GrantSkillAllowedTools(string, string) bool { return false }
func (f *fakeDinoFactory) GetToolPipeline() *pipeline.Pipeline        { return nil }
func (f *fakeDinoFactory) SetApprovalScope(string) error              { return nil }
func (f *fakeDinoFactory) Shutdown(context.Context) error             { return nil }
func (f *fakeDinoFactory) GetLLMProvider() types.LLMProvider          { return f.provider }
func (f *fakeDinoFactory) LongTermMemory() *dinomem.LongTermMem       { return nil }
func (f *fakeDinoFactory) GetPlannerConfig() *dinoconfig.PlannerModeConfig {
	return nil
}
func (f *fakeDinoFactory) Budget() Budget                                     { return nil }
func (f *fakeDinoFactory) RespondToolApproval(string, bool)                   {}
func (f *fakeDinoFactory) RespondToolApprovalWithReason(string, bool, string) {}
func (f *fakeDinoFactory) SaveSessionSnapshot(context.Context, string, string) (string, error) {
	return "", nil
}
func (f *fakeDinoFactory) RestoreSessionSnapshot(context.Context, string, string) error {
	return nil
}
func (f *fakeDinoFactory) ExportSessionTranscript(context.Context, string) (string, error) {
	return "", nil
}
func (f *fakeDinoFactory) ImportSessionTranscript(context.Context, string) ([]types.Message, error) {
	return nil, nil
}

// collectUntilTerminal reads cs.Output until a done/error event or the channel
// closes. Tests never depend on the exact number of intermediate events.
func collectUntilTerminal(t *testing.T, cs *ClientSession) []*Event {
	t.Helper()
	var events []*Event
	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev, ok := <-cs.Output():
			if !ok {
				return events
			}
			events = append(events, ev)
			if ev.IsDone() || ev.IsError() {
				return events
			}
		case <-deadline:
			t.Fatalf("timed out waiting for a terminal event; got %d events", len(events))
		}
	}
}

func TestNewClientLifecycle(t *testing.T) {
	factory := newFakeDinoFactory(&scriptedProvider{reply: "ok"})
	client := NewClient(factory, WithSessionBufferSize(4), WithSessionQueueEnabled(10, 2))
	ctx := context.Background()

	cs, err := client.CreateSession(ctx, "c1")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if cs == nil || factory.createdCount() != 1 {
		t.Fatalf("session = %v created = %d", cs, factory.createdCount())
	}
	same, err := client.CreateSession(ctx, "c1")
	if err != nil || same != cs {
		t.Fatalf("second create = (%v, %v), want the cached session", same, err)
	}
	if factory.createdCount() != 1 {
		t.Fatalf("cached create must not build a new session, created = %d", factory.createdCount())
	}
	if client.GetSession("c1") != cs {
		t.Fatal("GetSession returned a different session")
	}
	if got := client.ListSessions(); len(got) != 1 || got[0] != "c1" {
		t.Fatalf("ListSessions = %v", got)
	}
	if cs.QueueSize() != 0 {
		t.Fatalf("queue size = %d", cs.QueueSize())
	}

	client.CloseSession("c1")
	if client.GetSession("c1") != nil {
		t.Fatal("session should be removed")
	}
	select {
	case <-cs.Done():
	default:
		t.Fatal("closed session Done channel must be closed")
	}
	client.CloseSession("c1") // idempotent / missing is a no-op

	if _, err := client.CreateSession(ctx, "c2"); err != nil {
		t.Fatal(err)
	}
	if _, err := client.CreateSession(ctx, "c3"); err != nil {
		t.Fatal(err)
	}
	client.CloseAll()
	if got := client.ListSessions(); len(got) != 0 {
		t.Fatalf("ListSessions after CloseAll = %v", got)
	}
}

func TestCreateSessionError(t *testing.T) {
	want := errors.New("create failed")
	factory := newFakeDinoFactory(&scriptedProvider{})
	factory.createErr = want
	client := NewClient(factory)
	if _, err := client.CreateSession(context.Background(), "c1"); !errors.Is(err, want) {
		t.Fatalf("err = %v, want %v", err, want)
	}
	if client.GetSession("c1") != nil {
		t.Fatal("failed create must not register a session")
	}
}

func TestClientSessionSendReceive(t *testing.T) {
	factory := newFakeDinoFactory(&scriptedProvider{reply: "hello from fake"})
	client := NewClient(factory)
	cs, err := client.CreateSession(context.Background(), "c1")
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseAll()

	if err := cs.Send(context.Background(), NewAgentInput("hi")); err != nil {
		t.Fatalf("Send: %v", err)
	}
	events := collectUntilTerminal(t, cs)
	var text strings.Builder
	sawDone := false
	for _, ev := range events {
		switch ev.Type {
		case EventTypeMessage:
			text.WriteString(ev.Content)
		case EventTypeDone:
			sawDone = true
		}
	}
	if !strings.Contains(text.String(), "hello from fake") {
		t.Fatalf("assistant text = %q", text.String())
	}
	if !sawDone {
		t.Fatal("missing done event")
	}
	if cs.Done() == nil || cs.Err() == nil || cs.Input() == nil || cs.Output() == nil {
		t.Fatal("channel accessors must return channels")
	}
}

func TestClientSessionSendAndWaitSuccess(t *testing.T) {
	factory := newFakeDinoFactory(&scriptedProvider{reply: "waited"})
	client := NewClient(factory)
	cs, err := client.CreateSession(context.Background(), "c1")
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseAll()

	ev, err := cs.SendAndWait(context.Background(), NewAgentInput("hi"))
	if err != nil {
		t.Fatalf("SendAndWait: %v", err)
	}
	if ev == nil || !ev.IsDone() {
		t.Fatalf("terminal event = %+v", ev)
	}
}

func TestClientSessionSendAndWaitProviderError(t *testing.T) {
	factory := newFakeDinoFactory(&scriptedProvider{streamErr: errors.New("model down")})
	client := NewClient(factory)
	cs, err := client.CreateSession(context.Background(), "c1")
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseAll()

	ev, err := cs.SendAndWait(context.Background(), NewAgentInput("hi"))
	if err == nil || !strings.Contains(err.Error(), "model down") {
		t.Fatalf("err = %v", err)
	}
	if ev == nil || !ev.IsError() || ev.Error == "" {
		t.Fatalf("event = %+v", ev)
	}
}

func TestClientSessionSendAfterClose(t *testing.T) {
	factory := newFakeDinoFactory(&scriptedProvider{reply: "x"})
	client := NewClient(factory)
	cs, err := client.CreateSession(context.Background(), "c1")
	if err != nil {
		t.Fatal(err)
	}
	cs.Close()
	cs.Close() // idempotent

	if err := cs.Send(context.Background(), NewAgentInput("hi")); err == nil || err.Error() != "session closed" {
		t.Fatalf("Send after close err = %v", err)
	}
	if _, err := cs.SendAndWait(context.Background(), NewAgentInput("hi")); err == nil || err.Error() != "session closed" {
		t.Fatalf("SendAndWait after close err = %v", err)
	}
	client.CloseAll()
}

func TestClientSessionConcurrentClose(t *testing.T) {
	factory := newFakeDinoFactory(&scriptedProvider{reply: "x"})
	client := NewClient(factory)
	cs, err := client.CreateSession(context.Background(), "c1")
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cs.Close()
			client.CloseSession("c1")
		}()
	}
	wg.Wait()
	select {
	case <-cs.Done():
	default:
		t.Fatal("Done must be closed")
	}
}

// TestClientSessionCloseDoesNotHangWithPendingInput pins the Close drain: when
// the session run loop is gone and its input buffer is full, handleInput used
// to block on a bare channel send, so Close's wg.Wait never returned.
func TestClientSessionCloseDoesNotHangWithPendingInput(t *testing.T) {
	sess := cortexsession.NewSession("pending", nil, nil, context.Background(),
		&cortexsession.Config{InputBufferSize: 1, OutputBufferSize: 1, QueueSize: 1, MaxPending: 1},
		nil, nil, cortexsession.NoWakeSource())
	// Pre-fill the session input so the next forwarded message blocks.
	sess.Input() <- NewAgentInput("blocker")

	cs := &ClientSession{
		Session:    sess,
		inputChan:  make(chan interface{}, 1),
		outputChan: make(chan *Event, 1),
		doneChan:   make(chan struct{}),
		errChan:    make(chan error, 1),
	}
	cs.wg.Add(1)
	go cs.handleInput()

	if err := cs.Send(context.Background(), NewAgentInput("pending")); err != nil {
		t.Fatalf("Send: %v", err)
	}
	// Once handleInput has consumed the message it is blocked on the full
	// session input; that is the state that used to wedge Close.
	deadline := time.Now().Add(2 * time.Second)
	for len(cs.inputChan) != 0 {
		if time.Now().After(deadline) {
			t.Fatal("handleInput did not consume the pending message")
		}
		time.Sleep(time.Millisecond)
	}
	time.Sleep(10 * time.Millisecond)

	closed := make(chan struct{})
	go func() {
		cs.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("Close hung on a blocked handleInput send")
	}
}

func TestClientSessionSendContextCancelled(t *testing.T) {
	sess := newInertSession(t, "detached")
	cs := &ClientSession{
		Session:   sess,
		inputChan: make(chan interface{}), // unbuffered, no consumer
		doneChan:  make(chan struct{}),
		errChan:   make(chan error, 1),
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := cs.Send(ctx, NewAgentInput("hi")); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}

	// SendAndWait with an already-cancelled context also surfaces it.
	cs.inputChan = make(chan interface{}, 1)
	if _, err := cs.SendAndWait(ctx, NewAgentInput("hi")); !errors.Is(err, context.Canceled) {
		t.Fatalf("SendAndWait err = %v, want context.Canceled", err)
	}
}

func TestHandlerBuilderRoutesEvents(t *testing.T) {
	factory := newFakeDinoFactory(&scriptedProvider{reply: "final", reasoning: "pondering"})
	client := NewClient(factory)
	cs, err := client.CreateSession(context.Background(), "c1")
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseAll()

	var mu sync.Mutex
	var messages, thinking, approvals []string
	dones := 0
	id := cs.Handler().
		OnMessage(func(s string) {
			mu.Lock()
			messages = append(messages, s)
			mu.Unlock()
		}).
		OnThinking(func(s string) {
			mu.Lock()
			thinking = append(thinking, s)
			mu.Unlock()
		}).
		OnApproval(func(tool string, approved bool) {
			mu.Lock()
			approvals = append(approvals, tool)
			mu.Unlock()
		}).
		OnDone(func() {
			mu.Lock()
			dones++
			mu.Unlock()
		}).
		Build()
	if id == "" {
		t.Fatal("Build must return a subscription id")
	}

	if err := cs.Send(context.Background(), NewAgentInput("hi")); err != nil {
		t.Fatal(err)
	}
	collectUntilTerminal(t, cs)
	cs.EmitApprovalRequest("req-1", "Write", "{}")

	mu.Lock()
	if len(messages) == 0 || !strings.Contains(strings.Join(messages, ""), "final") {
		t.Fatalf("messages = %v", messages)
	}
	if len(thinking) != 1 || thinking[0] != "pondering" {
		t.Fatalf("thinking = %v", thinking)
	}
	if dones == 0 {
		t.Fatal("onDone was not called")
	}
	if len(approvals) != 1 || approvals[0] != "Write" {
		t.Fatalf("approvals = %v", approvals)
	}
	mu.Unlock()

	cs.Unsubscribe(id)
	cs.EmitApprovalRequest("req-2", "Bash", "{}")
	mu.Lock()
	defer mu.Unlock()
	if len(approvals) != 1 {
		t.Fatalf("unsubscribed handler still fired: %v", approvals)
	}
}

func TestHandlerBuilderOnError(t *testing.T) {
	factory := newFakeDinoFactory(&scriptedProvider{streamErr: errors.New("kaboom")})
	client := NewClient(factory)
	cs, err := client.CreateSession(context.Background(), "c1")
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseAll()

	var gotErr string
	id := cs.Handler().OnError(func(s string) { gotErr = s }).Build()
	if err := cs.Send(context.Background(), NewAgentInput("hi")); err != nil {
		t.Fatal(err)
	}
	collectUntilTerminal(t, cs)
	if !strings.Contains(gotErr, "kaboom") {
		t.Fatalf("onError = %q", gotErr)
	}
	cs.Unsubscribe(id)
}

func TestHandlerBuilderToolCallbacks(t *testing.T) {
	provider := &scriptedProvider{
		reply: "finished",
		toolCalls: []types.ToolCall{{
			ID: "call-1", Type: "function",
			Function: types.ToolFunction{Name: "echo", Arguments: map[string]interface{}{"x": "y"}},
		}},
	}
	factory := newFakeDinoFactory(provider)
	factory.tools = []types.Tool{echoTool{}}
	client := NewClient(factory)
	cs, err := client.CreateSession(context.Background(), "c1")
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseAll()

	var mu sync.Mutex
	var toolCalls, toolResults []string
	id := cs.Handler().
		OnToolCall(func(tool string, input map[string]interface{}) {
			mu.Lock()
			toolCalls = append(toolCalls, tool)
			mu.Unlock()
		}).
		OnToolResult(func(tool string, output interface{}) {
			mu.Lock()
			toolResults = append(toolResults, tool)
			mu.Unlock()
		}).
		Build()
	if err := cs.Send(context.Background(), NewAgentInput("use the tool")); err != nil {
		t.Fatal(err)
	}
	collectUntilTerminal(t, cs)
	cs.Unsubscribe(id)

	mu.Lock()
	defer mu.Unlock()
	if len(toolCalls) == 0 || toolCalls[0] != "echo" {
		t.Fatalf("tool calls = %v", toolCalls)
	}
	if len(toolResults) == 0 || toolResults[0] != "echo" {
		t.Fatalf("tool results = %v", toolResults)
	}
}
