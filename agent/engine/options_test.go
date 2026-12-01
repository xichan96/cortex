package engine

import (
	"context"
	"errors"
	"testing"

	"github.com/xichan96/cortex/agent/hooks"
	"github.com/xichan96/cortex/agent/memory/providers"
	"github.com/xichan96/cortex/agent/pipeline"
	"github.com/xichan96/cortex/agent/types"
)

// fakeTracer is a no-op hooks.Tracer for wiring assertions.
type fakeTracer struct{}

func (fakeTracer) Record(hooks.TraceEvent) {}
func (fakeTracer) Flush() error            { return nil }
func (fakeTracer) Close() error            { return nil }

// TestNewAgentEngine_RestrictsAgentSurface guards the v1.75.0 contract: the
// Agent interface is exactly Execute / ExecuteStream / Stop / Close. A stray
// configuration setter added back to the interface would break this
// assignment because *AgentEngine would no longer be the whole contract.
func TestNewAgentEngine_RestrictsAgentSurface(t *testing.T) {
	var _ Agent = (*AgentEngine)(nil)

	eng := newTestEngine(t, NewMockLLMProvider(), types.NewAgentConfig())
	if got := eng.SessionID(); got != "" {
		t.Fatalf("SessionID() = %q, want empty", got)
	}
}

// TestNewAgentEngine_RejectsNilTool verifies construction validation instead
// of a deferred nil-pointer panic during the first tool round.
func TestNewAgentEngine_RejectsNilTool(t *testing.T) {
	_, err := NewAgentEngine(nil, Options{Tools: []types.Tool{NewMockTool("ok"), nil}})
	if !errors.Is(err, ErrNilTool) {
		t.Fatalf("err = %v, want ErrNilTool", err)
	}
}

// TestNewAgentEngine_OptionsWiring verifies every construction option lands on
// the engine (there are no setters to fix things up afterwards).
func TestNewAgentEngine_OptionsWiring(t *testing.T) {
	mem := providers.NewSimpleMemoryProvider()
	tool := NewMockTool("demo")
	cb := NewMockToolCallback()
	tracer := fakeTracer{}
	pipe := pipeline.New(pipeline.Config{Authorizer: pipeline.AllowAllAuthorizer{}})
	compaction := &CompactionOptions{SummaryGenerator: func(string, []types.Message) string { return "" }}

	eng := newTestEngineWith(t, NewMockLLMProvider(), Options{
		Config:       types.NewAgentConfig(),
		Tools:        []types.Tool{tool},
		Memory:       mem,
		Hooks:        hooks.NoOpHooks{},
		RateLimiter:  nil, // nil -> engine default token bucket
		ToolPipeline: pipe,
		SessionID:    "session-xyz",
		Compaction:   compaction,
		Callbacks: Callbacks{
			ToolCallback: cb,
			Tracer:       tracer,
		},
	})

	if got := eng.SessionID(); got != "session-xyz" {
		t.Fatalf("SessionID() = %q", got)
	}
	if eng.GetMemory() != mem {
		t.Fatal("Options.Memory not installed")
	}
	if eng.ToolPipeline() != pipe {
		t.Fatal("Options.ToolPipeline not installed")
	}
	if eng.GetCompactionOptions() != compaction {
		t.Fatal("Options.Compaction not installed")
	}
	if eng.getTracer() == nil {
		t.Fatal("Options.Callbacks.Tracer not installed")
	}
	if eng.rateLimiter == nil {
		t.Fatal("nil RateLimiter must install the engine default")
	}

	eng.mu.RLock()
	toolCallback := eng.toolCallback
	tools := append([]types.Tool(nil), eng.tools...)
	_, hasTool := eng.toolsMap["demo"]
	eng.mu.RUnlock()

	if toolCallback == nil {
		t.Fatal("Options.Callbacks.ToolCallback not installed")
	}
	if len(tools) != 1 || !hasTool {
		t.Fatalf("Options.Tools not installed: %d tools, map hit = %v", len(tools), hasTool)
	}
}

// TestNewAgentEngine_AddToolsRuntime verifies the concrete runtime
// registration path used by tool_search still appends and ignores nils.
func TestNewAgentEngine_AddToolsRuntime(t *testing.T) {
	eng := newTestEngine(t, NewMockLLMProvider(), types.NewAgentConfig())
	eng.AddTools([]types.Tool{NewMockTool("late"), nil})

	eng.mu.RLock()
	defer eng.mu.RUnlock()
	if _, ok := eng.toolsMap["late"]; !ok {
		t.Fatal("AddTools did not register the tool")
	}
	if len(eng.tools) != 1 {
		t.Fatalf("tools = %d, want 1 (nil entries ignored)", len(eng.tools))
	}
}

// TestExecuteStream_StreamSenderMirrorsResults verifies Options.Callbacks.
// StreamSender receives the same results the channel delivers.
func TestExecuteStream_StreamSenderMirrorsResults(t *testing.T) {
	var mirrored []types.StreamResult
	eng := newTestEngineWith(t, &benchStreamProvider{chunks: 3}, Options{
		Config: types.NewAgentConfig(),
		Callbacks: Callbacks{
			StreamSender: func(r types.StreamResult) { mirrored = append(mirrored, r) },
		},
	})

	stream, err := eng.ExecuteStream(context.Background(), types.NewAgentInput("hi"), nil)
	if err != nil {
		t.Fatalf("ExecuteStream: %v", err)
	}
	var fromChannel []types.StreamResult
	for r := range stream {
		fromChannel = append(fromChannel, r)
	}

	if len(fromChannel) == 0 {
		t.Fatal("channel delivered no results")
	}
	if len(mirrored) != len(fromChannel) {
		t.Fatalf("StreamSender saw %d results, channel delivered %d", len(mirrored), len(fromChannel))
	}
	for i := range fromChannel {
		if mirrored[i].Type != fromChannel[i].Type {
			t.Fatalf("result %d: mirror type %q, channel type %q", i, mirrored[i].Type, fromChannel[i].Type)
		}
	}
}
