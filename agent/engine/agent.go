// Package engine implements the agent loop: LLM turns, tool dispatch,
// streaming, compaction, retries, and lifecycle.
package engine

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/xichan96/cortex/agent/hooks"
	"github.com/xichan96/cortex/agent/pipeline"
	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/agent/utils"
)

// Agent is the minimal execution contract of an agent engine.
//
// Configuration is construction-time only (see Options); usage accounting,
// waiting for background work and manual compaction are concrete
// *AgentEngine methods, deliberately not part of this interface.
type Agent interface {
	Execute(ctx context.Context, input types.AgentInput, previousRequests []types.ToolCallData) (*types.AgentResult, error)
	ExecuteStream(ctx context.Context, input types.AgentInput, previousRequests []types.ToolCallData) (<-chan types.StreamResult, error)
	Stop(ctx context.Context)
	Close(ctx context.Context) error
}

// AgentEngine agent engine
// Provides intelligent agent functionality with tool calling, streaming, caching, and memory systems
type AgentEngine struct {
	_ Agent // Ensure AgentEngine implements the Agent interface

	// Core components
	model        types.LLMProvider     // LLM model provider
	tools        []types.Tool          // Available tools list
	toolsMap     map[string]types.Tool // Tool mapping table for quick lookup
	memory       types.MemoryProvider  // Memory system
	outputParser types.OutputParser    // Output parser

	// Configuration and state
	config *types.AgentConfig // Engine configuration

	// Internal state management
	mu        sync.RWMutex       // State mutex lock
	isRunning atomic.Bool        // Running state (atomic for thread safety)
	ctx       context.Context    // Context
	cancel    context.CancelFunc // Cancel function

	// Performance optimization
	toolCache     map[string]*types.ToolCacheEntry // Tool execution result cache
	toolCacheMu   sync.RWMutex                     // Cache read-write lock
	toolCacheSize int                              // Cache size limit
	toolCacheHead *types.ToolCacheEntry            // LRU list head (most recently used)
	toolCacheTail *types.ToolCacheEntry            // LRU list tail (least recently used)

	// Rate limiting
	rateLimiter utils.RateLimiter

	// Usage tracking
	totalUsage types.Usage // Total token usage

	memoryCompletedTurns atomic.Uint32
	memoryCompressMu     sync.Mutex
	// compactionObserver reports a completed automatic compression (threshold /
	// turn-based). Injected by the host through Options.Callbacks so it can
	// surface a UI event; nil = no observer.
	compactionObserver func(reason string, result CompactResult)

	// Tool callback for real-time events (construction-time, Options.Callbacks).
	toolCallback types.ToolCallback

	// streamSender mirrors every emitted stream result to the host when set
	// (construction-time, Options.Callbacks).
	streamSender ResultSender

	// resultSender feeds the current turn's ExecuteStream channel. It is
	// per-turn state, set and cleared by ExecuteStream.
	resultSender func(types.StreamResult)

	// Hooks for lifecycle events
	hooks hooks.Hooks

	// compaction holds prefix-preserving compaction options (P3.1). nil means
	// disabled. Injected through Options.Compaction by the host
	// (session/factory) so agent/engine never imports session (B1).
	compaction *CompactionOptions

	// compactionCache holds the last LLM-generated middle summary and the
	// history prefix it covers (per engine = per session). It lets repeated
	// prepareMessages calls reuse one summary instead of calling the model
	// every round, keeping the prompt-cache prefix stable.
	compactionCache compactionSummaryCache

	// tracer is the trace handle (context-trace). nil = disabled (zero
	// overhead: recording points are nil-guarded pointer compares). Injected
	// through Options.Callbacks.Tracer; the interface lives in agent/hooks so
	// agent/engine never imports session (design §3.2④).
	tracer hooks.Tracer

	// toolPipeline, when non-nil, routes each tool call through the P0
	// validate → authorize → before → execute → after → sanitize stages.
	// Nil keeps the legacy executeToolWithTimeout path. Injected by the host
	// (session/factory) through Options.ToolPipeline; agent/engine does not
	// construct it.
	toolPipeline *pipeline.Pipeline

	// sessionID identifies the conversation this engine belongs to. It is
	// copied into pipeline.Call so approval brokers and recorders can route
	// per session. Injected by the host through Options.SessionID (may stay
	// empty for standalone engines/tests).
	sessionID string

	// async tracks fire-and-forget work (memory compression) that must be
	// drained before the engine's memory provider is closed. See lifecycle.go.
	async asyncTracker

	// steerInbox holds user messages injected mid-turn (see Steer). steerOpen
	// is true while ExecuteStream is running; it is closed when the turn
	// reaches its final stop decision so later Steer calls report
	// ErrSteerInactive and the caller submits a new turn instead. Guarded by
	// steerMu.
	steerMu    sync.Mutex
	steerInbox []types.AgentInput
	steerOpen  bool
}

// ResultSender is a function type for sending stream results
type ResultSender func(types.StreamResult)

// GetTotalUsage gets the total token usage
//
// Concrete method: usage accounting is not part of the Agent interface.
func (ae *AgentEngine) GetTotalUsage() types.Usage {
	ae.mu.RLock()
	defer ae.mu.RUnlock()
	return ae.totalUsage
}

func (ae *AgentEngine) RestoreTotalUsage(u types.Usage) {
	ae.mu.Lock()
	defer ae.mu.Unlock()
	ae.totalUsage = u
}

func (ae *AgentEngine) MemoryTurnCounter() uint32 {
	return ae.memoryCompletedTurns.Load()
}

func (ae *AgentEngine) RestoreMemoryTurnCounter(v uint32) {
	ae.memoryCompletedTurns.Store(v)
}

// ToolPipeline returns the installed pipeline, if any (set through
// Options.ToolPipeline). Tests and hosts use it to inspect configuration
// without reaching into the struct.
func (ae *AgentEngine) ToolPipeline() *pipeline.Pipeline {
	ae.mu.RLock()
	defer ae.mu.RUnlock()
	return ae.toolPipeline
}

// SessionID returns the conversation id installed through Options.SessionID
// ("" when unset).
func (ae *AgentEngine) SessionID() string {
	ae.mu.RLock()
	defer ae.mu.RUnlock()
	return ae.sessionID
}

// getTracer returns the current trace handle (nil when disabled).
func (ae *AgentEngine) getTracer() hooks.Tracer {
	ae.mu.RLock()
	defer ae.mu.RUnlock()
	return ae.tracer
}

func (ae *AgentEngine) getModelName() string {
	ae.mu.RLock()
	defer ae.mu.RUnlock()
	if ae.model != nil {
		return ae.model.GetModelName()
	}
	return ""
}

func (ae *AgentEngine) getSystemMessage() string {
	if c := ae.getConfig(); c != nil {
		return c.EffectiveSystemMessageForSession(ae.SessionID())
	}
	return ""
}

// SystemMessage returns the effective system prompt (static + dynamic suffix).
// Hosts and tests use it to inspect what the next LLM request will send.
func (ae *AgentEngine) SystemMessage() string {
	return ae.getSystemMessage()
}

func (ae *AgentEngine) getToolNames() []string {
	ae.mu.RLock()
	defer ae.mu.RUnlock()
	names := make([]string, 0, len(ae.tools))
	for _, t := range ae.tools {
		names = append(names, t.Name())
	}
	return names
}

// Stop stops the agent engine
// Safely stops the agent engine and releases resources
func (ae *AgentEngine) Stop(ctx context.Context) {
	ae.mu.Lock()
	defer ae.mu.Unlock()

	if ae.cancel != nil {
		ae.cancel()
	}
	ae.isRunning.Store(false)
}
