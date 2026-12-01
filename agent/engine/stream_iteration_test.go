package engine

import (
	"context"
	"strings"
	"testing"

	"github.com/xichan96/cortex/agent/hooks"
	"github.com/xichan96/cortex/agent/types"
)

func TestConsumeStreamAccumulatesResult(t *testing.T) {
	ctx := context.Background()
	in := make(chan types.StreamMessage, 8)
	out := make(chan types.StreamResult, 16)

	in <- types.StreamMessage{Type: "chunk", Content: "hello "}
	in <- types.StreamMessage{Type: "chunk", Content: "world"}
	in <- types.StreamMessage{Type: "reasoning", Reasoning: "thinking"}
	in <- types.StreamMessage{
		Type: "tool_calls",
		ToolCalls: []types.ToolCall{{
			ID:       "call-1",
			Type:     "function",
			Function: types.ToolFunction{Name: "Read", Arguments: map[string]interface{}{"file_path": "a.txt"}},
		}},
	}
	in <- types.StreamMessage{Usage: &types.Usage{PromptTokens: 10, CompletionTokens: 2}}
	close(in)

	result := &types.AgentResult{}
	var output strings.Builder
	hookRunner := hooks.NewRunnerWithContext(ctx, nil, "", "")
	if err := (&AgentEngine{}).consumeStream(ctx, in, out, result, nil, &output, hookRunner); err != nil {
		t.Fatalf("consumeStream: %v", err)
	}
	close(out)

	if got := output.String(); got != "hello world" {
		t.Fatalf("output = %q, want %q", got, "hello world")
	}
	if result.Usage.PromptTokens != 10 || result.Usage.CompletionTokens != 2 {
		t.Fatalf("usage = %+v", result.Usage)
	}
	if len(result.ToolCalls) != 1 || result.ToolCalls[0].Tool != "Read" || result.ToolCalls[0].ToolCallID != "call-1" {
		t.Fatalf("tool calls = %+v", result.ToolCalls)
	}

	var kinds []string
	for r := range out {
		kinds = append(kinds, r.Type)
	}
	want := []string{"chunk", "chunk", "reasoning"}
	if len(kinds) != len(want) {
		t.Fatalf("stream result types = %v, want %v", kinds, want)
	}
	for i := range want {
		if kinds[i] != want[i] {
			t.Fatalf("stream result types = %v, want %v", kinds, want)
		}
	}
}

func TestConsumeStreamReturnsStreamError(t *testing.T) {
	ctx := context.Background()
	in := make(chan types.StreamMessage, 1)
	in <- types.StreamMessage{Type: "error", Error: "boom"}
	close(in)
	out := make(chan types.StreamResult, 1)

	err := (&AgentEngine{}).consumeStream(ctx, in, out, &types.AgentResult{}, nil, &strings.Builder{}, hooks.NewRunnerWithContext(ctx, nil, "", ""))
	if err == nil {
		t.Fatal("expected stream error")
	}
	if !strings.Contains(err.Error(), "stream error occurred") {
		t.Fatalf("unexpected error: %v", err)
	}
}
