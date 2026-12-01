package engine

import (
	"testing"

	"github.com/xichan96/cortex/agent/types"
)

// newTestEngine builds an engine with default options derived from cfg.
func newTestEngine(tb testing.TB, model types.LLMProvider, cfg *types.AgentConfig) *AgentEngine {
	tb.Helper()
	return newTestEngineWith(tb, model, Options{Config: cfg})
}

// newTestEngineWith builds an engine from explicit construction options and
// fails the test if construction reports an error.
func newTestEngineWith(tb testing.TB, model types.LLMProvider, opts Options) *AgentEngine {
	tb.Helper()
	eng, err := NewAgentEngine(model, opts)
	if err != nil {
		tb.Fatalf("NewAgentEngine: %v", err)
	}
	return eng
}

// addTestTool registers a single tool with a running engine (the engine's
// runtime AddTools path).
func addTestTool(eng *AgentEngine, tool types.Tool) {
	eng.AddTools([]types.Tool{tool})
}
