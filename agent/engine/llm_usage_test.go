package engine

import (
	"context"
	"testing"

	"github.com/xichan96/cortex/agent/types"
)

func TestExecuteStreamEmitsPerIterationLLMUsage(t *testing.T) {
	provider := &streamScriptProvider{streams: [][]types.StreamMessage{{
		{Type: "chunk", Content: "hello"},
		{Type: "end", Usage: &types.Usage{PromptTokens: 12, CompletionTokens: 3, TotalTokens: 15, CachedTokens: 4}},
	}}}
	eng := newTestEngine(t, provider, types.NewAgentConfig())

	stream, err := eng.ExecuteStream(context.Background(), types.NewAgentInput("hi"), nil)
	if err != nil {
		t.Fatalf("ExecuteStream: %v", err)
	}
	var usageEvents []*types.Usage
	for r := range stream {
		if r.Type == "llm_usage" {
			if r.Usage == nil {
				t.Fatal("llm_usage result missing Usage")
			}
			usageEvents = append(usageEvents, r.Usage)
		}
	}
	if len(usageEvents) != 1 {
		t.Fatalf("llm_usage events = %d, want 1", len(usageEvents))
	}
	u := usageEvents[0]
	if u.PromptTokens != 12 || u.CompletionTokens != 3 || u.TotalTokens != 15 || u.CachedTokens != 4 {
		t.Fatalf("usage = %+v", u)
	}
}
