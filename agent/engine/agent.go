package engine

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/xichan96/cortex/agent/hooks"
	"github.com/xichan96/cortex/agent/pipeline"
	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/agent/utils"
)

// Agent agent engine interface
type Agent interface {
	// Configuration setting methods
	SetMemory(ctx context.Context, memory types.MemoryProvider)
	SetOutputParser(ctx context.Context, parser types.OutputParser)
	SetTemperature(ctx context.Context, temperature float32)
	SetMaxTokens(ctx context.Context, maxTokens int)
	SetTopP(ctx context.Context, topP float32)
	SetFrequencyPenalty(ctx context.Context, penalty float32)
	SetPresencePenalty(ctx context.Context, penalty float32)
	SetStopSequences(ctx context.Context, sequences []string)
	SetTimeout(ctx context.Context, timeout time.Duration)
	SetRetryAttempts(ctx context.Context, attempts int)
	SetRetryDelay(ctx context.Context, delay time.Duration)
	SetEnableToolRetry(ctx context.Context, enable bool)
	SetConfig(ctx context.Context, config *types.AgentConfig)
	SetRateLimiter(ctx context.Context, limiter utils.RateLimiter)
	SetToolCallback(ctx context.Context, callback types.ToolCallback)
	SetHooks(ctx context.Context, h hooks.Hooks)

	// Tool management methods
	AddTool(ctx context.Context, tool types.Tool)
	AddTools(ctx context.Context, tools []types.Tool)

	// Execution methods
	Execute(ctx context.Context, input types.AgentInput, previousRequests []types.ToolCallData) (*types.AgentResult, error)
	ExecuteStream(ctx context.Context, input types.AgentInput, previousRequests []types.ToolCallData) (<-chan types.StreamResult, error)

	// Lifecycle management
	Stop(ctx context.Context)

	// Usage tracking
	GetTotalUsage() types.Usage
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
	// turn-based). Injected by the host (session/session) so it can surface a UI
	// event; nil = no observer.
	compactionObserver func(reason string, result CompactResult)

	// Tool callback for real-time events
	toolCallback types.ToolCallback

	// Result sender for streaming tool events
	resultSender func(types.StreamResult)

	// Hooks for lifecycle events
	hooks hooks.Hooks

	// compaction holds prefix-preserving compaction options (P3.1). nil means
	// disabled. Injected via SetCompactionOptions by the constructor
	// (session/factory.go) so agent/engine never imports session (B1).
	compaction *CompactionOptions

	// compactionCache holds the last LLM-generated middle summary and the
	// history prefix it covers (per engine = per session). It lets repeated
	// prepareMessages calls reuse one summary instead of calling the model
	// every round, keeping the prompt-cache prefix stable.
	compactionCache compactionSummaryCache

	// tracer is the trace handle (context-trace). nil = disabled (zero
	// overhead: recording points are nil-guarded pointer compares). Injected by
	// session/factory via SetTracer; the interface lives in agent/hooks so
	// agent/engine never imports session (design §3.2④).
	tracer hooks.Tracer

	// toolPipeline, when non-nil, routes each tool call through the P0
	// validate → authorize → before → execute → after → sanitize stages.
	// Nil keeps the legacy executeToolWithTimeout path. Injected by the host
	// (session/factory) via SetToolPipeline; agent/engine does not construct it.
	toolPipeline *pipeline.Pipeline

	// sessionID identifies the conversation this engine belongs to. It is
	// copied into pipeline.Call so approval brokers and recorders can route
	// per session. Injected by the host via SetSessionID (may stay empty for
	// standalone engines/tests).
	sessionID string

	// async tracks fire-and-forget work (memory compression) that must be
	// drained before the engine's memory provider is closed. See lifecycle.go.
	async asyncTracker
}

// ResultSender is a function type for sending stream results
type ResultSender func(types.StreamResult)

// NewAgentEngine creates a new agent engine
// Parameters:
//   - model: LLM model provider
//   - config: agent configuration (if nil, uses default configuration)
//
// Returns:
//   - initialized AgentEngine instance
func NewAgentEngine(model types.LLMProvider, config *types.AgentConfig) *AgentEngine {
	ctx, cancel := context.WithCancel(context.Background())

	if config == nil {
		config = types.NewAgentConfig()
	}

	ae := &AgentEngine{
		model:         model,
		config:        config,
		tools:         make([]types.Tool, 0),
		toolsMap:      make(map[string]types.Tool),
		toolCache:     make(map[string]*types.ToolCacheEntry),
		toolCacheSize: types.DefaultCacheSize, // Using constant-defined cache size
		ctx:           ctx,
		cancel:        cancel,
		rateLimiter:   utils.NewTokenBucket(10, 10),
	}
	ae.async.init()

	// Propagate logger + prompt caching to the provider before the engine is
	// shared. session never calls SetConfig, so construction-time propagation is
	// the only path that guarantees prompt caching is actually enabled (R4).
	ae.propagateConfigLocked()

	return ae
}

// NewAgent creates a new agent instance (via interface)
func NewAgent(model types.LLMProvider, config *types.AgentConfig) Agent {
	return NewAgentEngine(model, config)
}

// GetTotalUsage gets the total token usage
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

// SetTracer injects (or clears, with nil) the trace handle. Called by the session
// layer at session construction; the engine stays ignorant of session.
// SetToolPipeline installs the tool-call pipeline used by every model-issued
// tool call. A nil pipeline restores the legacy execution path. The engine
// keeps the pipeline pointer as-is; callers are responsible for configuring
// its authorizer, executor, and limits.
func (ae *AgentEngine) SetToolPipeline(p *pipeline.Pipeline) {
	ae.mu.Lock()
	defer ae.mu.Unlock()
	ae.toolPipeline = p
}

// ToolPipeline returns the installed pipeline, if any. Tests and hosts use it
// to inspect configuration without reaching into the struct.
func (ae *AgentEngine) ToolPipeline() *pipeline.Pipeline {
	ae.mu.RLock()
	defer ae.mu.RUnlock()
	return ae.toolPipeline
}

// SetSessionID records the conversation id that every pipeline.Call carries.
// Hosts call it once when the session is created; an empty id means the engine
// was not bound to a session (approval brokers then see an empty SessionID).
func (ae *AgentEngine) SetSessionID(sessionID string) {
	ae.mu.Lock()
	defer ae.mu.Unlock()
	ae.sessionID = sessionID
}

// SessionID returns the session id set by SetSessionID ("" when unset).
func (ae *AgentEngine) SessionID() string {
	ae.mu.RLock()
	defer ae.mu.RUnlock()
	return ae.sessionID
}

func (ae *AgentEngine) SetTracer(t hooks.Tracer) {
	ae.mu.Lock()
	defer ae.mu.Unlock()
	ae.tracer = t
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
