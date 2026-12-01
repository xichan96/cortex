package engine

import (
	"context"
	"fmt"
	"runtime"
	"testing"

	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/agent/utils"
	"github.com/xichan96/cortex/pkg/logger"
)

// benchStreamProvider is a network-free LLM provider that replays a fixed
// number of text chunks followed by an end frame, once per call.
type benchStreamProvider struct {
	chunks int
}

func (p *benchStreamProvider) Chat(context.Context, []types.Message) (types.Message, error) {
	return types.Message{Content: "done"}, nil
}

func (p *benchStreamProvider) ChatStream(ctx context.Context, messages []types.Message) (<-chan types.StreamMessage, error) {
	return p.ChatWithToolsStream(ctx, messages, nil)
}

func (p *benchStreamProvider) ChatWithTools(context.Context, []types.Message, []types.Tool) (types.Message, error) {
	return types.Message{Content: "done"}, nil
}

func (p *benchStreamProvider) ChatWithToolsStream(context.Context, []types.Message, []types.Tool) (<-chan types.StreamMessage, error) {
	ch := make(chan types.StreamMessage, p.chunks+2)
	for i := 0; i < p.chunks; i++ {
		ch <- types.StreamMessage{Type: "chunk", Content: "token "}
	}
	usage := types.Usage{PromptTokens: 10, CompletionTokens: p.chunks, TotalTokens: 10 + p.chunks}
	ch <- types.StreamMessage{Type: "end", Usage: &usage}
	close(ch)
	return ch, nil
}

func (p *benchStreamProvider) GetModelName() string { return "bench" }

func (p *benchStreamProvider) GetModelMetadata() types.ModelMetadata {
	return types.ModelMetadata{Name: "bench"}
}

// BenchmarkExecuteStreamSingleTurn measures one complete streamed turn with a
// fake provider: prepare messages, stream 16 chunks, and drain the result
// channel. No tools and no network.
func BenchmarkExecuteStreamSingleTurn(b *testing.B) {
	cfg := types.NewAgentConfig()
	cfg.MaxIterations = 1
	cfg.StreamBufferSize = 64
	// Silence the per-turn INFO logs: a few hundred thousand log lines would
	// otherwise dominate the benchmark (and its output).
	oldLogger := logger.GetLogger()
	logger.SetGlobalLogger(logger.NewLoggerWithConfig(&logger.LoggerConfig{Silent: true}))
	b.Cleanup(func() { logger.SetGlobalLogger(oldLogger) })

	// The engine's default token bucket (10 burst, 10/s) would otherwise add a
	// ~100ms wait to most iterations and mask the streaming cost; construct with
	// a bucket large enough never to throttle.
	eng := newTestEngineWith(b, &benchStreamProvider{chunks: 16}, Options{
		Config:      cfg,
		RateLimiter: utils.NewTokenBucket(1<<30, 1<<30),
	})
	input := types.NewAgentInput("hello")
	ctx := context.Background()

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		stream, err := eng.ExecuteStream(ctx, input, nil)
		if err != nil {
			b.Fatalf("ExecuteStream: %v", err)
		}
		for range stream {
		}
		// The result channel closes just before the engine clears isRunning;
		// wait for that store so the next iteration does not observe busy.
		for eng.isRunning.Load() {
			runtime.Gosched()
		}
	}
}

// benchTool is a no-op tool used to exercise the scheduler. no_cache keeps the
// engine's tool-result cache out of the measurement.
type benchTool struct {
	name string
	safe bool
}

func (t *benchTool) Name() string                   { return t.name }
func (t *benchTool) Description() string            { return t.name }
func (t *benchTool) Schema() map[string]interface{} { return nil }
func (t *benchTool) Metadata() types.ToolMetadata {
	return types.ToolMetadata{
		ConcurrencySafe: t.safe,
		Extra:           map[string]interface{}{"no_cache": true},
	}
}
func (t *benchTool) Execute(context.Context, map[string]interface{}) (interface{}, error) {
	return "ok", nil
}

// BenchmarkToolScheduling measures dispatch through runToolCallsByLayerIter
// for one layer of 8 calls. "parallel" uses read-only (concurrency-safe) tools
// and runs them under the parallelism limit; "barrier" uses mutating tools,
// which force the layer to serialize.
func BenchmarkToolScheduling(b *testing.B) {
	const calls = 8
	run := func(b *testing.B, safe bool) {
		cfg := types.NewAgentConfig()
		eng := newTestEngine(b, &benchStreamProvider{}, cfg)
		ctx := context.Background()
		toolCalls := make([]types.ToolCall, calls)
		for i := 0; i < calls; i++ {
			name := fmt.Sprintf("tool-%d", i)
			addTestTool(eng, &benchTool{name: name, safe: safe})
			toolCalls[i] = types.ToolCall{
				ID:       fmt.Sprintf("call-%d", i),
				Type:     "function",
				Function: types.ToolFunction{Name: name, Arguments: map[string]interface{}{}},
			}
		}

		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			_, results := eng.runToolCallsByLayerIter(ctx, toolCalls, 0, i)
			for _, r := range results {
				if r.err != nil {
					b.Fatalf("tool call failed: %v", r.err)
				}
			}
		}
	}

	b.Run("parallel_reads", func(b *testing.B) { run(b, true) })
	b.Run("serial_barrier", func(b *testing.B) { run(b, false) })
}

// BenchmarkCompaction compares the legacy tail-only budget trim with the
// prefix-preserving three-phase compaction (deterministic summary, no LLM).
func BenchmarkCompaction(b *testing.B) {
	history := msgs(200)
	cfg := types.NewAgentConfig()
	cfg.SystemMessage = "system"
	cfg.CacheAnchorTokens = 64
	input := types.NewAgentInput("input")
	const budget = 400

	b.Run("legacy_tail_trim", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			out := trimHistoryToTokenBudget(history, budget, cfg, nil, input)
			if len(out) == 0 {
				b.Fatal("empty trim result")
			}
		}
	})

	// A tight budget forces the middle to be folded into a summary; the
	// generator stays deterministic so the benchmark is independent of any
	// network/model latency.
	opts := &CompactionOptions{SummaryGenerator: func(string, []types.Message) string {
		return "bench summary"
	}}
	b.Run("prefix_compaction", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			out, folded := trimHistoryToTokenBudgetCompaction(history, budget, cfg, opts, "", nil, input)
			if !folded {
				b.Fatal("expected the middle to be folded")
			}
			if len(out) == 0 {
				b.Fatal("empty compaction result")
			}
		}
	})
}
