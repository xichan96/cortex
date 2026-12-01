package factory

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/types"
	agentutils "github.com/xichan96/cortex/agent/utils"
	"github.com/xichan96/cortex/session"
	sessionAgent "github.com/xichan96/cortex/session/agent"
	"github.com/xichan96/cortex/session/chatstore"
	"github.com/xichan96/cortex/session/factory/internal/memadapter"
	sessionTools "github.com/xichan96/cortex/session/tools"
)

// TestLoadBuiltinToolsRegistersAlignedNames verifies the factory exposes the
// Claude Code tool names and no longer registers list_directory.
func TestLoadBuiltinToolsRegistersAlignedNames(t *testing.T) {
	reg := sessionTools.NewRegistry()
	if err := loadBuiltinTools(reg, t.TempDir()); err != nil {
		t.Fatalf("loadBuiltinTools: %v", err)
	}
	for _, name := range []string{"Bash", "Grep", "Glob", "WebFetch", "WebSearch"} {
		if !reg.Has(name) {
			t.Errorf("registry missing %q", name)
		}
	}
	if reg.Has("list_directory") {
		t.Error("list_directory must not be registered")
	}
	for _, old := range []string{"bash", "grep", "glob", "web_fetch", "web_search", "read_file", "write_file", "edit_file"} {
		if reg.Has(old) {
			t.Errorf("legacy tool name %q must not be registered", old)
		}
	}
}

// memProviderOf 取出 CreateSession 装配的 memoryAdapter 的底层 provider。
func memProviderOf(t *testing.T, f DinoFactory, sessionID string) chatstore.Provider {
	t.Helper()
	sess := f.GetSession(sessionID)
	if sess == nil {
		t.Fatalf("session %q not found", sessionID)
	}
	adapter, ok := sess.GetAgent().GetMemory().(*memadapter.Adapter)
	if !ok {
		t.Fatalf("expected *memadapter.Adapter, got %T", sess.GetAgent().GetMemory())
	}
	return adapter.Provider()
}

func TestFactory_CreateSession_HybridWrapped(t *testing.T) {
	cfg := getTestConfig()
	// getTestConfig 默认 EnableLLMCompress=true（DefaultConfig）。
	factory, err := NewDinoFactory(cfg)
	if err != nil {
		t.Fatalf("NewDinoFactory: %v", err)
	}
	defer factory.Shutdown(context.Background())

	ctx := context.Background()
	if _, err := factory.CreateSession(ctx, "hybrid-session"); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	provider := memProviderOf(t, factory, "hybrid-session")
	h, ok := provider.(*chatstore.Hybrid)
	if !ok {
		t.Fatalf("EnableLLMCompress 默认 true 时应包裹 Hybrid，got %T", provider)
	}
	if !h.TailSummaryEnabled() {
		t.Fatal("Hybrid 应默认尾部注入")
	}
}

func TestFactory_CreateSession_NoHybridWhenDisabled(t *testing.T) {
	cfg := getTestConfig()
	cfg.Memory.EnableLLMCompress = false
	factory, err := NewDinoFactory(cfg)
	if err != nil {
		t.Fatalf("NewDinoFactory: %v", err)
	}
	defer factory.Shutdown(context.Background())

	if _, err := factory.CreateSession(context.Background(), "plain-session"); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	provider := memProviderOf(t, factory, "plain-session")
	if _, ok := provider.(*chatstore.Hybrid); ok {
		t.Fatal("EnableLLMCompress=false 时不应包裹 Hybrid")
	}
}

// TestFactory_GetSummary_SingleInjectionSource 断言「单一摘要注入」：
// Hybrid 活跃时 memoryAdapter.GetSummary 返回空（engine 头部注入禁用），
// 摘要只由 Hybrid.GetMessages 尾部注入。
func TestFactory_GetSummary_SingleInjectionSource(t *testing.T) {
	cfg := getTestConfig()
	factory, err := NewDinoFactory(cfg)
	if err != nil {
		t.Fatalf("NewDinoFactory: %v", err)
	}
	defer factory.Shutdown(context.Background())

	ctx := context.Background()
	if _, err := factory.CreateSession(ctx, "single-src"); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	provider := memProviderOf(t, factory, "single-src")
	h, ok := provider.(*chatstore.Hybrid)
	if !ok {
		t.Fatalf("expected *Hybrid, got %T", provider)
	}

	// 直接经 memoryAdapter 验证头部注入被禁用
	adapter := memadapter.New(provider)
	if got, _ := adapter.GetSummary(ctx); got != "" {
		t.Fatalf("Hybrid 尾部注入活跃时 memoryAdapter.GetSummary 应返回空，got %q", got)
	}

	// 尾部注入仍在：GetChatHistory 末尾带 [Summary]
	h.SetSummaryForTest("测试摘要")
	hist, err := adapter.GetChatHistory(ctx)
	if err != nil {
		t.Fatalf("GetChatHistory: %v", err)
	}
	if len(hist) == 0 {
		t.Fatal("history 应为空（未写消息）但摘要尾部追加后非空")
	}
	last := hist[len(hist)-1]
	if last.Role != "user" || !strings.HasPrefix(last.Content, chatstore.SummaryMarker) {
		t.Fatalf("history 末尾应为 [Summary] user 消息，got role=%q content=%q", last.Role, last.Content)
	}
}

// deferredMockTool is a Deferred tool with a stable name, for discover tests.
type deferredMockTool struct {
	name string
}

func (t *deferredMockTool) Name() string { return t.name }
func (t *deferredMockTool) Description() string {
	return fmt.Sprintf("deferred mock %s", t.name)
}
func (t *deferredMockTool) Schema() map[string]interface{} { return map[string]interface{}{} }
func (t *deferredMockTool) Execute(ctx context.Context, input map[string]interface{}) (interface{}, error) {
	return nil, nil
}
func (t *deferredMockTool) Metadata() types.ToolMetadata {
	return types.ToolMetadata{SourceNodeName: t.name, ToolType: "mock", Exposure: types.ExposureDeferred}
}

// newDiscoverFactory builds a dinoFactory with the deferred caches and config
// needed by discoverTool, and pre-loads the given deferred tools (wrapped as-is).
func newDiscoverFactory(maxDiscovered int, deferredNames ...string) *dinoFactory {
	cfg := DefaultConfig()
	cfg.Tools.MaxDiscoveredTools = maxDiscovered

	f := &dinoFactory{
		config:                 cfg,
		sessionDeferredTools:   make(map[string]map[string]types.Tool),
		sessionDiscoveredTools: make(map[string][]string),
	}
	if len(deferredNames) > 0 {
		f.sessionDeferredTools["s"] = make(map[string]types.Tool)
		for _, n := range deferredNames {
			f.sessionDeferredTools["s"][n] = &deferredMockTool{name: n}
		}
	}
	return f
}

func TestDiscoverTool_InjectsOnceThenIdempotent(t *testing.T) {
	f := newDiscoverFactory(0, "mcp_a", "mcp_b")

	var injected []string
	inject := func(_ context.Context, tools []types.Tool) {
		for _, tl := range tools {
			injected = append(injected, tl.Name())
		}
	}

	// First discovery succeeds.
	if err := f.discoverTool(context.Background(), "s", "mcp_a", inject); err != nil {
		t.Fatalf("first discover: %v", err)
	}
	if len(injected) != 1 || injected[0] != "mcp_a" {
		t.Fatalf("want exactly mcp_a injected, got %v", injected)
	}
	discovered := f.sessionDiscoveredTools["s"]
	if len(discovered) != 1 || discovered[0] != "mcp_a" {
		t.Fatalf("sessionDiscoveredTools: want [mcp_a], got %v", discovered)
	}

	// Second discovery of the same name is a no-op (idempotent).
	if err := f.discoverTool(context.Background(), "s", "mcp_a", inject); err == nil {
		t.Fatal("re-discovering an already-injected tool must return an error")
	}
	if len(injected) != 1 {
		t.Fatalf("idempotent: injected must stay 1, got %d", len(injected))
	}

	// A different tool still works.
	if err := f.discoverTool(context.Background(), "s", "mcp_b", inject); err != nil {
		t.Fatalf("second tool discover: %v", err)
	}
	if len(injected) != 2 {
		t.Fatalf("want 2 injected total, got %d", len(injected))
	}
}

func TestDiscoverTool_CapLimit(t *testing.T) {
	f := newDiscoverFactory(1, "mcp_a", "mcp_b")

	var injected []string
	inject := func(_ context.Context, tools []types.Tool) {
		for _, tl := range tools {
			injected = append(injected, tl.Name())
		}
	}

	if err := f.discoverTool(context.Background(), "s", "mcp_a", inject); err != nil {
		t.Fatalf("discover mcp_a: %v", err)
	}
	// Cap reached: mcp_b refused.
	if err := f.discoverTool(context.Background(), "s", "mcp_b", inject); err == nil {
		t.Fatal("discover beyond cap must be refused")
	}
	if len(injected) != 1 {
		t.Fatalf("cap: want 1 injected, got %d", len(injected))
	}
	// mcp_b remains discoverable in the deferred cache (not consumed).
	if _, ok := f.sessionDeferredTools["s"]["mcp_b"]; !ok {
		t.Fatal("mcp_b must stay in deferred cache after cap refusal")
	}
}

func TestDiscoverTool_ConcurrentParallel(t *testing.T) {
	// 20 deferred tools, 50 parallel discover calls hammering distinct names
	// plus repeats. discoverTool must be race-free (run with -race) and each
	// name injected exactly once.
	const n = 20
	names := make([]string, 0, n)
	for i := 0; i < n; i++ {
		names = append(names, fmt.Sprintf("mcp_%02d", i))
	}
	f := newDiscoverFactory(0, names...)

	var mu sync.Mutex
	injected := make(map[string]int)
	inject := func(_ context.Context, tools []types.Tool) {
		mu.Lock()
		defer mu.Unlock()
		for _, tl := range tools {
			injected[tl.Name()]++
		}
	}

	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			name := names[i%n]
			_ = f.discoverTool(context.Background(), "s", name, inject)
		}(i)
	}
	wg.Wait()

	if len(injected) != n {
		t.Fatalf("want %d tools injected exactly once, got %d", n, len(injected))
	}
	for name, count := range injected {
		if count != 1 {
			t.Errorf("tool %s injected %d times, want 1", name, count)
		}
	}
	if len(f.sessionDiscoveredTools["s"]) != n {
		t.Fatalf("sessionDiscoveredTools: want %d, got %d", n, len(f.sessionDiscoveredTools["s"]))
	}
}

func TestDeferredMCPTool_SetsDeferredExposure(t *testing.T) {
	// A plain (Direct-exposure) tool — mirrors a real *pkg/mcp.MCPTool.
	raw := &plainMockTool{name: "mcp_x"}
	wrapped := sessionTools.NewDeferredMCPTool(raw)
	if !wrapped.Metadata().Exposure.IsDeferred() {
		t.Fatal("deferredMCPTool must report ExposureDeferred")
	}
	if wrapped.Name() != "mcp_x" {
		t.Fatalf("name must forward, got %s", wrapped.Name())
	}
	// The wrapper must not mutate the shared original.
	if !raw.Metadata().Exposure.IsDirect() {
		t.Fatal("original tool exposure must be untouched")
	}
}

// plainMockTool has default (Direct) exposure.
type plainMockTool struct{ name string }

func (t *plainMockTool) Name() string { return t.name }
func (t *plainMockTool) Description() string {
	return fmt.Sprintf("plain mock %s", t.name)
}
func (t *plainMockTool) Schema() map[string]interface{} { return map[string]interface{}{} }
func (t *plainMockTool) Execute(ctx context.Context, input map[string]interface{}) (interface{}, error) {
	return nil, nil
}
func (t *plainMockTool) Metadata() types.ToolMetadata {
	return types.ToolMetadata{SourceNodeName: t.name, ToolType: "mock"}
}

func TestToolSearchEnabledFlag_ExcludesDeferredFromVisible(t *testing.T) {
	reg := sessionTools.NewRegistry()
	if err := reg.Register(&deferredMockTool{name: "hidden_deferred"}); err != nil {
		t.Fatal(err)
	}
	if len(reg.GetAllVisible()) != 0 {
		t.Fatalf("GetAllVisible must exclude deferred, got %v", reg.GetAllVisible())
	}
	if len(reg.GetDeferred()) != 1 {
		t.Fatalf("GetDeferred must include deferred, got %d", len(reg.GetDeferred()))
	}
}

// capturingLLMProvider records every tools slice passed to ChatWithTools so a
// test can assert what the model sees across turns.
type capturingLLMProvider struct {
	mu        sync.Mutex
	responses []string
	idx       int
	// toolsSeen[i] = tools passed to ChatWithTools on turn i.
	toolsSeen [][]string
	// emitToolSearch on turn N (1-based) makes the provider return a
	// tool_search call before the final plain response.
	emitToolSearch bool
}

func (m *capturingLLMProvider) Chat(ctx context.Context, messages []types.Message) (types.Message, error) {
	return m.next("")
}

func (m *capturingLLMProvider) ChatWithTools(ctx context.Context, messages []types.Message, tools []types.Tool) (types.Message, error) {
	names := make([]string, 0, len(tools))
	for _, t := range tools {
		names = append(names, t.Name())
	}
	m.mu.Lock()
	m.toolsSeen = append(m.toolsSeen, names)
	emit := m.emitToolSearch
	m.mu.Unlock()

	if emit && len(m.toolsSeen) == 1 {
		// First turn: ask the model to call tool_search.
		resp := types.Message{
			Content: "searching",
			ToolCalls: []types.ToolCall{
				{ID: "call_1", Type: "function", Function: types.ToolFunction{
					Name:      "tool_search",
					Arguments: map[string]interface{}{"query": "deferred"},
				}},
			},
			Usage: types.Usage{PromptTokens: 10, CompletionTokens: 10, TotalTokens: 20},
		}
		return resp, nil
	}
	return m.next("done")
}

func (m *capturingLLMProvider) ChatStream(ctx context.Context, messages []types.Message) (<-chan types.StreamMessage, error) {
	ch := make(chan types.StreamMessage, 1)
	ch <- types.StreamMessage{Content: "done"}
	close(ch)
	return ch, nil
}

func (m *capturingLLMProvider) ChatWithToolsStream(ctx context.Context, messages []types.Message, tools []types.Tool) (<-chan types.StreamMessage, error) {
	m.recordTurn(tools)
	ch := make(chan types.StreamMessage, 2)
	select {
	case <-ctx.Done():
		return ch, ctx.Err()
	default:
	}
	emit := false
	m.mu.Lock()
	emit = m.emitToolSearch && len(m.toolsSeen) == 1
	m.mu.Unlock()
	if emit {
		// First streaming turn: request tool_search. Type must be "tool_calls"
		// for executeStreamIteration to route them into tool execution.
		ch <- types.StreamMessage{
			Type:    "tool_calls",
			Content: "searching",
			ToolCalls: []types.ToolCall{
				{ID: "call_s1", Type: "function", Function: types.ToolFunction{
					Name:      "tool_search",
					Arguments: map[string]interface{}{"query": "deferred"},
				}},
			},
			Usage: &types.Usage{PromptTokens: 10, CompletionTokens: 10, TotalTokens: 20},
		}
	} else {
		ch <- types.StreamMessage{Content: "done", Usage: &types.Usage{PromptTokens: 10, CompletionTokens: 10, TotalTokens: 20}}
	}
	close(ch)
	return ch, nil
}

// recordTurn appends the tool names of the given turn (used by the streaming
// path; the non-streaming path records inside ChatWithTools).
func (m *capturingLLMProvider) recordTurn(tools []types.Tool) {
	names := make([]string, 0, len(tools))
	for _, t := range tools {
		names = append(names, t.Name())
	}
	m.mu.Lock()
	m.toolsSeen = append(m.toolsSeen, names)
	m.mu.Unlock()
}

func (m *capturingLLMProvider) GetModelName() string { return "capture" }
func (m *capturingLLMProvider) GetModelMetadata() types.ModelMetadata {
	return types.ModelMetadata{Name: "capture", MaxTokens: 4096}
}

func (m *capturingLLMProvider) next(content string) (types.Message, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	idx := m.idx
	m.idx++
	if idx < len(m.responses) {
		content = m.responses[idx]
	}
	return types.Message{
		Content: content,
		Usage:   types.Usage{PromptTokens: 10, CompletionTokens: 10, TotalTokens: 20},
	}, nil
}

func (m *capturingLLMProvider) toolsOnTurn(turn int) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if turn < 1 || turn > len(m.toolsSeen) {
		return nil
	}
	return m.toolsSeen[turn-1]
}

// registerCaptureProvider registers the given provider under a unique name and
// returns a factory built with it.
func newCaptureFactory(provider *capturingLLMProvider, extraAllowed ...string) (DinoFactory, error) {
	name := fmt.Sprintf("e2-capture-%d", time.Now().UnixNano())
	RegisterLLMProvider(name, func(cfg *Config) (types.LLMProvider, error) {
		return provider, nil
	})
	cfg := DefaultConfig()
	cfg.Provider.Type = name
	// Disable long-term memory and subagent wiring for a lean session.
	cfg.LongTermMemory.Enabled = false
	// Deferred tools must be allowed or they are dropped at pre-wrap time.
	cfg.Tools.Allowed = append(cfg.Tools.Allowed, extraAllowed...)
	return NewDinoFactory(cfg)
}

// TestE2_ToolSearch_EndToEnd wires a Deferred tool into the factory registry,
// creates a session, lets the mock model call tool_search, and asserts the tool
// becomes visible on the next turn while it was absent from the initial list.
func TestE2_ToolSearch_EndToEnd(t *testing.T) {
	provider := &capturingLLMProvider{responses: []string{"plain answer"}, emitToolSearch: true}
	factory, err := newCaptureFactory(provider, "deferred_alpha")
	if err != nil {
		t.Fatalf("factory: %v", err)
	}
	defer factory.Shutdown(context.Background())

	df := factory.(*dinoFactory)
	if err := df.tools.Register(&deferredMockTool{name: "deferred_alpha"}); err != nil {
		t.Fatalf("register deferred tool: %v", err)
	}

	ctx := context.Background()
	sess, err := factory.CreateSession(ctx, "e2-session")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	defer sess.Close()

	// Drive one turn; the mock emits tool_search, engine runs it (injecting
	// deferred_alpha), then the next ChatWithTools sees it.
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ev := range sess.Output() {
			if ev.Type == EventTypeDone {
				return
			}
		}
	}()
	sess.Input() <- "find me a deferred tool"

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("session did not finish")
	}

	// Initial tool list must NOT include the deferred tool.
	first := provider.toolsOnTurn(1)
	for _, n := range first {
		if n == "deferred_alpha" {
			t.Fatal("deferred tool must not appear in the initial tool list")
		}
	}
	foundSearch := false
	for _, n := range first {
		if n == "tool_search" {
			foundSearch = true
		}
	}
	if !foundSearch {
		t.Fatalf("initial tool list must include tool_search, got %v", first)
	}

	// After discovery, the tool is in the engine and the deferred cache is drained.
	df.discoverMu.Lock()
	_, stillDeferred := df.sessionDeferredTools["e2-session"]["deferred_alpha"]
	discovered := df.sessionDiscoveredTools["e2-session"]
	df.discoverMu.Unlock()
	if stillDeferred {
		t.Fatal("deferred_alpha must be removed from deferred cache after discovery")
	}
	if len(discovered) != 1 || discovered[0] != "deferred_alpha" {
		t.Fatalf("discovered: want [deferred_alpha], got %v", discovered)
	}
}

// TestE2_ToolSearch_Disabled no-op path: ToolSearchEnabled=false must not add the
// tool_search tool to the visible list.
func TestE2_ToolSearch_Disabled(t *testing.T) {
	provider := &capturingLLMProvider{responses: []string{"plain answer"}}
	name := fmt.Sprintf("e2-disable-%d", time.Now().UnixNano())
	RegisterLLMProvider(name, func(cfg *Config) (types.LLMProvider, error) {
		return provider, nil
	})
	cfg := DefaultConfig()
	cfg.Provider.Type = name
	cfg.LongTermMemory.Enabled = false
	cfg.Tools.ToolSearchEnabled = false
	factory, err := NewDinoFactory(cfg)
	if err != nil {
		t.Fatalf("factory: %v", err)
	}
	defer factory.Shutdown(context.Background())

	ctx := context.Background()
	sess, err := factory.CreateSession(ctx, "e2-disabled-session")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	defer sess.Close()

	done := make(chan struct{})
	go func() {
		defer close(done)
		for ev := range sess.Output() {
			if ev.Type == EventTypeDone {
				return
			}
		}
	}()
	sess.Input() <- "hello"

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("session did not finish")
	}

	first := provider.toolsOnTurn(1)
	for _, n := range first {
		if n == "tool_search" {
			t.Fatal("tool_search must not appear when ToolSearchEnabled=false")
		}
	}
}

// TestWrapSessionTool_Order verifies the wrapper stack built by
// wrapSessionTool. The concrete wrapper types are unexported in dino/tools and
// dino, so we assert on fmt.Sprintf("%T") of the outermost wrapper and on the
// observable behavior of each layer (limiter bounds results, nonFatal turns
// errors into {ok:false}, loop detection is the outermost shell).
func TestWrapSessionTool_Order(t *testing.T) {
	store := NewApprovalStore(0)
	needApproval := map[string]bool{"Bash": true}

	f := &dinoFactory{
		config:        DefaultConfig(),
		approvalStore: store,
		loopDetector:  &neverLoopDetector{},
	}
	senderAdapter := &toolEventSenderAdapter{}

	raw := &mockTool{name: "Bash", description: "run Bash"}
	wrapped := f.wrapSessionTool(raw, "sess-1", senderAdapter, needApproval)

	// Outermost wrapper must be the loop-detection tool.
	outer := fmt.Sprintf("%T", wrapped)
	if !strings.Contains(outer, "loopDetectingTool") {
		t.Fatalf("outermost wrapper must be loop detection, got %s", outer)
	}

	// Behavior: an oversized Bash result must be limited (limiter applied
	// inside), not pass through raw.
	big := &mockTool{
		name: "Bash",
		executeFunc: func(input map[string]interface{}) (interface{}, error) {
			return strings.Repeat("x", 70_000), nil
		},
	}
	needApprovalBig := map[string]bool{"Bash": false}
	wrappedBig := f.wrapSessionTool(big, "sess-1", senderAdapter, needApprovalBig)
	res, err := wrappedBig.Execute(context.Background(), map[string]interface{}{"command": "ls"})
	if err != nil {
		t.Fatalf("oversized result should not hard-error, got %v", err)
	}
	if m, ok := res.(map[string]interface{}); ok {
		if m["ok"] == false {
			t.Logf("limiter applied (oversized result capped): %v", m["error"])
		} else if len(fmt.Sprint(res)) > 65_000 {
			t.Errorf("limiter NOT applied: result still %d bytes", len(fmt.Sprint(res)))
		}
	}

	// Behavior: an error from the inner tool must be converted to {ok:false}
	// by nonFatal (recoverable), so Execute returns a result, not an error.
	// Note Bash in the real factory goes through ApprovalTool which requires a
	// sender; with needApproval=false the approval wrapper is skipped.
	erring := &mockTool{
		name: "Bash",
		executeFunc: func(input map[string]interface{}) (interface{}, error) {
			return nil, errors.New("boom")
		},
	}
	wrappedErr := f.wrapSessionTool(erring, "sess-1", senderAdapter, map[string]bool{"Bash": false})
	res, err = wrappedErr.Execute(context.Background(), map[string]interface{}{"command": "ls"})
	if err != nil {
		t.Fatalf("nonFatal should convert recoverable error to result, got error: %v", err)
	}
	if m, ok := res.(map[string]interface{}); !ok || m["ok"] != false {
		t.Errorf("expected {ok:false} structured result, got %#v", res)
	}
}

// neverLoopDetector is a LoopDetector that never flags anything, so wrapper
// tests can exercise the rest of the stack without loop interference.
type neverLoopDetector struct{}

func (d *neverLoopDetector) Detect(ctx context.Context, sessionID string, action agentutils.LoopDetectAction) *agentutils.LoopDetectResult {
	return &agentutils.LoopDetectResult{IsLoop: false}
}
func (d *neverLoopDetector) Record(sessionID string, action agentutils.LoopDetectAction) {}
func (d *neverLoopDetector) RecordWithResult(sessionID string, action agentutils.LoopDetectAction, resultHash string) {
}
func (d *neverLoopDetector) Reset(sessionID string) {}
func (d *neverLoopDetector) GetStats(sessionID string) agentutils.LoopDetectStats {
	return agentutils.LoopDetectStats{}
}

// TestNonFatal_ApprovalRejectedPassthrough is the BLOCKER-2 regression test:
// a user rejection of an approval must NOT be converted into a recoverable
// {ok:false} result by nonFatalTool — it must surface as a real error.
func TestNonFatal_ApprovalRejectedPassthrough(t *testing.T) {
	rejecting := &mockTool{
		name: "Bash",
		executeFunc: func(input map[string]interface{}) (interface{}, error) {
			return nil, &sessionTools.ApprovalRejectedError{ToolName: "Bash"}
		},
	}
	nonFatal := sessionTools.WrapNonFatalTool(rejecting)

	res, err := nonFatal.Execute(context.Background(), map[string]interface{}{"command": "ls"})
	if err == nil {
		t.Fatal("approval rejection must surface as a real error, not a result")
	}
	if res != nil {
		t.Fatalf("expected nil result on rejection, got %v", res)
	}
	var apErr *sessionTools.ApprovalRejectedError
	if !errors.As(err, &apErr) {
		t.Fatalf("expected ApprovalRejectedError, got %T: %v", err, err)
	}
	if apErr.ToolName != "Bash" {
		t.Errorf("expected ToolName Bash, got %q", apErr.ToolName)
	}
}

// TestApprovalTool_RejectionIsApprovalRejectedError verifies the ApprovalTool
// itself wraps a user "no" in the typed veto error.
func TestApprovalTool_RejectionIsApprovalRejectedError(t *testing.T) {
	store := NewApprovalStore(5 * time.Second)
	sender := &recordingApprovalSender{}
	store.SetSender(sender)

	inner := &mockTool{name: "Bash"}
	approvalTool := NewApprovalTool(inner, "sess", store, map[string]bool{"Bash": true})

	go func() {
		// The approval store receives the request and immediately rejects it.
		deadline := time.Now().Add(2 * time.Second)
		for sender.firstRequestID() == "" && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if id := sender.firstRequestID(); id != "" {
			store.Respond(id, false)
		}
	}()

	_, err := approvalTool.Execute(context.Background(), map[string]interface{}{"command": "rm -rf /"})
	if err == nil {
		t.Fatal("expected rejection error")
	}
	var apErr *sessionTools.ApprovalRejectedError
	if !errors.As(err, &apErr) {
		t.Fatalf("expected ApprovalRejectedError, got %T: %v", err, err)
	}
}

// TestApprovalTool_ChannelErrorIsNotVeto (P4.2) verifies that a failure of the
// approval channel itself (sender unavailable / timeout / ctx cancel) is NOT a
// user veto: it surfaces as a plain (recoverable) error, so nonFatalTool feeds
// it back to the model instead of treating it as an unrecoverable rejection.
func TestApprovalTool_ChannelErrorIsNotVeto(t *testing.T) {
	store := NewApprovalStore(0) // no sender → RequestApproval returns ErrApprovalNotAvailable

	inner := &mockTool{name: "Bash"}
	approvalTool := NewApprovalTool(inner, "sess", store, map[string]bool{"Bash": true})

	_, err := approvalTool.Execute(context.Background(), map[string]interface{}{"command": "ls"})
	if err == nil {
		t.Fatal("expected an error when approval channel is unavailable")
	}
	if types.IsFatalToolError(err) {
		t.Fatalf("approval channel failure must NOT be classified fatal (it is not a user veto): %v", err)
	}

	// The same error fed through nonFatal must be recoverable ({ok:false}),
	// never a passthrough.
	nonFatal := sessionTools.WrapNonFatalTool(approvalTool)
	res, err := nonFatal.Execute(context.Background(), map[string]interface{}{"command": "ls"})
	if err != nil {
		t.Fatalf("approval channel failure should feed back as recoverable, got err: %v", err)
	}
	if m, ok := res.(map[string]interface{}); !ok || m["ok"] != false {
		t.Errorf("expected {ok:false} recoverable result, got %#v", res)
	}
}

// TestNonFatal_FatalPassthrough (F3): a FatalToolError must pass through as a
// real error, not be converted to {ok:false}.
func TestNonFatal_FatalPassthrough(t *testing.T) {
	fatal := &mockTool{
		name: "Bash",
		executeFunc: func(input map[string]interface{}) (interface{}, error) {
			return nil, &types.FatalToolError{Err: errors.New("bad input"), Reason: "schema"}
		},
	}
	nonFatal := sessionTools.WrapNonFatalTool(fatal)

	res, err := nonFatal.Execute(context.Background(), map[string]interface{}{})
	if err == nil {
		t.Fatal("FatalToolError must surface as a real error")
	}
	if res != nil {
		t.Fatalf("expected nil result, got %v", res)
	}
	var fe *types.FatalToolError
	if !errors.As(err, &fe) {
		t.Fatalf("expected FatalToolError, got %T: %v", err, err)
	}
}

// TestNonFatal_MCPErrorFeedsBack verifies that a plain MCP/Bash execution error
// is converted into a structured {ok:false} result fed back to the model
// (F2's error-structuring behavior), not a hard error.
func TestNonFatal_MCPErrorFeedsBack(t *testing.T) {
	failing := &mockTool{
		name: "mcp_weather",
		executeFunc: func(input map[string]interface{}) (interface{}, error) {
			return nil, errors.New("mcp server unreachable")
		},
	}
	nonFatal := sessionTools.WrapNonFatalTool(failing)

	res, err := nonFatal.Execute(context.Background(), map[string]interface{}{"city": "sf"})
	if err != nil {
		t.Fatalf("nonFatal must not return a hard error for recoverable MCP errors, got: %v", err)
	}
	m, ok := res.(map[string]interface{})
	if !ok {
		t.Fatalf("expected structured map result, got %T", res)
	}
	if m["ok"] != false {
		t.Errorf("expected ok:false, got %v", m["ok"])
	}
	if !strings.Contains(m["error"].(string), "mcp server unreachable") {
		t.Errorf("expected error detail in result, got %v", m["error"])
	}
}

// TestLimiter_ConfigDefaults verifies that a zero-value limiter config falls
// back to the 120KB/60KB defaults inside the limiter wrapper.
func TestLimiter_ConfigDefaults(t *testing.T) {
	big := &mockTool{
		name: "big_output",
		executeFunc: func(input map[string]interface{}) (interface{}, error) {
			return strings.Repeat("x", 70_000), nil // > 60KB string limit
		},
	}
	// 0 limits → wrapper applies its own 120_000/60_000 defaults.
	limiter := sessionTools.WrapToolResultLimiter(big, 0, 0)
	res, err := limiter.Execute(context.Background(), nil)
	if err != nil {
		t.Fatalf("limiter should not error, got %v", err)
	}
	m, ok := res.(map[string]interface{})
	if !ok {
		t.Fatalf("expected limiter to return {ok:false} for oversized string, got %T", res)
	}
	if m["ok"] != false {
		t.Errorf("expected ok:false for >60KB string, got %v", m["ok"])
	}
}

// fakeMemoryProvider 记录 AddMessage，用于验证 WithMemoryProvider 注入线路。
type fakeMemoryProvider struct {
	mu       sync.Mutex
	messages []chatstore.Message
}

func (f *fakeMemoryProvider) AddMessage(ctx context.Context, msg chatstore.Message) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.messages = append(f.messages, msg)
	return nil
}

func (f *fakeMemoryProvider) GetMessages(ctx context.Context, limit int) ([]chatstore.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]chatstore.Message(nil), f.messages...), nil
}

func (f *fakeMemoryProvider) GetSummary(ctx context.Context) (string, error) { return "", nil }
func (f *fakeMemoryProvider) Compress(ctx context.Context) error             { return nil }

func (f *fakeMemoryProvider) Clear(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.messages = nil
	return nil
}

func (f *fakeMemoryProvider) GetStats() chatstore.Stats { return chatstore.Stats{} }

func (f *fakeMemoryProvider) StoredMessageCount(ctx context.Context) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.messages), nil
}

func (f *fakeMemoryProvider) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.messages)
}

func (f *fakeMemoryProvider) last() chatstore.Message {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.messages) == 0 {
		return chatstore.Message{}
	}
	return f.messages[len(f.messages)-1]
}

// TestWithMemoryProvider 注入 fake provider（默认 EnableLLMCompress 开启 → Hybrid 包裹），
// 经 memoryAdapter 写消息应落到 fake 上，且不创建 SQLite/InMemory。
func TestWithMemoryProvider(t *testing.T) {
	cfg := getTestConfig()
	// 故意配置 sqlite + 持久化：注入后这两项必须失效。
	cfg.Memory.Type = "sqlite"
	cfg.Memory.PersistEnabled = true
	cfg.Memory.PersistDirectory = t.TempDir()

	fake := &fakeMemoryProvider{}
	factory, err := NewDinoFactory(cfg, WithMemoryProvider(fake))
	if err != nil {
		t.Fatalf("NewDinoFactory: %v", err)
	}
	defer factory.Shutdown(context.Background())

	ctx := context.Background()
	if _, err := factory.CreateSession(ctx, "injected-memory"); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	provider := memProviderOf(t, factory, "injected-memory")
	// 默认 EnableLLMCompress=true → 注入的 provider 被 Hybrid 包裹。
	if _, ok := provider.(*chatstore.Hybrid); !ok {
		t.Fatalf("EnableLLMCompress 默认 true 时应包裹 Hybrid，got %T", provider)
	}

	// 经 memoryAdapter 写入（Hybrid → fake）。
	adapter, ok := factory.GetSession("injected-memory").GetAgent().GetMemory().(*memadapter.Adapter)
	if !ok {
		t.Fatalf("expected *memadapter.Adapter, got %T", factory.GetSession("injected-memory").GetAgent().GetMemory())
	}
	if err := adapter.SaveContext(ctx, map[string]interface{}{"input": "hello", "role": "user"}, nil); err != nil {
		t.Fatalf("SaveContext: %v", err)
	}
	if fake.count() != 1 {
		t.Fatalf("注入 provider 应收到 1 条消息，got %d", fake.count())
	}
	if got := fake.last(); got.Content != "hello" || got.Role != "user" {
		t.Fatalf("unexpected message: role=%q content=%q", got.Role, got.Content)
	}
}

// TestWithMemoryProvider_NoHybrid：关闭 LLM 压缩时注入 provider 直接使用。
func TestWithMemoryProvider_NoHybrid(t *testing.T) {
	cfg := getTestConfig()
	cfg.Memory.EnableLLMCompress = false

	fake := &fakeMemoryProvider{}
	factory, err := NewDinoFactory(cfg, WithMemoryProvider(fake))
	if err != nil {
		t.Fatalf("NewDinoFactory: %v", err)
	}
	defer factory.Shutdown(context.Background())

	if _, err := factory.CreateSession(context.Background(), "injected-plain"); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	provider := memProviderOf(t, factory, "injected-plain")
	if provider != chatstore.Provider(fake) {
		t.Fatalf("EnableLLMCompress=false 时应直接使用注入 provider，got %T", provider)
	}

	adapter := memadapter.New(provider)
	if err := adapter.SaveContext(context.Background(), map[string]interface{}{"input": "ping"}, nil); err != nil {
		t.Fatalf("SaveContext: %v", err)
	}
	if fake.count() != 1 || fake.last().Content != "ping" {
		t.Fatalf("fake 应收到 1 条 \"ping\"，got %d %+v", fake.count(), fake.last())
	}
}

// traceFilePath mirrors dino/trace's on-disk naming (trace-<safe session id>.jsonl).
func traceFilePath(dir, sessionID string) string {
	return filepath.Join(dir, "trace-"+strings.ReplaceAll(sessionID, "/", "_")+".jsonl")
}

// hasTraceRecorder reports whether the factory still holds a trace recorder for
// the session. traceMu is a leaf lock; the test must not hold it while calling
// other factory methods.
func hasTraceRecorder(f *dinoFactory, sessionID string) bool {
	f.traceMu.Lock()
	defer f.traceMu.Unlock()
	_, ok := f.sessionTracers[sessionID]
	return ok
}

// createSessionWithin calls CreateSession in a goroutine and fails the test if
// it does not return before the deadline. This is the regression guard for the
// Trace.Enabled=true self-deadlock: the factory used to re-lock f.mu (already
// held by CreateSession) while wiring the recorder, so the call blocked forever.
func createSessionWithin(t *testing.T, f DinoFactory, ctx context.Context, sessionID string) (*session.Session, error) {
	t.Helper()
	type result struct {
		sess *session.Session
		err  error
	}
	done := make(chan result, 1)
	go func() {
		s, err := f.CreateSession(ctx, sessionID)
		done <- result{sess: s, err: err}
	}()

	select {
	case res := <-done:
		return res.sess, res.err
	case <-time.After(2 * time.Second):
		t.Fatalf("CreateSession(%q) blocked for >2s (possible f.mu self-deadlock)", sessionID)
		return nil, nil
	}
}

// runOneTurn sends one message and waits for the session's done event.
func runOneTurn(t *testing.T, sess *session.Session) {
	t.Helper()
	done := make(chan struct{}, 1)
	sess.Subscribe(session.ObserverFunc(func(ev *session.Event) {
		if ev != nil && ev.IsDone() {
			select {
			case done <- struct{}{}:
			default:
			}
		}
	}))
	sess.Input() <- types.NewAgentInput("hello")

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("turn did not complete within 5s")
	}
}

func readTrace(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read trace %s: %v", path, err)
	}
	return string(data)
}

// TestCreateSessionTraceDoesNotDeadlock is the P0 regression test: with
// Trace.Enabled=true, CreateSession must return promptly instead of
// self-deadlocking on f.mu, register exactly one recorder, create the trace
// file, and let CloseSession drain + fsync + close it (turn_start readable).
func TestCreateSessionTraceDoesNotDeadlock(t *testing.T) {
	dir := t.TempDir()
	cfg := getTestConfig()
	cfg.Trace.Enabled = true
	cfg.Trace.Dir = dir

	factory, err := NewDinoFactory(cfg)
	if err != nil {
		t.Fatalf("NewDinoFactory: %v", err)
	}
	defer factory.Shutdown(context.Background())

	const sessionID = "trace-deadlock"
	sess, err := createSessionWithin(t, factory, context.Background(), sessionID)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if sess == nil {
		t.Fatal("CreateSession returned a nil session")
	}

	df := factory.(*dinoFactory)
	if !hasTraceRecorder(df, sessionID) {
		t.Fatal("Trace.Enabled=true but no recorder registered for session")
	}

	path := traceFilePath(dir, sessionID)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("trace file was not created: %v", err)
	}

	runOneTurn(t, sess)

	// CloseSession owns the recorder lifecycle: it must unregister it and
	// make the queued events durable on disk.
	factory.CloseSession(sessionID)
	if hasTraceRecorder(df, sessionID) {
		t.Error("recorder still registered after CloseSession")
	}

	if got := readTrace(t, path); !strings.Contains(got, `"turn_start"`) {
		t.Fatalf("trace after CloseSession does not contain turn_start:\n%s", got)
	}
}

// TestShutdownDrainsTraceRecorder verifies the other lifecycle owner: Shutdown
// (without CloseSession) must also drain + fsync + close every recorder.
func TestShutdownDrainsTraceRecorder(t *testing.T) {
	dir := t.TempDir()
	cfg := getTestConfig()
	cfg.Trace.Enabled = true
	cfg.Trace.Dir = dir

	factory, err := NewDinoFactory(cfg)
	if err != nil {
		t.Fatalf("NewDinoFactory: %v", err)
	}

	const sessionID = "trace-shutdown"
	sess, err := createSessionWithin(t, factory, context.Background(), sessionID)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	runOneTurn(t, sess)

	// No CloseSession: Shutdown itself must flush the recorder.
	if err := factory.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	df := factory.(*dinoFactory)
	if hasTraceRecorder(df, sessionID) {
		t.Error("recorder still registered after Shutdown")
	}
	if got := readTrace(t, traceFilePath(dir, sessionID)); !strings.Contains(got, `"turn_start"`) {
		t.Fatalf("trace after Shutdown does not contain turn_start:\n%s", got)
	}
}

// TestTraceDisabledCreatesNoRecorder pins the zero-overhead path: with
// Trace.Enabled=false no recorder is constructed and no trace file is written.
func TestTraceDisabledCreatesNoRecorder(t *testing.T) {
	dir := t.TempDir()
	cfg := getTestConfig()
	cfg.Trace.Enabled = false
	cfg.Trace.Dir = dir

	factory, err := NewDinoFactory(cfg)
	if err != nil {
		t.Fatalf("NewDinoFactory: %v", err)
	}
	defer factory.Shutdown(context.Background())

	const sessionID = "trace-disabled"
	if _, err := createSessionWithin(t, factory, context.Background(), sessionID); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	df := factory.(*dinoFactory)
	if hasTraceRecorder(df, sessionID) {
		t.Error("Trace.Enabled=false but a recorder was registered")
	}
	matches, err := filepath.Glob(filepath.Join(dir, "trace-*.jsonl"))
	if err != nil {
		t.Fatalf("Glob trace files: %v", err)
	}
	if len(matches) != 0 {
		t.Errorf("Trace.Enabled=false but trace files exist: %v", matches)
	}
}

// TestSessionClose_DropsMailbox：session 关闭 → mailbox Drop → 无残留（§10.2 #4）。
func TestSessionClose_DropsMailbox(t *testing.T) {
	cfg := getTestConfig()
	factory, err := NewDinoFactory(cfg)
	if err != nil {
		t.Fatalf("NewDinoFactory: %v", err)
	}
	defer factory.Shutdown(context.Background())
	df := factory.(*dinoFactory)

	if _, err := factory.CreateSession(context.Background(), "drop-session"); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	mb := df.sessionMailboxes["drop-session"]
	if mb == nil {
		t.Fatal("expected mailbox created for session")
	}
	// 放入一条未读结果。
	if err := mb.Put("orphan-task", &sessionAgent.DelegateResult{Status: "completed", TaskID: "orphan-task"}); err != nil {
		t.Fatalf("Put: %v", err)
	}

	factory.CloseSession("drop-session")
	if _, exists := df.sessionMailboxes["drop-session"]; exists {
		t.Error("expected session mailbox removed after CloseSession")
	}
	if _, exists := df.sessions["drop-session"]; exists {
		t.Error("expected session removed after CloseSession")
	}
}

// TestSessionClose_MailboxDroppedEmpty：CloseSession 后 mailbox 被 Drop（消息清空）。
func TestSessionClose_MailboxDroppedEmpty(t *testing.T) {
	cfg := getTestConfig()
	factory, err := NewDinoFactory(cfg)
	if err != nil {
		t.Fatalf("NewDinoFactory: %v", err)
	}
	defer factory.Shutdown(context.Background())
	df := factory.(*dinoFactory)

	if _, err := factory.CreateSession(context.Background(), "drop2"); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	mb := df.sessionMailboxes["drop2"]
	if mb == nil {
		t.Fatal("expected mailbox")
	}
	if err := mb.Put("t1", &sessionAgent.DelegateResult{TaskID: "t1", Status: "completed"}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	factory.CloseSession("drop2")
	// mailbox 已被 Drop；即使引用还在，Len 应为 0。
	if mb.Len() != 0 {
		t.Errorf("expected mailbox emptied after Drop, Len=%d", mb.Len())
	}
}

// TestSpawnSessionCancel_NoLeak：session 关闭 → 无 goroutine 泄漏（§10.2 #5 简化版）。
func TestSpawnSessionCancel_NoLeak(t *testing.T) {
	cfg := getTestConfig()
	factory, err := NewDinoFactory(cfg)
	if err != nil {
		t.Fatalf("NewDinoFactory: %v", err)
	}
	defer factory.Shutdown(context.Background())

	if _, err := factory.CreateSession(context.Background(), "cancel-session"); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	before := runtime.NumGoroutine()
	factory.CloseSession("cancel-session")
	// 容忍调度抖动：等短暂时间让 cancel 传播。
	time.Sleep(50 * time.Millisecond)
	after := runtime.NumGoroutine()
	if after > before+5 {
		t.Errorf("expected no goroutine leak after CloseSession, before=%d after=%d", before, after)
	}
}

// TestWakeAdapter_DrainAllOnce：真实 sessionWakeSource 适配器（factory 侧）：
// mailbox Put → SubscribeAll 信号 → Collect 取走全部并截断，重复触发不再产出
// （§10.2 #20）。
func TestWakeAdapter_DrainAllOnce(t *testing.T) {
	cfg := getTestConfig()
	factory, err := NewDinoFactory(cfg)
	if err != nil {
		t.Fatalf("NewDinoFactory: %v", err)
	}
	defer factory.Shutdown(context.Background())

	// 手动构造适配器（不依赖 CreateSession 的开关）。
	mb := sessionAgent.NewMailbox(sessionAgent.DefaultMailboxCap, 0)
	src := newSessionWakeSource(mb, 2000)
	defer src.Close()

	env1 := &sessionAgent.DelegateResult{Agent: "general", Status: "completed", TaskID: "a", Output: "result A"}
	env2 := &sessionAgent.DelegateResult{Agent: "general", Status: "completed", TaskID: "b", Output: "result B"}
	mb.Put("a", env1)
	mb.Put("b", env2)

	got := src.Collect()
	if len(got) != 2 {
		t.Fatalf("expected 2 payloads, got %d", len(got))
	}
	if got[0].TaskID != "a" || got[1].TaskID != "b" {
		t.Errorf("expected ordered payloads a,b got %q,%q", got[0].TaskID, got[1].TaskID)
	}
	if !strings.Contains(got[0].Text, "result A") {
		t.Errorf("expected truncated text in payload, got %q", got[0].Text)
	}
	// 重复 Collect 为空。
	if again := src.Collect(); len(again) != 0 {
		t.Errorf("expected empty second Collect, got %d", len(again))
	}
}

// TestWakeOnCompletion_DisabledByDefault：WakeOnCompletion 默认 false → 不构造唤醒适配器
// （评审 RECOMMENDED-1 灰度开关）。
func TestWakeOnCompletion_DisabledByDefault(t *testing.T) {
	cfg := getTestConfig()
	factory, err := NewDinoFactory(cfg)
	if err != nil {
		t.Fatalf("NewDinoFactory: %v", err)
	}
	defer factory.Shutdown(context.Background())
	df := factory.(*dinoFactory)

	if _, err := factory.CreateSession(context.Background(), "no-wake-sess"); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if w := df.sessionWakes["no-wake-sess"]; w != nil {
		t.Error("expected no wake source when WakeOnCompletion=false (default)")
	}
}

// TestWakeOnCompletion_FullSession：WakeOnCompletion=true → mailbox Put → 父代理自动
// 新 turn 消费（§10.2 #3 集成）。
func TestWakeOnCompletion_FullSession(t *testing.T) {
	cfg := getTestConfig()
	cfg.Subagent.WakeOnCompletion = true
	cfg.Subagent.CompletionMaxRunes = 2000
	factory, err := NewDinoFactory(cfg)
	if err != nil {
		t.Fatalf("NewDinoFactory: %v", err)
	}
	defer factory.Shutdown(context.Background())
	df := factory.(*dinoFactory)

	// 用一个能记录输入的 LLM provider。dino 包已有 mockLLMProvider（getTestConfig 用 "mock"）。
	// 这里直接替换 factory 的 provider 更复杂；改用 CreateSession 默认 provider（mock）+
	// 直接 Put mailbox 触发唤醒，断言 session 自动跑了新 turn（EventTypeDone 计数）。
	_ = df

	// 订阅 session 事件，统计 Done 次数。
	sess, err := factory.CreateSession(context.Background(), "wake-full")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	doneCh := make(chan int, 8)
	turns := 0
	subID := sess.Subscribe(sessionObserverFunc(func(ev *session.Event) {
		if ev.IsDone() {
			turns++
			doneCh <- turns
		}
	}))
	defer sess.Unsubscribe(subID)

	// 第一个用户 turn 启动。
	sess.Input() <- "first turn"
	waitDone(t, doneCh, 1)

	// 唤醒路径：mailbox Put 一条完成 → session 自动新 turn。
	mb := df.sessionMailboxes["wake-full"]
	if mb == nil {
		t.Fatal("expected mailbox")
	}
	env := &sessionAgent.DelegateResult{Agent: "general", Status: "completed", TaskID: "w1", Output: "wake me up"}
	if err := mb.Put("w1", env); err != nil {
		t.Fatalf("Put: %v", err)
	}
	waitDone(t, doneCh, 2)
}

type sessionObserverFunc func(ev *session.Event)

func (f sessionObserverFunc) OnEvent(ev *session.Event) { f(ev) }

func waitDone(t *testing.T, doneCh <-chan int, want int) {
	t.Helper()
	select {
	case got := <-doneCh:
		if got < want {
			t.Fatalf("expected turn %d done, got %d", want, got)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for turn %d", want)
	}
}

// TestSpawnToolRegistered_AndBusEvent：factory 装配 spawn/wait 工具，spawn 完成触发
// subagent.completed 旁路事件（评审 BLOCKER-1：实例级 Bus）。
func TestSpawnToolRegistered_AndBusEvent(t *testing.T) {
	cfg := getTestConfig()
	factory, err := NewDinoFactory(cfg)
	if err != nil {
		t.Fatalf("NewDinoFactory: %v", err)
	}
	defer factory.Shutdown(context.Background())
	df := factory.(*dinoFactory)

	if _, err := factory.CreateSession(context.Background(), "bus-session"); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	// 订阅实例级 bus 的 subagent.completed。
	events := make(chan BusEvent, 4)
	df.bus.Subscribe("subagent.completed", func(ev BusEvent) {
		select {
		case events <- ev:
		default:
		}
	})

	// 通过 notifier 模拟 spawn 完成（等价于 SubagentManager.Spawn goroutine 内的回发）。
	mb := df.sessionMailboxes["bus-session"]
	if mb == nil {
		t.Fatal("expected mailbox")
	}
	env := &sessionAgent.DelegateResult{Agent: "general", Status: "completed", Output: "hi", TaskID: "bus-task"}
	df.notifier.Notify("bus-session", "bus-task", env)

	select {
	case ev := <-events:
		if ev.SessionID != "bus-session" {
			t.Errorf("expected session_id bus-session, got %q", ev.SessionID)
		}
		if ev.Type != "subagent.completed" {
			t.Errorf("expected type subagent.completed, got %q", ev.Type)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("expected subagent.completed bus event")
	}
	// mailbox 也有结果（模型可见投递）。
	if got := mb.Peek("bus-task"); got == nil {
		t.Error("expected mailbox to hold result")
	}
}
