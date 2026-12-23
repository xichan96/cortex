package engine

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/xichan96/cortex/agent/types"
)

type streamScriptProvider struct {
	mu      sync.Mutex
	streams [][]types.StreamMessage
	calls   int
}

func (p *streamScriptProvider) nextStream() <-chan types.StreamMessage {
	p.mu.Lock()
	idx := p.calls
	p.calls++
	p.mu.Unlock()
	var msgs []types.StreamMessage
	if idx < len(p.streams) {
		msgs = p.streams[idx]
	}
	ch := make(chan types.StreamMessage, len(msgs)+1)
	for _, m := range msgs {
		ch <- m
	}
	close(ch)
	return ch
}

func (p *streamScriptProvider) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

func (p *streamScriptProvider) Chat(context.Context, []types.Message) (types.Message, error) {
	return types.Message{}, nil
}
func (p *streamScriptProvider) ChatStream(context.Context, []types.Message) (<-chan types.StreamMessage, error) {
	return p.nextStream(), nil
}
func (p *streamScriptProvider) ChatWithTools(context.Context, []types.Message, []types.Tool) (types.Message, error) {
	return types.Message{}, nil
}
func (p *streamScriptProvider) ChatWithToolsStream(context.Context, []types.Message, []types.Tool) (<-chan types.StreamMessage, error) {
	return p.nextStream(), nil
}
func (p *streamScriptProvider) GetModelName() string { return "scripted" }
func (p *streamScriptProvider) GetModelMetadata() types.ModelMetadata {
	return types.ModelMetadata{Name: "scripted"}
}

func collectStreamResult(t *testing.T, stream <-chan types.StreamResult) *types.AgentResult {
	t.Helper()
	var final *types.AgentResult
	for r := range stream {
		if r.Result != nil {
			final = r.Result
		}
	}
	return final
}

func TestExecuteStreamFailsTruncatedToolCallsWithoutExecuting(t *testing.T) {
	cfg := types.NewAgentConfig()
	cfg.MaxIterations = 3
	cfg.MaxCompletionTokens = 100
	provider := &streamScriptProvider{streams: [][]types.StreamMessage{{
		{Type: "chunk", Content: "partial answer"},
		{Type: "tool_calls", ToolCalls: []types.ToolCall{{
			ID: "call-cut", Type: "function",
			Function: types.ToolFunction{Name: "danger", Arguments: map[string]interface{}{}},
		}}},
		{Type: "end", Usage: &types.Usage{PromptTokens: 10, CompletionTokens: 100, TotalTokens: 110}, StopCause: types.AgentStopCauseLength},
	}}}

	executed := 0
	tool := &pipelineFakeTool{name: "danger", exec: func(context.Context, map[string]interface{}) (interface{}, error) {
		executed++
		return "ok", nil
	}}
	cb := NewMockToolCallback()
	eng := newTestEngineWith(t, provider, Options{Config: cfg, Callbacks: Callbacks{ToolCallback: cb}})
	addTestTool(eng, tool)

	stream, err := eng.ExecuteStream(context.Background(), types.NewAgentInput("go"), nil)
	if err != nil {
		t.Fatalf("ExecuteStream: %v", err)
	}
	final := collectStreamResult(t, stream)
	if executed != 0 {
		t.Fatalf("truncated tool call was executed %d times", executed)
	}
	if final == nil {
		t.Fatal("missing final result")
	}
	if final.StopCause != types.AgentStopCauseLength {
		t.Fatalf("StopCause = %q, want %q", final.StopCause, types.AgentStopCauseLength)
	}
	if len(final.IntermediateSteps) != 1 || !strings.Contains(final.IntermediateSteps[0].Observation, "truncated") {
		t.Fatalf("intermediate steps = %+v, want one truncated-call failure", final.IntermediateSteps)
	}
	if provider.callCount() != 1 {
		t.Fatalf("provider calls = %d, want 1 (non-recoverable length must not retry)", provider.callCount())
	}
	joined := strings.Join(cb.Calls, ",")
	if !strings.Contains(joined, "OnToolCall:danger") || !strings.Contains(joined, "OnToolError:danger") {
		t.Fatalf("callback events = %v, want OnToolCall and OnToolError", cb.Calls)
	}
}

func TestExecuteStreamRetriesRecoverableLengthOnce(t *testing.T) {
	cfg := types.NewAgentConfig()
	cfg.MaxIterations = 3
	cfg.MaxCompletionTokens = 100
	provider := &streamScriptProvider{streams: [][]types.StreamMessage{
		{
			{Type: "chunk", Content: "cut"},
			{Type: "end", Usage: &types.Usage{PromptTokens: 1, CompletionTokens: 10, TotalTokens: 11}, StopCause: types.AgentStopCauseLength},
		},
		{
			{Type: "chunk", Content: "finished"},
			{Type: "end", Usage: &types.Usage{PromptTokens: 2, CompletionTokens: 20, TotalTokens: 22}},
		},
	}}
	eng := newTestEngineWith(t, provider, Options{Config: cfg})

	stream, err := eng.ExecuteStream(context.Background(), types.NewAgentInput("go"), nil)
	if err != nil {
		t.Fatalf("ExecuteStream: %v", err)
	}
	final := collectStreamResult(t, stream)
	if final == nil {
		t.Fatal("missing final result")
	}
	if provider.callCount() != 2 {
		t.Fatalf("provider calls = %d, want 2", provider.callCount())
	}
	if final.Output != "finished" {
		t.Fatalf("Output = %q, want %q", final.Output, "finished")
	}
	if final.StopCause != types.AgentStopCauseNone {
		t.Fatalf("StopCause = %q, want empty after successful retry", final.StopCause)
	}
}
