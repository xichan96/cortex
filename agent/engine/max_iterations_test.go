package engine

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/xichan96/cortex/agent/types"
)

// scriptedLLMProvider returns one scripted response/stream per call, in order.
// Calls past the end of the script return an empty response, which ends the
// turn naturally (no tool calls).
type scriptedLLMProvider struct {
	mu        sync.Mutex
	idx       int
	streams   [][]types.StreamMessage
	responses []types.Message
}

func (p *scriptedLLMProvider) nextStream() []types.StreamMessage {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.idx >= len(p.streams) {
		return nil
	}
	msgs := p.streams[p.idx]
	p.idx++
	return msgs
}

func (p *scriptedLLMProvider) nextResponse() types.Message {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.idx >= len(p.responses) {
		return types.Message{Content: ""}
	}
	msg := p.responses[p.idx]
	p.idx++
	return msg
}

func (p *scriptedLLMProvider) Chat(ctx context.Context, messages []types.Message) (types.Message, error) {
	return p.nextResponse(), nil
}

func (p *scriptedLLMProvider) ChatStream(ctx context.Context, messages []types.Message) (<-chan types.StreamMessage, error) {
	return p.chatWithToolsStream(ctx, nil), nil
}

func (p *scriptedLLMProvider) ChatWithTools(ctx context.Context, messages []types.Message, tools []types.Tool) (types.Message, error) {
	return p.nextResponse(), nil
}

func (p *scriptedLLMProvider) ChatWithToolsStream(ctx context.Context, messages []types.Message, tools []types.Tool) (<-chan types.StreamMessage, error) {
	return p.chatWithToolsStream(ctx, nil), nil
}

func (p *scriptedLLMProvider) chatWithToolsStream(ctx context.Context, _ types.Tool) <-chan types.StreamMessage {
	msgs := p.nextStream()
	ch := make(chan types.StreamMessage, len(msgs)+1)
	go func() {
		defer close(ch)
		for _, msg := range msgs {
			select {
			case ch <- msg:
			case <-ctx.Done():
				return
			}
		}
	}()
	return ch
}

func (p *scriptedLLMProvider) GetModelName() string { return "scripted-model" }

func (p *scriptedLLMProvider) GetModelMetadata() types.ModelMetadata {
	return types.ModelMetadata{Name: "scripted-model"}
}

func scriptedToolCall(id string, round int) types.StreamMessage {
	return types.StreamMessage{
		Type: "tool_calls",
		ToolCalls: []types.ToolCall{{
			ID:   id,
			Type: "function",
			Function: types.ToolFunction{
				Name:      "echo_tool",
				Arguments: map[string]interface{}{"round": round},
			},
		}},
	}
}

// TestExecuteStream_MaxIterationsExecutesFinalRound verifies that reaching
// MaxIterations no longer skips the final round's tool calls and no longer
// drops StopCause=max_iterations: the last round still runs its tools, and the
// turn ends with an explicit stop cause the host can surface.
func TestExecuteStream_MaxIterationsExecutesFinalRound(t *testing.T) {
	provider := &scriptedLLMProvider{
		streams: [][]types.StreamMessage{
			{scriptedToolCall("call-0", 0)},
			{scriptedToolCall("call-1", 1)},
			{scriptedToolCall("call-2", 2)}, // must never run: budget is 2
		},
	}
	config := types.NewAgentConfig()
	config.MaxIterations = 2
	engine := newTestEngine(t, provider, config)

	var calls atomic.Int32
	addTestTool(engine, NewMockTool("echo_tool").WithExecuteFunc(func(ctx context.Context, input map[string]interface{}) (interface{}, error) {
		calls.Add(1)
		return "ok", nil
	}))

	stream, err := engine.ExecuteStream(context.Background(), types.NewAgentInput("go"), nil)
	if err != nil {
		t.Fatalf("ExecuteStream: %v", err)
	}

	var end *types.AgentResult
	for r := range stream {
		if r.Type == "error" {
			t.Fatalf("unexpected error result: %v", r.Error)
		}
		if r.Type == "end" {
			end = r.Result
		}
	}

	if got := calls.Load(); got != 2 {
		t.Fatalf("tool calls executed = %d, want 2 (final allowed round must execute)", got)
	}
	if end == nil {
		t.Fatal("stream ended without a final Result")
	}
	if end.StopCause != types.AgentStopCauseMaxIterations {
		t.Fatalf("StopCause = %q, want %q", end.StopCause, types.AgentStopCauseMaxIterations)
	}
}

// TestExecuteStream_UnlimitedIterations verifies that MaxIterations <= 0
// disables the per-turn cap: the loop keeps going past the default 10 rounds
// and ends naturally when the model stops calling tools, with no StopCause.
func TestExecuteStream_UnlimitedIterations(t *testing.T) {
	const rounds = 12
	for _, maxIterations := range []int{0, -1} {
		t.Run(fmt.Sprintf("max_iterations=%d", maxIterations), func(t *testing.T) {
			streams := make([][]types.StreamMessage, 0, rounds+1)
			for i := 0; i < rounds; i++ {
				streams = append(streams, []types.StreamMessage{scriptedToolCall(fmt.Sprintf("call-%d", i), i)})
			}
			streams = append(streams, []types.StreamMessage{{Type: "chunk", Content: "all done"}})
			provider := &scriptedLLMProvider{streams: streams}

			config := types.NewAgentConfig()
			config.MaxIterations = maxIterations
			engine := newTestEngine(t, provider, config)

			var calls atomic.Int32
			addTestTool(engine, NewMockTool("echo_tool").WithExecuteFunc(func(ctx context.Context, input map[string]interface{}) (interface{}, error) {
				calls.Add(1)
				return "ok", nil
			}))

			stream, err := engine.ExecuteStream(context.Background(), types.NewAgentInput("go"), nil)
			if err != nil {
				t.Fatalf("ExecuteStream: %v", err)
			}

			var end *types.AgentResult
			for r := range stream {
				if r.Type == "error" {
					t.Fatalf("unexpected error result: %v", r.Error)
				}
				if r.Type == "end" {
					end = r.Result
				}
			}

			if got := calls.Load(); got != rounds {
				t.Fatalf("tool calls executed = %d, want %d (unlimited must not stop at the default 10)", got, rounds)
			}
			if end == nil {
				t.Fatal("stream ended without a final Result")
			}
			if end.StopCause != "" {
				t.Fatalf("StopCause = %q, want empty for a natural finish", end.StopCause)
			}
			if !strings.Contains(end.Output, "all done") {
				t.Fatalf("Output = %q, want it to contain %q", end.Output, "all done")
			}
		})
	}
}

// TestExecute_MaxIterationsExecutesFinalRound covers the non-streaming path,
// which had the same "skip tool execution on the last iteration" behavior.
func TestExecute_MaxIterationsExecutesFinalRound(t *testing.T) {
	toolCallResponse := func(round int) types.Message {
		return types.Message{
			Role: "assistant",
			ToolCalls: []types.ToolCall{{
				ID:   fmt.Sprintf("call-%d", round),
				Type: "function",
				Function: types.ToolFunction{
					Name:      "echo_tool",
					Arguments: map[string]interface{}{"round": round},
				},
			}},
		}
	}
	provider := &scriptedLLMProvider{
		responses: []types.Message{toolCallResponse(0), toolCallResponse(1), toolCallResponse(2)},
	}
	config := types.NewAgentConfig()
	config.MaxIterations = 2
	engine := newTestEngine(t, provider, config)

	var calls atomic.Int32
	addTestTool(engine, NewMockTool("echo_tool").WithExecuteFunc(func(ctx context.Context, input map[string]interface{}) (interface{}, error) {
		calls.Add(1)
		return "ok", nil
	}))

	result, err := engine.Execute(context.Background(), types.NewAgentInput("go"), nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("tool calls executed = %d, want 2 (final allowed round must execute)", got)
	}
	if result == nil {
		t.Fatal("Execute returned nil result")
	}
	if result.StopCause != types.AgentStopCauseMaxIterations {
		t.Fatalf("StopCause = %q, want %q", result.StopCause, types.AgentStopCauseMaxIterations)
	}
}

// TestExecute_UnlimitedIterations covers the non-streaming unlimited path.
func TestExecute_UnlimitedIterations(t *testing.T) {
	const rounds = 12
	responses := make([]types.Message, 0, rounds+1)
	for i := 0; i < rounds; i++ {
		responses = append(responses, types.Message{
			Role: "assistant",
			ToolCalls: []types.ToolCall{{
				ID:   fmt.Sprintf("call-%d", i),
				Type: "function",
				Function: types.ToolFunction{
					Name:      "echo_tool",
					Arguments: map[string]interface{}{"round": i},
				},
			}},
		})
	}
	responses = append(responses, types.Message{Role: "assistant", Content: "all done"})
	provider := &scriptedLLMProvider{responses: responses}

	config := types.NewAgentConfig()
	config.MaxIterations = 0
	engine := newTestEngine(t, provider, config)

	var calls atomic.Int32
	addTestTool(engine, NewMockTool("echo_tool").WithExecuteFunc(func(ctx context.Context, input map[string]interface{}) (interface{}, error) {
		calls.Add(1)
		return "ok", nil
	}))

	result, err := engine.Execute(context.Background(), types.NewAgentInput("go"), nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got := calls.Load(); got != rounds {
		t.Fatalf("tool calls executed = %d, want %d (unlimited must not stop at the default 10)", got, rounds)
	}
	if result == nil {
		t.Fatal("Execute returned nil result")
	}
	if result.StopCause != "" {
		t.Fatalf("StopCause = %q, want empty for a natural finish", result.StopCause)
	}
	if !strings.Contains(result.Output, "all done") {
		t.Fatalf("Output = %q, want it to contain %q", result.Output, "all done")
	}
}
