package engine

import (
	"context"
	"errors"
	"fmt"

	"github.com/xichan96/cortex/agent/hooks"
	"github.com/xichan96/cortex/agent/pipeline"
	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/agent/utils"
)

// ErrNilTool is returned by NewAgentEngine when Options.Tools contains a nil
// entry.
var ErrNilTool = errors.New("engine: nil tool in Options.Tools")

// Callbacks groups the optional sinks an engine reports to while it runs.
// Every callback is invoked from the engine's own goroutines, so
// implementations must not block and must be safe for concurrent use.
type Callbacks struct {
	// ToolCallback receives tool lifecycle events (call / input / result /
	// error). It runs in addition to the per-turn "tool_event" results emitted
	// on the ExecuteStream channel.
	ToolCallback types.ToolCallback

	// StreamSender, when non-nil, receives a copy of every StreamResult the
	// engine emits: chunks, tool events, the final end result, and errors.
	// ExecuteStream callers keep draining the returned channel as usual; this
	// is a second sink for hosts that want push-style delivery.
	StreamSender ResultSender

	// Tracer records trace events. Nil disables tracing with zero overhead.
	Tracer hooks.Tracer

	// CompactionObserver is called after an automatically triggered memory
	// compression (threshold / turn-based) completes. Manual CompactMemory does
	// not invoke it.
	CompactionObserver func(reason string, result CompactResult)
}

// Options configures an AgentEngine at construction time.
//
// Everything that used to be mutated through Agent.SetXxx lives here: the
// engine is built once from immutable-ish dependencies and never reconfigured
// mid-run. Per-turn values (sampling overrides, session ids, previous tool
// calls) travel in AgentInput or the context instead.
//
// Optional fields take the zero value; Tools may be empty. Tools that are
// discovered at runtime (for example via tool_search) are registered with
// AgentEngine.AddTools, which is deliberately not part of the Agent interface.
type Options struct {
	// Config is the engine configuration. Nil means types.NewAgentConfig().
	Config *types.AgentConfig

	// Tools is the initial tool set. Entries must be non-nil; names are
	// expected to be unique (last registration wins in the lookup map).
	Tools []types.Tool

	// Memory is the conversation memory provider. Nil means memory is disabled.
	Memory types.MemoryProvider

	// OutputParser converts model output into AgentResult. Nil uses the
	// engine's default parser.
	OutputParser types.OutputParser

	// Hooks receive lifecycle events. Nil means no hooks.
	Hooks hooks.Hooks

	// RateLimiter throttles LLM requests. Nil installs the engine default
	// token bucket (10 burst, 10 refill/s).
	RateLimiter utils.RateLimiter

	// ToolPipeline routes model-issued tool calls through
	// validate → authorize → before → execute → after → sanitize. Nil keeps
	// the direct execution path.
	ToolPipeline *pipeline.Pipeline

	// SessionID is stamped on every pipeline call and injected into tool
	// contexts. Empty means the engine is not bound to a session.
	SessionID string

	// Compaction configures prefix-preserving history compaction. Nil disables
	// it (unless types.AgentConfig.CompactionPrefix is set, in which case the
	// engine still has no generator and falls back to trimming).
	Compaction *CompactionOptions

	// Callbacks are the optional event sinks described by Callbacks.
	Callbacks Callbacks
}

// NewAgentEngine creates an agent engine from a single immutable Options
// value. It validates the options and returns an error instead of deferring
// failures to the first request.
//
// A nil model is allowed for memory-only engines (compaction utilities and
// tests); any attempt to execute such an engine fails at call time.
func NewAgentEngine(model types.LLMProvider, opts Options) (*AgentEngine, error) {
	if opts.Config == nil {
		opts.Config = types.NewAgentConfig()
	}
	for i, tool := range opts.Tools {
		if tool == nil {
			return nil, fmt.Errorf("Options.Tools[%d]: %w", i, ErrNilTool)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())

	tools := make([]types.Tool, 0, len(opts.Tools))
	toolsMap := make(map[string]types.Tool, len(opts.Tools))
	for _, tool := range opts.Tools {
		tools = append(tools, tool)
		toolsMap[tool.Name()] = tool
	}

	rateLimiter := opts.RateLimiter
	if rateLimiter == nil {
		rateLimiter = utils.NewTokenBucket(10, 10)
	}

	ae := &AgentEngine{
		model:              model,
		config:             opts.Config,
		tools:              tools,
		toolsMap:           toolsMap,
		memory:             opts.Memory,
		outputParser:       opts.OutputParser,
		hooks:              opts.Hooks,
		rateLimiter:        rateLimiter,
		toolPipeline:       opts.ToolPipeline,
		sessionID:          opts.SessionID,
		compaction:         opts.Compaction,
		toolCallback:       opts.Callbacks.ToolCallback,
		streamSender:       opts.Callbacks.StreamSender,
		tracer:             opts.Callbacks.Tracer,
		compactionObserver: opts.Callbacks.CompactionObserver,
		toolCache:          make(map[string]*types.ToolCacheEntry),
		toolCacheSize:      types.DefaultCacheSize,
		ctx:                ctx,
		cancel:             cancel,
	}
	ae.async.init()
	ae.applyMemoryConfigLocked()

	// Propagate logger + prompt caching to the provider before the engine is
	// shared. Hosts no longer call SetConfig, so construction-time propagation
	// is the only path that guarantees prompt caching is actually enabled (R4).
	ae.propagateConfigLocked()

	return ae, nil
}
