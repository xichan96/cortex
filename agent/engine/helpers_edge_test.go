package engine

import (
	"context"
	"encoding/json"
	stderrors "errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/hooks"
	"github.com/xichan96/cortex/agent/pipeline"
	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/agent/utils"
	pkgerrors "github.com/xichan96/cortex/pkg/errors"
	"github.com/xichan96/cortex/pkg/logger"
)

// ---- shared test doubles ------------------------------------------------

type extraTool struct {
	name       string
	schema     map[string]interface{}
	meta       types.ToolMetadata
	execute    func(context.Context, map[string]interface{}) (interface{}, error)
	schemaFunc func() map[string]interface{}
}

func (t *extraTool) Name() string { return t.name }
func (t *extraTool) Description() string {
	return "extra tool"
}
func (t *extraTool) Schema() map[string]interface{} {
	if t.schemaFunc != nil {
		return t.schemaFunc()
	}
	if t.schema != nil {
		return t.schema
	}
	return map[string]interface{}{}
}
func (t *extraTool) Execute(ctx context.Context, args map[string]interface{}) (interface{}, error) {
	if t.execute != nil {
		return t.execute(ctx, args)
	}
	return "ok", nil
}
func (t *extraTool) Metadata() types.ToolMetadata { return t.meta }

type concurrencyTool struct {
	*extraTool
	override bool
}

func (t concurrencyTool) IsConcurrencySafe(map[string]interface{}) bool { return t.override }

type extraMemory struct {
	mu           sync.Mutex
	history      []types.Message
	historyErr   error
	saveErr      error
	stored       int
	storedErr    error
	compressErr  error
	compressCall int
	summary      string
}

func (m *extraMemory) LoadMemoryVariables(context.Context) (map[string]interface{}, error) {
	return nil, nil
}
func (m *extraMemory) SaveContext(context.Context, map[string]interface{}, map[string]interface{}) error {
	return m.saveErr
}
func (m *extraMemory) Clear(context.Context) error { return nil }
func (m *extraMemory) GetChatHistory(context.Context) ([]types.Message, error) {
	return m.history, m.historyErr
}
func (m *extraMemory) CompressMemory(context.Context, types.LLMProvider, int) error {
	m.mu.Lock()
	m.compressCall++
	m.mu.Unlock()
	return m.compressErr
}
func (m *extraMemory) StoredMessageCount(context.Context) (int, error) {
	return m.stored, m.storedErr
}
func (m *extraMemory) GetSummary(context.Context) (string, error) { return m.summary, nil }
func (m *extraMemory) SetMaxHistoryMessages(int)                  {}

// plainMemory intentionally has no StoredMessageCount.
type plainMemory struct {
	history    []types.Message
	historyErr error
}

func (m *plainMemory) LoadMemoryVariables(context.Context) (map[string]interface{}, error) {
	return nil, nil
}
func (m *plainMemory) SaveContext(context.Context, map[string]interface{}, map[string]interface{}) error {
	return nil
}
func (m *plainMemory) Clear(context.Context) error { return nil }
func (m *plainMemory) GetChatHistory(context.Context) ([]types.Message, error) {
	return m.history, m.historyErr
}
func (m *plainMemory) CompressMemory(context.Context, types.LLMProvider, int) error { return nil }

type extraLimiter struct {
	waitErr error
	allowed int
}

func (l *extraLimiter) Allow(context.Context) error {
	l.allowed++
	return nil
}
func (l *extraLimiter) Wait(context.Context) error  { return l.waitErr }
func (l *extraLimiter) Stats() utils.RateLimitStats { return utils.RateLimitStats{} }

type loggingProvider struct {
	*MockLLMProvider
	mu  sync.Mutex
	log *logger.Logger
}

func (p *loggingProvider) SetLogger(l *logger.Logger) {
	p.mu.Lock()
	p.log = l
	p.mu.Unlock()
}

// ---- engine metadata ----------------------------------------------------

func TestExtraEngineMetadataHelpers(t *testing.T) {
	cfg := types.NewAgentConfig()
	cfg.SystemMessage = "base"
	cfg.SystemPromptProvider = func() string { return "suffix" }
	eng := newTestEngine(t, NewMockLLMProvider(), cfg)
	if got := eng.SystemMessage(); !strings.Contains(got, "base") || !strings.Contains(got, "suffix") {
		t.Fatalf("SystemMessage = %q", got)
	}
	if eng.getModelName() != "mock-model" {
		t.Fatalf("model name = %q", eng.getModelName())
	}

	usage := types.Usage{PromptTokens: 5}
	eng.RestoreTotalUsage(usage)
	if eng.GetTotalUsage().PromptTokens != 5 {
		t.Fatalf("usage = %+v", eng.GetTotalUsage())
	}
	eng.RestoreMemoryTurnCounter(3)
	if eng.MemoryTurnCounter() != 3 {
		t.Fatalf("turns = %d", eng.MemoryTurnCounter())
	}

	nilModel := newTestEngine(t, nil, types.NewAgentConfig())
	if nilModel.getModelName() != "" {
		t.Fatalf("nil model name = %q", nilModel.getModelName())
	}
	if _, ok := nilModel.getHooks().(hooks.NoOpHooks); !ok {
		t.Fatalf("hooks = %T", nilModel.getHooks())
	}
	if nilModel.SessionID() != "" || nilModel.ToolPipeline() != nil {
		t.Fatal("unexpected defaults")
	}
}

// ---- config helpers -----------------------------------------------------

func TestExtraStoredMessageCountAndWindows(t *testing.T) {
	eng := newTestEngine(t, NewMockLLMProvider(), types.NewAgentConfig())
	ctx := context.Background()

	mem := &extraMemory{stored: 4}
	if n, ok := eng.storedMessageCount(ctx, mem); !ok || n != 4 {
		t.Fatalf("stored = %d, %v", n, ok)
	}
	mem.storedErr = stderrors.New("count failed")
	mem.history = []types.Message{{Role: "user"}, {Role: "assistant"}}
	if n, ok := eng.storedMessageCount(ctx, mem); !ok || n != 2 {
		t.Fatalf("history fallback = %d, %v", n, ok)
	}
	mem.historyErr = stderrors.New("history failed")
	if _, ok := eng.storedMessageCount(ctx, mem); ok {
		t.Fatal("both failing should report unknown")
	}

	if got := compressKeepWindow(nil); got != 50 {
		t.Fatalf("nil window = %d", got)
	}
	if got := compressKeepWindow(&types.AgentConfig{MemoryCompressThreshold: 12}); got != 12 {
		t.Fatalf("threshold window = %d", got)
	}
	if got := compressKeepWindow(&types.AgentConfig{MaxHistoryMessages: 8}); got != 8 {
		t.Fatalf("history window = %d", got)
	}
	if eng.GetCompactionOptions() != nil || eng.getCompactionOptions() != nil {
		t.Fatal("compaction options should default nil")
	}
}

func TestExtraPropagateConfigAndMemoryWindow(t *testing.T) {
	provider := &loggingProvider{MockLLMProvider: NewMockLLMProvider()}
	mem := &extraMemory{}
	cfg := types.NewAgentConfig()
	cfg.MaxHistoryMessages = 5
	newTestEngineWith(t, provider, Options{Config: cfg, Memory: mem})
	if provider.log == nil {
		t.Fatal("logger was not propagated")
	}
}

func TestExtraExecutionAccessors(t *testing.T) {
	cfg := types.NewAgentConfig()
	cfg.MaxToolCallsPerRound = 2
	cfg.IterationDelay = -1
	cfg.MaxIterations = 3
	eng := newTestEngine(t, NewMockLLMProvider(), cfg)
	if eng.maxToolCallsPerRound() != 2 || eng.getMaxIterations() != 3 {
		t.Fatalf("accessors: %d %d", eng.maxToolCallsPerRound(), eng.getMaxIterations())
	}
	if eng.iterationDelay() != types.IterationDelay {
		t.Fatalf("delay = %v", eng.iterationDelay())
	}
	cfg.IterationDelay = 25 * time.Millisecond
	if eng.iterationDelay() != 25*time.Millisecond {
		t.Fatalf("delay = %v", eng.iterationDelay())
	}
	cfg.IterationDelay = 0
	if eng.iterationDelay() != 0 {
		t.Fatalf("delay = %v", eng.iterationDelay())
	}
}

func TestExtraEnrichContext(t *testing.T) {
	cfg := types.NewAgentConfig()
	cfg.Timeout = time.Second
	cfg.Temperature = 0.5
	cfg.MaxCompletionTokens = 100
	cfg.TopP = 0.9
	eng := newTestEngine(t, NewMockLLMProvider(), cfg)
	ctx, cancel := eng.enrichContextWithConfig(nil)
	defer cancel()
	if ctx.Value(types.ContextKeyTemperature) != float32(0.5) {
		t.Fatalf("temperature = %v", ctx.Value(types.ContextKeyTemperature))
	}
	if ctx.Value(types.ContextKeyMaxCompletionTokens) != 100 {
		t.Fatalf("max tokens = %v", ctx.Value(types.ContextKeyMaxCompletionTokens))
	}
	if ctx.Value(types.ContextKeyTopP) != float32(0.9) {
		t.Fatalf("top p = %v", ctx.Value(types.ContextKeyTopP))
	}
	if _, ok := ctx.Deadline(); !ok {
		t.Fatal("configured timeout missing")
	}

	bareCfg := types.NewAgentConfig()
	bareCfg.Timeout = 0
	bare := newTestEngine(t, NewMockLLMProvider(), bareCfg)
	ctx2, cancel2 := bare.enrichContextWithConfig(context.Background())
	defer cancel2()
	if _, ok := ctx2.Deadline(); ok {
		t.Fatal("timeout should be unset")
	}
	zero := &AgentEngine{}
	if got := zero.addConfigValuesToContext(context.Background()); got == nil {
		t.Fatal("nil config context")
	}
	if got := bare.addConfigValuesToContext(context.Background()); got == nil {
		t.Fatal("background context")
	}
}

func TestExtraWaitRateLimit(t *testing.T) {
	eng := newTestEngine(t, NewMockLLMProvider(), types.NewAgentConfig())
	if err := eng.waitRateLimit(context.Background()); err != nil {
		t.Fatalf("default limiter: %v", err)
	}
	failing := newTestEngineWith(t, NewMockLLMProvider(), Options{
		Config: types.NewAgentConfig(), RateLimiter: &extraLimiter{waitErr: stderrors.New("slow down")},
	})
	if err := failing.waitRateLimit(context.Background()); err == nil {
		t.Fatal("limiter error swallowed")
	}
	if err := failing.waitRateLimit(nil); err == nil {
		t.Fatal("nil context limiter error swallowed")
	}
}

func TestExtraMemoryOutputMap(t *testing.T) {
	if got := memoryOutputMap(nil, nil); got["output"] != "" {
		t.Fatalf("nil result = %+v", got)
	}
	result := &types.AgentResult{Output: "hi", IntermediateSteps: []types.ToolCallData{{Observation: "one"}}}
	got := memoryOutputMap(result, nil)
	if got["output"] != "hi" || got["intermediate_steps"] == nil {
		t.Fatalf("result map = %+v", got)
	}
	override := []types.ToolCallData{{Observation: "two"}}
	got = memoryOutputMap(result, override)
	if steps := got["intermediate_steps"].([]types.ToolCallData); len(steps) != 1 || steps[0].Observation != "two" {
		t.Fatalf("override map = %+v", got)
	}
}

func TestExtraSaveToMemoryCompressionBranches(t *testing.T) {
	ctx := context.Background()

	// No memory configured.
	noMem := newTestEngine(t, NewMockLLMProvider(), types.NewAgentConfig())
	noMem.saveToMemoryAndMaybeCompress(ctx, nil, nil)

	// Save failure aborts before compression.
	saveFail := &extraMemory{saveErr: stderrors.New("save failed")}
	cfg := types.NewAgentConfig()
	cfg.EnableMemoryCompress = true
	cfg.MemoryCompressThreshold = 1
	eng := newTestEngineWith(t, NewMockLLMProvider(), Options{Config: cfg, Memory: saveFail})
	eng.saveToMemoryAndMaybeCompress(ctx, map[string]interface{}{"role": "user"}, nil)

	// Compression disabled.
	mem := &extraMemory{stored: 100}
	disabled := newTestEngineWith(t, NewMockLLMProvider(), Options{Config: types.NewAgentConfig(), Memory: mem})
	disabled.saveToMemoryAndMaybeCompress(ctx, nil, nil)

	// Enabled but no thresholds.
	noThreshold := types.NewAgentConfig()
	noThreshold.EnableMemoryCompress = true
	mem2 := &extraMemory{stored: 100}
	e2 := newTestEngineWith(t, NewMockLLMProvider(), Options{Config: noThreshold, Memory: mem2})
	e2.saveToMemoryAndMaybeCompress(ctx, nil, nil)

	// Stored count failure aborts.
	countFail := types.NewAgentConfig()
	countFail.EnableMemoryCompress = true
	countFail.MemoryCompressThreshold = 1
	mem3 := &extraMemory{storedErr: stderrors.New("count")}
	e3 := newTestEngineWith(t, NewMockLLMProvider(), Options{Config: countFail, Memory: mem3})
	e3.saveToMemoryAndMaybeCompress(ctx, nil, nil)

	// History gate failure aborts.
	mem4 := &plainMemory{historyErr: stderrors.New("history")}
	e4 := newTestEngineWith(t, NewMockLLMProvider(), Options{Config: countFail, Memory: mem4})
	e4.saveToMemoryAndMaybeCompress(ctx, nil, nil)

	// Count-based trigger launches async compression; the observer runs.
	observed := make(chan string, 1)
	mem5 := &extraMemory{stored: 10}
	e5 := newTestEngineWith(t, NewMockLLMProvider(), Options{
		Config: countFail, Memory: mem5,
		Callbacks: Callbacks{CompactionObserver: func(reason string, _ CompactResult) {
			observed <- reason
		}},
	})
	e5.saveToMemoryAndMaybeCompress(ctx, map[string]interface{}{"role": "assistant"}, nil)
	waitCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := e5.Wait(waitCtx); err != nil {
		t.Fatalf("Wait: %v", err)
	}
	select {
	case reason := <-observed:
		if reason != "threshold" {
			t.Fatalf("reason = %q", reason)
		}
	case <-time.After(time.Second):
		t.Fatal("observer not called")
	}

	// Turn-based trigger.
	turnCfg := types.NewAgentConfig()
	turnCfg.EnableMemoryCompress = true
	turnCfg.CompactAfterTurns = 1
	mem6 := &extraMemory{stored: 0}
	e6 := newTestEngineWith(t, NewMockLLMProvider(), Options{Config: turnCfg, Memory: mem6})
	e6.saveToMemoryAndMaybeCompress(ctx, nil, nil)
	if err := e6.Wait(waitCtx); err != nil {
		t.Fatalf("Wait: %v", err)
	}
	mem6.mu.Lock()
	calls := mem6.compressCall
	mem6.mu.Unlock()
	if calls != 1 {
		t.Fatalf("compress calls = %d", calls)
	}

	// Compression errors are logged, not fatal.
	mem7 := &extraMemory{stored: 10, compressErr: stderrors.New("compress")}
	e7 := newTestEngineWith(t, NewMockLLMProvider(), Options{Config: countFail, Memory: mem7})
	e7.saveToMemoryAndMaybeCompress(ctx, nil, nil)
	if err := e7.Wait(waitCtx); err != nil {
		t.Fatalf("Wait: %v", err)
	}

	// A nil model refuses to compress.
	mem8 := &extraMemory{stored: 10}
	e8 := newTestEngineWith(t, nil, Options{Config: countFail, Memory: mem8})
	e8.saveToMemoryAndMaybeCompress(ctx, nil, nil)
}

// ---- doom loop / message building --------------------------------------

func TestExtraDoomLoopHelpers(t *testing.T) {
	var state doomLoopState
	steps := make([]types.ToolCallData, 0, maxRecentKeys+5)
	for i := 0; i < maxRecentKeys+5; i++ {
		steps = append(steps, types.ToolCallData{
			Action: types.ToolActionStep{Tool: "Read", ToolInput: map[string]interface{}{"i": i}},
		})
	}
	state.appendSteps(steps)
	if len(state.recentKeys) != maxRecentKeys {
		t.Fatalf("keys = %d", len(state.recentKeys))
	}
	if state.shouldStop(0, nil) {
		t.Fatal("zero threshold must not stop")
	}
	if state.shouldStop(1, func(string, map[string]interface{}) bool { return true }) {
		t.Fatal("callback veto not honored")
	}
	if !state.shouldStop(1, nil) {
		t.Fatal("repeat must stop")
	}
	if !state.shouldStop(1, func(string, map[string]interface{}) bool { return false }) {
		t.Fatal("callback allow must stop")
	}

	if key := generateLoopKey("Bash", map[string]interface{}{"command": "  git status -s  "}); key != "Bash:git status" {
		t.Fatalf("bash key = %q", key)
	}
	if key := generateLoopKey("execute_command", map[string]interface{}{"command": "ls"}); key != "execute_command:ls" {
		t.Fatalf("single word key = %q", key)
	}
	if key := generateLoopKey("Bash", map[string]interface{}{"command": 42}); !strings.HasPrefix(key, "Bash:") {
		t.Fatalf("non-string key = %q", key)
	}
	if doom, _ := checkDoomLoop(nil, 2); doom {
		t.Fatal("empty keys doom")
	}
}

func TestExtraBuildNextMessages(t *testing.T) {
	eng := newTestEngine(t, NewMockLLMProvider(), types.NewAgentConfig())
	prev := []types.Message{{Role: "user", Content: "hi"}}
	if got := eng.buildNextMessages(prev, nil); len(got) != 1 {
		t.Fatalf("nil result = %+v", got)
	}
	if got := eng.buildNextMessages(prev, &types.AgentResult{}); len(got) != 1 {
		t.Fatalf("empty result = %+v", got)
	}
	out := eng.buildNextMessages(prev, &types.AgentResult{Output: "answer"})
	if len(out) != 2 || out[1].Content != "answer" {
		t.Fatalf("output only = %+v", out)
	}
	withSteps := eng.buildNextMessages(prev, &types.AgentResult{
		Output: "answer",
		IntermediateSteps: []types.ToolCallData{{
			Action: types.ToolActionStep{Tool: "Echo", ToolCallID: "c1", ToolInput: map[string]interface{}{}},
		}},
	})
	if len(withSteps) <= 2 {
		t.Fatalf("steps = %+v", withSteps)
	}
}

// ---- tool helpers -------------------------------------------------------

func TestExtraCacheHelpers(t *testing.T) {
	cfg := types.NewAgentConfig()
	cfg.DefaultToolResultMaxLen = 9
	cfg.ToolErrorMaxLen = 7
	cfg.ToolParallelismLimit = 3
	cfg.StreamBufferSize = 11
	eng := newTestEngine(t, NewMockLLMProvider(), cfg)
	addTestTool(eng, &extraTool{name: "custom", meta: types.ToolMetadata{MaxTruncationLength: 7}})
	addTestTool(eng, &extraTool{name: "plain"})

	if got := eng.getToolTruncationLength("custom"); got != 7 {
		t.Fatalf("custom truncation = %d", got)
	}
	if got := eng.getToolTruncationLength("plain"); got != 9 {
		t.Fatalf("default truncation = %d", got)
	}
	if got := eng.getToolTruncationLength("missing"); got != 9 {
		t.Fatalf("missing truncation = %d", got)
	}
	if got := eng.getToolErrorMaxLen(); got != 7 {
		t.Fatalf("error max = %d", got)
	}
	if got := eng.getToolParallelismLimit(); got != 3 {
		t.Fatalf("parallelism = %d", got)
	}
	if got := eng.getStreamBufferSize(); got != 11 {
		t.Fatalf("buffer = %d", got)
	}

	bare := newTestEngine(t, NewMockLLMProvider(), types.NewAgentConfig())
	if bare.getToolTruncationLength("x") != types.MaxTruncationLength ||
		bare.getToolErrorMaxLen() != types.ToolErrorMaxLen ||
		bare.getToolParallelismLimit() != defaultToolParallelismLimit() ||
		bare.getStreamBufferSize() != types.DefaultChannelBuffer {
		t.Fatal("defaults not applied")
	}

	// Cache hit, LRU moves and expiry.
	eng.setCachedToolResult("a", map[string]any{"x": 1}, "one", nil)
	result, err, ok := eng.getCachedToolResult("a", map[string]any{"x": 1})
	if !ok || err != nil || result != "one" {
		t.Fatalf("hit = %v %v %v", result, err, ok)
	}
	eng.setCachedToolResult("b", nil, "two", nil)
	if _, _, ok := eng.getCachedToolResult("a", map[string]any{"x": 1}); !ok {
		t.Fatal("miss after insert")
	}
	eng.setCachedToolResult("a", map[string]any{"x": 1}, "updated", nil)
	if result, _, _ := eng.getCachedToolResult("a", map[string]any{"x": 1}); result != "updated" {
		t.Fatalf("update = %v", result)
	}
	key := generateToolCacheKey("a", map[string]any{"x": 1})
	eng.toolCache[key].Timestamp = time.Now().Add(-2 * types.CacheExpirationTime)
	if _, _, ok := eng.getCachedToolResult("a", map[string]any{"x": 1}); ok {
		t.Fatal("expired entry served")
	}

	// Eviction when the cache is full.
	eng.toolCacheSize = 1
	eng.setCachedToolResult("c", nil, "three", nil)
	eng.setCachedToolResult("d", nil, "four", nil)
	if len(eng.toolCache) != 1 {
		t.Fatalf("cache size = %d", len(eng.toolCache))
	}
	eng.removeCacheEntry(nil)
	eng.InvalidateToolCache()
	if len(eng.toolCache) != 0 || eng.toolCacheHead != nil || eng.toolCacheTail != nil {
		t.Fatal("invalidate")
	}

	// Marshaling args can fail; the key still renders.
	if key := generateToolCacheKey("weird", map[string]any{"ch": make(chan int)}); !strings.HasPrefix(key, "weird:") {
		t.Fatalf("fallback key = %q", key)
	}
}

func TestExtraToolTimeoutAndRetry(t *testing.T) {
	eng := newTestEngine(t, NewMockLLMProvider(), types.NewAgentConfig())
	ctx := context.Background()

	if got, err := eng.executeToolWithTimeout(ctx, &extraTool{name: "ok"}, nil, 0); err != nil || got != "ok" {
		t.Fatalf("success = %v, %v", got, err)
	}
	if _, err := eng.executeToolWithTimeout(ctx, &extraTool{name: "timeout", execute: func(context.Context, map[string]interface{}) (interface{}, error) {
		time.Sleep(80 * time.Millisecond)
		return nil, nil
	}}, nil, 5*time.Millisecond); err == nil {
		t.Fatal("timeout not reported")
	}
	if _, err := eng.executeToolWithTimeout(ctx, &extraTool{name: "panic", execute: func(context.Context, map[string]interface{}) (interface{}, error) {
		panic("boom")
	}}, nil, 0); err == nil || !strings.Contains(err.Error(), "panic") {
		t.Fatalf("panic err = %v", err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := eng.executeToolWithTimeout(canceled, &extraTool{name: "blocked", execute: func(context.Context, map[string]interface{}) (interface{}, error) {
		time.Sleep(20 * time.Millisecond)
		return nil, nil
	}}, nil, 0); !stderrors.Is(err, context.Canceled) {
		t.Fatalf("cancel err = %v", err)
	}

	// Pipeline branches.
	textPipe := pipeline.New(pipeline.Config{Authorizer: pipeline.AllowAllAuthorizer{},
		Executor: pipeline.ExecutorFunc(func(context.Context, *pipeline.Call) (any, error) { return "hello", nil })})
	if got, err := eng.executeViaPipeline(ctx, textPipe, &extraTool{name: "t"}, "", nil); err != nil || got != "hello" {
		t.Fatalf("text pipeline = %v, %v", got, err)
	}
	structuredPipe := pipeline.New(pipeline.Config{Authorizer: pipeline.AllowAllAuthorizer{},
		Executor: pipeline.ExecutorFunc(func(context.Context, *pipeline.Call) (any, error) {
			return &pipeline.Result{Structured: []byte(`{"a":1}`)}, nil
		})})
	if got, err := eng.executeViaPipeline(ctx, structuredPipe, &extraTool{name: "t"}, "id", nil); err != nil || string(got.(json.RawMessage)) != `{"a":1}` {
		t.Fatalf("structured = %v, %v", got, err)
	}
	detailsPipe := pipeline.New(pipeline.Config{Authorizer: pipeline.AllowAllAuthorizer{},
		Executor: pipeline.ExecutorFunc(func(context.Context, *pipeline.Call) (any, error) {
			return &pipeline.Result{Details: map[string]any{"d": 1}}, nil
		})})
	if got, err := eng.executeViaPipeline(ctx, detailsPipe, &extraTool{name: "t"}, "id", nil); err != nil || got.(map[string]any)["d"] != 1 {
		t.Fatalf("details = %v, %v", got, err)
	}
	emptyPipe := pipeline.New(pipeline.Config{Authorizer: pipeline.AllowAllAuthorizer{},
		Executor: pipeline.ExecutorFunc(func(context.Context, *pipeline.Call) (any, error) { return &pipeline.Result{}, nil })})
	if got, err := eng.executeViaPipeline(ctx, emptyPipe, &extraTool{name: "t"}, "id", nil); err != nil || got != "" {
		t.Fatalf("empty = %v, %v", got, err)
	}
	denyPipe := pipeline.New(pipeline.Config{})
	if got, err := eng.executeViaPipeline(ctx, denyPipe, &extraTool{name: "t"}, "id", nil); err != nil {
		t.Fatalf("deny err = %v", err)
	} else if m, ok := got.(map[string]any); !ok || m["ok"] != false {
		t.Fatalf("deny result = %+v", got)
	}
	fatalPipe := pipeline.New(pipeline.Config{Authorizer: pipeline.AllowAllAuthorizer{},
		Executor: pipeline.ExecutorFunc(func(context.Context, *pipeline.Call) (any, error) {
			return nil, &types.FatalToolError{Reason: "fatal"}
		})})
	if _, err := eng.executeViaPipeline(ctx, fatalPipe, &extraTool{name: "t"}, "id", nil); err == nil {
		t.Fatal("fatal pipeline error swallowed")
	}

	// Tool timeout resolution.
	calcCfg := types.NewAgentConfig()
	calcCfg.ToolTimeoutCalculator = func(string, map[string]interface{}) time.Duration { return time.Second }
	calcCfg.ToolTimeouts = map[string]time.Duration{"named": 2 * time.Second}
	calcCfg.ToolExecutionTimeout = 3 * time.Second
	calc := newTestEngine(t, NewMockLLMProvider(), calcCfg)
	if got := calc.getToolTimeout("anything", nil); got != time.Second {
		t.Fatalf("calculator = %v", got)
	}
	plainCfg := types.NewAgentConfig()
	plainCfg.ToolTimeouts = map[string]time.Duration{"named": 2 * time.Second}
	plainCfg.ToolExecutionTimeout = 3 * time.Second
	plain := newTestEngine(t, NewMockLLMProvider(), plainCfg)
	if got := plain.getToolTimeout("named", nil); got != 2*time.Second {
		t.Fatalf("named = %v", got)
	}
	if got := plain.getToolTimeout("other", nil); got != 3*time.Second {
		t.Fatalf("default = %v", got)
	}
}

func TestExtraToolDependencyOrdering(t *testing.T) {
	eng := newTestEngine(t, NewMockLLMProvider(), types.NewAgentConfig())
	addTestTool(eng, &extraTool{name: "A"})
	addTestTool(eng, &extraTool{name: "B", meta: types.ToolMetadata{Dependencies: []string{"A"}}})

	calls := []types.ToolCall{
		{Function: types.ToolFunction{Name: "B"}},
		{Function: types.ToolFunction{Name: "A"}},
	}
	sorted, err := eng.sortToolCallsByDependencies(calls)
	if err != nil || sorted[0].Function.Name != "A" || sorted[1].Function.Name != "B" {
		t.Fatalf("sorted = %+v, %v", sorted, err)
	}
	layers := eng.groupSortedToolCallsByLayer(sorted)
	if len(layers) != 2 || len(layers[0]) != 1 || len(layers[1]) != 1 {
		t.Fatalf("layers = %+v", layers)
	}
	if got := eng.groupSortedToolCallsByLayer(nil); got != nil {
		t.Fatalf("empty layers = %+v", got)
	}

	// A second tool depending back on B creates a cycle.
	eng2 := newTestEngine(t, NewMockLLMProvider(), types.NewAgentConfig())
	addTestTool(eng2, &extraTool{name: "X", meta: types.ToolMetadata{Dependencies: []string{"Y"}}})
	addTestTool(eng2, &extraTool{name: "Y", meta: types.ToolMetadata{Dependencies: []string{"X"}}})
	cycle := []types.ToolCall{
		{Function: types.ToolFunction{Name: "X"}},
		{Function: types.ToolFunction{Name: "Y"}},
	}
	if _, err := eng2.sortToolCallsByDependencies(cycle); err == nil {
		t.Fatal("cycle not detected")
	}
	if sorted, err := eng2.prepareToolCalls(cycle); err != nil || len(sorted) != 2 {
		t.Fatalf("prepare fallback = %+v, %v", sorted, err)
	}

	// Dependencies on unknown tools are ignored.
	unknown := []types.ToolCall{
		{Function: types.ToolFunction{Name: "Z"}},
		{Function: types.ToolFunction{Name: "A"}},
	}
	if sorted, err := eng.sortToolCallsByDependencies(unknown); err != nil || len(sorted) != 2 {
		t.Fatalf("unknown deps = %+v, %v", sorted, err)
	}
}

func TestExtraExecutionToolHelpers(t *testing.T) {
	eng := newTestEngine(t, NewMockLLMProvider(), types.NewAgentConfig())
	if got := toolObservationError(pkgerrors.EC_TOOL_INPUT_ERROR.Wrap(stderrors.New("bad")), "T", false, 0); !strings.Contains(got, "invalid arguments") {
		t.Fatalf("input error = %q", got)
	}
	if got := toolObservationError(pkgerrors.EC_TOOL_AUTH_ERROR.Wrap(stderrors.New("auth")), "T", true, 10); !strings.Contains(got, "authorization denied") || !strings.Contains(got, "cached") {
		t.Fatalf("auth error = %q", got)
	}
	if got := toolObservationError(stderrors.New("boom"), "T", false, 10); !strings.Contains(got, "execution failed") {
		t.Fatalf("generic error = %q", got)
	}

	// getToolByName is case-insensitive.
	addTestTool(eng, &extraTool{name: "Echo"})
	if tool, ok := eng.getToolByName("echo"); !ok || tool.Name() != "Echo" {
		t.Fatalf("case-insensitive lookup = %v", ok)
	}
	if _, ok := eng.getToolByName("missing"); ok {
		t.Fatal("missing tool found")
	}

	// Concurrency safety.
	if toolConcurrencySafe(nil, nil) {
		t.Fatal("nil tool safe")
	}
	safe := concurrencyTool{extraTool: &extraTool{name: "safe"}, override: true}
	if !toolConcurrencySafe(safe, nil) {
		t.Fatal("provider override ignored")
	}
	metaSafe := &extraTool{name: "m", meta: types.ToolMetadata{ConcurrencySafe: true}}
	if !toolConcurrencySafe(metaSafe, nil) {
		t.Fatal("metadata hint ignored")
	}
	if toolConcurrencySafe(&extraTool{name: "n"}, nil) {
		t.Fatal("default should be a barrier")
	}

	// Output headers probe exit codes.
	header := eng.buildOutputHeader(types.ToolCall{ID: "c1"}, "Bash", stepResult{
		result: map[string]interface{}{"exit_code": 2}, duration: time.Second,
	}, "line1\nline2")
	if header.ExitCode == nil || *header.ExitCode != 2 || header.TotalLines != 2 {
		t.Fatalf("header = %+v", header)
	}
	if h := eng.buildOutputHeader(types.ToolCall{}, "x", stepResult{result: "text"}, "single"); h.TotalLines != 0 || h.ExitCode != nil {
		t.Fatalf("plain header = %+v", h)
	}
}

func TestExtraRunToolCallResults(t *testing.T) {
	eng := newTestEngine(t, NewMockLLMProvider(), types.NewAgentConfig())
	calls := []types.ToolCall{
		{ID: "c1", Function: types.ToolFunction{Name: "missing", Arguments: map[string]any{}}},
		{ID: "c2", Function: types.ToolFunction{Name: "Echo", Arguments: map[string]any{}}},
	}
	exists := []bool{false, true}
	results := []stepResult{
		{},
		{result: "ok", duration: time.Millisecond},
	}
	toolCalls, steps := eng.buildToolCallResults(calls, exists, results, "", "test")
	if len(toolCalls) != 1 || len(steps) != 2 {
		t.Fatalf("calls=%+v steps=%+v", toolCalls, steps)
	}
	if !strings.Contains(steps[0].Observation, "not found") {
		t.Fatalf("missing observation = %q", steps[0].Observation)
	}

	// Error and cached observations.
	errResults := []stepResult{
		{err: stderrors.New("fail")},
		{err: stderrors.New("cached fail"), cached: true},
	}
	_, steps = eng.buildToolCallResults(calls[:2], []bool{true, true}, errResults, "", "test")
	if !strings.Contains(steps[0].Observation, "execution failed") {
		t.Fatalf("error observation = %q", steps[0].Observation)
	}
}

func TestExtraPrepareToolCallsCap(t *testing.T) {
	cfg := types.NewAgentConfig()
	cfg.MaxToolCallsPerIteration = 1
	eng := newTestEngine(t, NewMockLLMProvider(), cfg)
	calls := []types.ToolCall{
		{Function: types.ToolFunction{Name: "A"}},
		{Function: types.ToolFunction{Name: "B"}},
	}
	sorted, err := eng.prepareToolCalls(calls)
	if err != nil || len(sorted) != 1 || sorted[0].Function.Name != "A" {
		t.Fatalf("cap = %+v, %v", sorted, err)
	}
	if single, _ := eng.prepareToolCalls(calls[:1]); len(single) != 1 {
		t.Fatal("single call changed")
	}
}

func TestExtraHandleCachedAndRetry(t *testing.T) {
	eng := newTestEngine(t, NewMockLLMProvider(), types.NewAgentConfig())
	tool := &extraTool{name: "Echo"}
	args := map[string]any{"x": 1}
	job := toolCallJob{tool: tool, args: args, toolCallID: "c1", attempts: 2, retryDelay: time.Millisecond,
		hooks: hooks.NewRunnerWithContext(context.Background(), nil, "", "")}
	var slot stepResult
	if handled, err := eng.handleCachedToolResult(context.Background(), job, &slot); handled || err != nil {
		t.Fatal("unexpected cache hit")
	}

	eng.setCachedToolResult("Echo", args, "cached", nil)
	if handled, err := eng.handleCachedToolResult(context.Background(), job, &slot); !handled || err != nil || slot.result != "cached" {
		t.Fatalf("cached = %v %v %+v", handled, err, slot)
	}

	fatal := &types.FatalToolError{Reason: "denied"}
	eng.setCachedToolResult("Echo", args, nil, fatal)
	slot = stepResult{}
	if handled, err := eng.handleCachedToolResult(context.Background(), job, &slot); !handled || err != nil || slot.err != fatal {
		t.Fatalf("fatal cached = %v %v %+v", handled, err, slot)
	}

	// Retry a retryable error, then succeed.
	var attempts int
	retryTool := &extraTool{name: "Retry", execute: func(context.Context, map[string]interface{}) (interface{}, error) {
		attempts++
		if attempts == 1 {
			return nil, pkgerrors.NewRetryableError(1, "retry", 0)
		}
		return "done", nil
	}}
	result, err := eng.executeToolWithRetry(context.Background(), toolCallJob{
		tool: retryTool, attempts: 2, retryDelay: time.Millisecond,
	})
	if err != nil || result != "done" || attempts != 2 {
		t.Fatalf("retry = %v, %v, attempts=%d", result, err, attempts)
	}

	// Fatal errors stop immediately.
	var fatalAttempts int
	fatalTool := &extraTool{name: "Fatal", execute: func(context.Context, map[string]interface{}) (interface{}, error) {
		fatalAttempts++
		return nil, &types.FatalToolError{Reason: "no"}
	}}
	if _, err := eng.executeToolWithRetry(context.Background(), toolCallJob{tool: fatalTool, attempts: 3}); err == nil || fatalAttempts != 1 {
		t.Fatalf("fatal retry = %v attempts=%d", err, fatalAttempts)
	}

	// A canceled parent aborts the retry loop.
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := eng.executeToolWithRetry(canceled, toolCallJob{tool: tool, attempts: 2}); !stderrors.Is(err, context.Canceled) {
		t.Fatalf("canceled retry = %v", err)
	}

	// Schema validation failure becomes an error slot without cancelling siblings.
	validating := newTestEngineWith(t, NewMockLLMProvider(), Options{Config: types.NewAgentConfig()})
	strictTool := &extraTool{name: "Strict", schema: map[string]interface{}{
		"type":       "object",
		"properties": map[string]interface{}{"x": map[string]interface{}{"type": "string"}},
		"required":   []interface{}{"x"},
	}}
	slot = stepResult{}
	job = toolCallJob{tool: strictTool, args: map[string]any{}, iteration: 0,
		hooks: hooks.NewRunnerWithContext(context.Background(), nil, "", "")}
	if err := validating.runToolCallJob(context.Background(), job, &slot); err != nil {
		t.Fatalf("validation job: %v", err)
	}
	if slot.err == nil {
		t.Fatal("schema failure not recorded")
	}
}
