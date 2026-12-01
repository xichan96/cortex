package session

import (
	"testing"

	"github.com/xichan96/cortex/agent/engine"
	"github.com/xichan96/cortex/agent/types"
)

// mustEngine builds an agent engine for session tests and fails the test when
// the options are rejected.
func mustEngine(tb testing.TB, model types.LLMProvider, opts engine.Options) *engine.AgentEngine {
	tb.Helper()
	eng, err := engine.NewAgentEngine(model, opts)
	if err != nil {
		tb.Fatalf("NewAgentEngine: %v", err)
	}
	return eng
}
