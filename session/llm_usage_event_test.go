package session

import (
	"context"
	"strings"
	"testing"

	"github.com/xichan96/cortex/agent/types"
)

func TestForwardStreamResultEmitsLLMUsageEvent(t *testing.T) {
	s := &Session{id: "sess-usage", output: make(chan *Event, 1), ctx: context.Background()}
	s.forwardStreamResult(types.StreamResult{
		Type:  "llm_usage",
		Usage: &types.Usage{PromptTokens: 20, CompletionTokens: 5, TotalTokens: 25},
	}, &strings.Builder{})

	select {
	case ev := <-s.output:
		if ev.Type != EventTypeLLMUsage {
			t.Fatalf("event type = %q, want %q", ev.Type, EventTypeLLMUsage)
		}
		if ev.Usage == nil || ev.Usage.PromptTokens != 20 || ev.Usage.CompletionTokens != 5 {
			t.Fatalf("usage = %+v", ev.Usage)
		}
	default:
		t.Fatal("no event emitted")
	}
}
