package factory

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/hooks"
	agentskills "github.com/xichan96/cortex/agent/skills"
	"github.com/xichan96/cortex/agent/types"
	agentutils "github.com/xichan96/cortex/agent/utils"
	"github.com/xichan96/cortex/session"
	sessionAgent "github.com/xichan96/cortex/session/agent"
	"github.com/xichan96/cortex/session/statedir"
)

func TestParseShellCommand(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"", nil},
		{"single", []string{"single"}},
		{"a  b   c", []string{"a", "b", "c"}},
		{`sh -c "echo hello world"`, []string{"sh", "-c", "echo hello world"}},
		{`sh -c 'echo hi'`, []string{"sh", "-c", "echo hi"}},
		{`a "b c" d`, []string{"a", "b c", "d"}},
	}
	for _, tc := range cases {
		got := parseShellCommand(tc.in)
		if len(got) != len(tc.want) {
			t.Fatalf("parseShellCommand(%q) = %v, want %v", tc.in, got, tc.want)
		}
		for i := range tc.want {
			if got[i] != tc.want[i] {
				t.Fatalf("parseShellCommand(%q) = %v, want %v", tc.in, got, tc.want)
			}
		}
	}
}

type fakeTypesMemory struct {
	msgs []types.Message
}

func (f *fakeTypesMemory) LoadMemoryVariables(context.Context) (map[string]interface{}, error) {
	return nil, nil
}
func (f *fakeTypesMemory) SaveContext(context.Context, map[string]interface{}, map[string]interface{}) error {
	return nil
}
func (f *fakeTypesMemory) Clear(context.Context) error { return nil }
func (f *fakeTypesMemory) GetChatHistory(context.Context) ([]types.Message, error) {
	return f.msgs, nil
}
func (f *fakeTypesMemory) CompressMemory(context.Context, types.LLMProvider, int) error { return nil }

type ctxCaptureTool struct {
	mu  sync.Mutex
	ctx context.Context
}

func (c *ctxCaptureTool) Name() string                   { return "capture" }
func (c *ctxCaptureTool) Description() string            { return "captures ctx" }
func (c *ctxCaptureTool) Schema() map[string]interface{} { return nil }
func (c *ctxCaptureTool) Metadata() types.ToolMetadata   { return types.ToolMetadata{} }
func (c *ctxCaptureTool) Execute(ctx context.Context, _ map[string]interface{}) (interface{}, error) {
	c.mu.Lock()
	c.ctx = ctx
	c.mu.Unlock()
	return "ok", nil
}

func TestDelegateParentMemoryTool(t *testing.T) {
	inner := &ctxCaptureTool{}
	mem := &fakeTypesMemory{}

	// No memory getter: the context is untouched.
	tool := newDelegateParentMemoryTool(inner, "s", nil)
	if tool.Name() != "capture" || tool.Description() != "captures ctx" ||
		tool.Schema() != nil || tool.Metadata().ToolType != "" {
		t.Fatal("delegate wrapper metadata wrong")
	}
	if _, err := tool.Execute(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if sessionAgent.ParentMemoryFromContext(inner.ctx) != nil {
		t.Fatal("nil getter installed parent memory")
	}

	// Getter returns nil: still untouched.
	tool = newDelegateParentMemoryTool(inner, "s", func() types.MemoryProvider { return nil })
	if _, err := tool.Execute(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if sessionAgent.ParentMemoryFromContext(inner.ctx) != nil {
		t.Fatal("nil memory installed parent memory")
	}

	// Getter returns a provider: the context carries it.
	tool = newDelegateParentMemoryTool(inner, "parent-session", func() types.MemoryProvider { return mem })
	if _, err := tool.Execute(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	pm := sessionAgent.ParentMemoryFromContext(inner.ctx)
	if pm == nil || pm.SessionID != "parent-session" || pm.Memory == nil {
		t.Fatalf("parent memory = %+v", pm)
	}
}

func TestSessionWakeSource(t *testing.T) {
	if newSessionWakeSource(nil, 10) != nil {
		t.Fatal("nil mailbox must yield a nil source")
	}
	var nilSource *sessionWakeSource
	if nilSource.Collect() != nil {
		t.Fatal("nil source Collect")
	}
	nilSource.Close()

	mb := sessionAgent.NewMailbox(0, 0)
	src := newSessionWakeSource(mb, 5)
	defer src.Close()
	if src.Wake() == nil {
		t.Fatal("Wake channel is nil")
	}
	if err := mb.Put("task-1", &sessionAgent.DelegateResult{TaskID: "task-1", Output: "the result"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-src.Wake():
	case <-time.After(time.Second):
		t.Fatal("wake signal not delivered")
	}
	payloads := src.Collect()
	if len(payloads) != 1 || payloads[0].TaskID != "task-1" || payloads[0].Text == "" {
		t.Fatalf("payloads = %+v", payloads)
	}
	if again := src.Collect(); len(again) != 0 {
		t.Fatalf("second collect = %+v", again)
	}
	_ = mb.Put("task-2", &sessionAgent.DelegateResult{TaskID: "task-2", Output: strings.Repeat("x", 100)})
	src.Collect()
	src.Close()
}

type recordingStreamSender struct {
	mu  sync.Mutex
	got []interface{}
}

func (r *recordingStreamSender) SendStreamEvent(_ string, event interface{}) {
	r.mu.Lock()
	r.got = append(r.got, event)
	r.mu.Unlock()
}

func TestToolEventSenderAdapter(t *testing.T) {
	rec := &recordingStreamSender{}
	a := &toolEventSenderAdapter{sender: rec}
	a.SendToolCall("s", "c1", "Bash", map[string]interface{}{"command": "ls"})
	a.SendToolResult("s", "c1", "Bash", "ok")
	a.SendToolError("s", "c1", "Bash", "bad")

	rec.mu.Lock()
	events := append([]interface{}(nil), rec.got...)
	rec.mu.Unlock()
	if len(events) != 3 {
		t.Fatalf("events = %d", len(events))
	}
	call, ok := events[0].(session.Event)
	if !ok || call.Type != session.EventTypeToolCall || call.ToolName != "Bash" {
		t.Fatalf("call event = %#v", events[0])
	}
	result := events[1].(session.Event)
	if result.Type != session.EventTypeToolResult || result.ToolOutput != "ok" {
		t.Fatalf("result event = %#v", events[1])
	}
	errEvent := events[2].(session.Event)
	if errEvent.Type != session.EventTypeError || errEvent.Error != "bad" {
		t.Fatalf("error event = %#v", events[2])
	}

	// Nil sender: no panic, nothing sent.
	nilAdapter := &toolEventSenderAdapter{}
	nilAdapter.SendToolCall("s", "c", "t", nil)
	nilAdapter.SendToolResult("s", "c", "t", "x")
	nilAdapter.SendToolError("s", "c", "t", "e")
}

func TestFactoryAccessors(t *testing.T) {
	f := newTestFactory(t, getTestConfig())
	if f.LoopDetector() == nil {
		t.Fatal("nil LoopDetector")
	}
	if f.Budget() == nil {
		t.Fatal("nil Budget")
	}
	if f.GetLLMProvider() == nil {
		t.Fatal("nil LLM provider")
	}
	if f.GetPlannerConfig() == nil {
		t.Fatal("nil planner config")
	}
	if f.GetSubagentManager() == nil {
		t.Fatal("nil subagent manager")
	}
	if f.GetMCPManager() != nil {
		t.Fatal("MCP manager must be nil when MCP is disabled")
	}
	if info, ok := f.GetAgent("build"); !ok || info == nil {
		t.Fatal("build agent missing")
	}
	if _, ok := f.GetAgent("no-such-agent"); ok {
		t.Fatal("unknown agent reported present")
	}
	if f.LongTermMemory() != nil {
		t.Fatal("long-term memory must be nil when disabled")
	}

	action := agentutils.LoopDetectAction{Type: "tool", Content: "repeat", Timestamp: time.Now()}
	f.RecordLoop("s", action)
	_ = f.Detect(context.Background(), "s", action)
	f.RecordTokens(context.Background(), "s", 10)
	if f.GetParentRuleset() == nil {
		t.Fatal("nil parent ruleset")
	}
	if len(f.GetTools()) == 0 {
		t.Fatal("no tools registered")
	}
}

func TestFactoryOptionsWireFields(t *testing.T) {
	cfg := getTestConfig()
	cfg.ToolPipeline.Enabled = true
	cfg.ToolPipeline.Authorizer = ToolPipelineAuthorizerApproval

	sender := &recordingStreamSender{}
	var policySeen string
	raw, err := New(cfg,
		WithStreamEventSender(sender),
		WithApprovalSender(nil),
		WithCommandPolicy(nil),
		WithHooks(&hooks.HooksFunc{}),
		WithMemoryProvider(nil),
		WithUIBridge(nil),
		WithSessionTools(func(string) []types.Tool { return nil }),
		WithSessionSystemPrompt(func(string) (string, bool) { return "", false }),
		WithSessionSkillFilter(nil),
		WithSkillObserver(nil),
		WithSessionToolPolicy(func(sid string) *SessionToolPolicy {
			policySeen = sid
			return &SessionToolPolicy{Allowed: []string{"Read"}}
		}),
		WithSessionToolSchema(nil),
	)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	f := raw.(*sessionFactory)
	t.Cleanup(func() {
		f.CloseAll()
		_ = f.Shutdown(context.Background())
	})

	if f.streamSender != sender || f.hooks == nil {
		t.Fatal("stream sender / hooks not wired")
	}
	if f.sessionToolsProvider == nil || f.sessionSystemPrompt == nil || f.sessionToolPolicy == nil {
		t.Fatal("providers not wired")
	}
	if f.approvalAuthorizer == nil || f.approvalAuthorizer.broker != f.storeBroker {
		t.Fatal("nil UI bridge must restore the store broker")
	}
	if policy := f.resolveSessionToolPolicy("sess-x"); policy == nil || policySeen != "sess-x" {
		t.Fatalf("policy = %+v (seen %q)", policy, policySeen)
	}
	if prompt, ok := f.resolveSessionSystemPrompt("s"); ok || prompt != "" {
		t.Fatalf("system prompt = %q/%v", prompt, ok)
	}
}

func TestNilFactoryResolutionHelpers(t *testing.T) {
	var f *sessionFactory
	if f.resolveSessionToolPolicy("s") != nil {
		t.Fatal("nil factory policy")
	}
	if _, ok := f.resolveSessionSystemPrompt("s"); ok {
		t.Fatal("nil factory prompt")
	}
	if !f.skillVisibleToSession("s", nil) {
		t.Fatal("nil factory must treat skills as visible")
	}
	if f.advertisableSkillsForSession("s") != nil {
		t.Fatal("nil factory skills")
	}
	if f.applySessionToolSchema("s", nil) != nil {
		t.Fatal("nil factory schema wrapper")
	}

	var p *SessionToolPolicy
	if p.ruleset() != nil {
		t.Fatal("nil policy ruleset")
	}
	if got := (&SessionToolPolicy{Denied: []string{"x"}}).ruleset(); got == nil {
		t.Fatal("denied policy ruleset nil")
	}

	f2 := &sessionFactory{}
	if !f2.skillVisibleToSession("", nil) {
		t.Fatal("empty session must be visible")
	}
	f2.sessionSkillFilter = func(string, *agentskills.Entry) bool { return false }
	if f2.skillVisibleToSession("s", nil) {
		t.Fatal("filter must hide")
	}
}

func TestSessionSchemaTool(t *testing.T) {
	cfg := getTestConfig()
	raw, err := New(cfg, WithSessionToolSchema(func(sessionID, toolName string, schema map[string]any) map[string]any {
		if toolName == "aug" {
			return map[string]any{"type": "augmented", "session": sessionID}
		}
		return nil
	}))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	f := raw.(*sessionFactory)
	t.Cleanup(func() {
		f.CloseAll()
		_ = f.Shutdown(context.Background())
	})

	inner := &countingPipeTool{name: "aug"}
	wrapped := f.applySessionToolSchema("s1", inner)
	if wrapped.Name() != "aug" || wrapped.Description() != inner.Description() {
		t.Fatalf("wrapper identity = %+v", wrapped)
	}
	if wrapped.Schema()["type"] != "augmented" || wrapped.Schema()["session"] != "s1" {
		t.Fatalf("schema = %+v", wrapped.Schema())
	}
	out, err := wrapped.Execute(context.Background(), nil)
	if err != nil || out != "executed" {
		t.Fatalf("wrapper execute = %v, %v", out, err)
	}
	if wrapped.Metadata().ToolType != "" {
		t.Fatal("metadata not passed through")
	}

	plain := f.applySessionToolSchema("s1", &countingPipeTool{name: "plain"})
	if plain.Schema()["type"] == "augmented" {
		t.Fatal("nil provider result must keep the inner schema")
	}
	if got := f.applySessionToolSchema("s1", nil); got != nil {
		t.Fatal("nil tool must stay nil")
	}
}

func TestTypesMessageHelpers(t *testing.T) {
	// isPart is a closed-interface marker; exercise every implementation.
	var parts []Part = []Part{
		TextPart{}, ReasoningPart{}, ToolInvocationPart{}, SourceURLPart{},
		FilePart{}, StepStartPart{},
	}
	for _, p := range parts {
		p.isPart()
	}

	m := NewMessage("id", RoleUser, "sess")
	if m.ID != "id" || m.Role != RoleUser || m.Metadata.SessionID != "sess" || m.Metadata.Time.Created == 0 {
		t.Fatalf("message = %+v", m)
	}
	m.AddText("hello")
	m.AddReasoning("thinking")
	m.AddToolCall("c1", "Bash", map[string]interface{}{"x": 1})
	m.AddToolResult("c1", "Bash", "done")
	m.Complete()
	if m.Metadata.Time.Completed == 0 {
		t.Fatal("Complete did not stamp the message")
	}
	if got := m.GetText(); got != "hello" {
		t.Fatalf("GetText = %q", got)
	}
	if got := m.GetReasoning(); got != "thinking" {
		t.Fatalf("GetReasoning = %q", got)
	}
	if calls := m.GetToolCalls(); len(calls) != 1 || calls[0].ToolCallID != "c1" {
		t.Fatalf("GetToolCalls = %+v", calls)
	}
	if results := m.GetToolResults(); len(results) != 1 || results[0].Result != "done" {
		t.Fatalf("GetToolResults = %+v", results)
	}

	// Complete on a message without metadata is a no-op.
	m2 := &Message{}
	m2.Complete()
}

func TestDefaultTraceDir(t *testing.T) {
	if got := defaultTraceDir(nil); got != statedir.TracesDir {
		t.Fatalf("nil cfg = %q", got)
	}
	if got := defaultTraceDir(&Config{}); got != statedir.TracesDir {
		t.Fatalf("zero cfg = %q", got)
	}
	custom := filepath.Join(t.TempDir(), "mem")
	if got := defaultTraceDir(&Config{Memory: MemoryConfig{PersistDirectory: custom}}); got != filepath.Join(custom, "traces") {
		t.Fatalf("custom = %q", got)
	}
	if got := defaultTraceDir(&Config{Memory: MemoryConfig{PersistDirectory: statedir.SessionsDir}}); got != statedir.TracesDir {
		t.Fatalf("sessions dir = %q", got)
	}
}

func TestLifecycleSessionAccessors(t *testing.T) {
	f := newTestFactory(t, getTestConfig())
	if f.GetSession("missing") != nil {
		t.Fatal("unknown session returned")
	}
	if f.sessionMailbox("missing") != nil {
		t.Fatal("unknown mailbox returned")
	}
	f.RespondToolApproval("unknown", true)
	f.RespondToolApprovalWithReason("unknown", false, "no")
	f.CloseSession("missing") // no-op
}

func TestSessionSnapshots(t *testing.T) {
	dir := t.TempDir()
	f := newTestFactory(t, getTestConfig())
	ctx := context.Background()

	if _, err := f.SaveSessionSnapshot(ctx, "missing", dir); err == nil {
		t.Fatal("snapshot of a missing session must fail")
	}
	if err := f.RestoreSessionSnapshot(ctx, "x", filepath.Join(dir, "nope.json")); err == nil {
		t.Fatal("restore of a missing snapshot must fail")
	}

	if _, err := f.CreateSession(ctx, "snap"); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	path, err := f.SaveSessionSnapshot(ctx, "snap", dir)
	if err != nil {
		t.Fatalf("SaveSessionSnapshot: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("snapshot file missing: %v", err)
	}
	if err := f.RestoreSessionSnapshot(ctx, "other", path); err == nil {
		t.Fatal("snapshot session mismatch must fail")
	}
	if err := f.RestoreSessionSnapshot(ctx, "snap", path); err != nil {
		t.Fatalf("restore into the live session: %v", err)
	}

	// Restore into a session that no longer exists recreates it.
	f.CloseSession("snap")
	if f.GetSession("snap") != nil {
		t.Fatal("session still registered after CloseSession")
	}
	if err := f.RestoreSessionSnapshot(ctx, "snap", path); err != nil {
		t.Fatalf("restore after close: %v", err)
	}
	if f.GetSession("snap") == nil {
		t.Fatal("restore did not recreate the session")
	}
}

func TestCloseAllAndShutdownIdempotent(t *testing.T) {
	cfg := getTestConfig()
	raw, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	f := raw.(*sessionFactory)
	if _, err := f.CreateSession(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	f.CloseAll()
	f.CloseAll()
	if err := f.Shutdown(context.Background()); err != nil {
		t.Fatalf("first Shutdown: %v", err)
	}
	if err := f.Shutdown(context.Background()); err != nil {
		t.Fatalf("second Shutdown: %v", err)
	}
}

func TestSessionSkillFilterAndCatalog(t *testing.T) {
	root := t.TempDir()
	writeSkill(t, root, "alpha", "alpha body")
	cfg := getTestConfig()
	cfg.Skills = SkillsConfig{Paths: []string{root}, AutoLoad: true}
	raw, err := New(cfg, WithSessionSkillFilter(func(_ string, entry *agentskills.Entry) bool {
		return entry.Name != "alpha"
	}))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	f := raw.(*sessionFactory)
	t.Cleanup(func() {
		f.CloseAll()
		_ = f.Shutdown(context.Background())
	})
	if entries := f.advertisableSkillsForSession("s"); len(entries) != 0 {
		t.Fatalf("filtered entries = %+v", entries)
	}
	if entries := f.advertisableSkillsForSession(""); len(entries) == 0 {
		t.Fatal("empty session must not filter")
	}
	if !f.skillVisibleToSession("", nil) {
		t.Fatal("empty session not visible")
	}
}
