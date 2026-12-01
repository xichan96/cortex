package engine

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	stderrors "errors"

	"github.com/xichan96/cortex/agent/hooks"
	"github.com/xichan96/cortex/agent/tools/schema"
	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/pkg/errors"
	"github.com/xichan96/cortex/pkg/logger"
	"golang.org/x/sync/errgroup"
)

// chunkMerge defaults for the F6 second-stage chunk coalescing.
const (
	// chunkMergeFlushInterval is how long a chunk is held in the merge buffer
	// before being flushed as one merged chunk. Streaming feels synchronous for
	// the consumer while cutting event volume on high-throughput streams.
	chunkMergeFlushInterval = 50 * time.Millisecond
	// chunkMergeMaxBytes bounds the pending merged chunk. Reached, the buffer
	// flushes immediately instead of growing unboundedly (128KB ~ 32k tokens).
	chunkMergeMaxBytes = 128 * 1024
)

// chunkMerger coalesces consecutive "chunk" stream results into one larger
// "chunk", flushing on a time interval, on a size cap, or on an explicit
// Flush. It is single-goroutine by construction (owned by one
// executeStreamIteration), so it needs no locking or background timer.
//
// Time-based flushing is self-paced: each Add checks how long the current
// merge has been building and flushes when the interval elapses. On a
// real-time LLM stream the fragments arrive spread over time, so this bounds
// how late the first fragment of a merge can arrive (≈ the interval) exactly
// like a timer would — with zero goroutines and no lock. On a synthetic
// stream that floods instantly, the size cap takes over.
//
// The merged stream result is sent through the same guarded send path as
// ordinary chunk results (sendStreamResult with the caller's turn ctx), so
// cancellation semantics are unchanged: a full channel blocks, and ctx
// cancellation aborts the flush — nothing is leaked or silently dropped.
type chunkMerger struct {
	flushInterval time.Duration
	sender        func(types.StreamResult) bool

	sb        strings.Builder
	lastFlush time.Time
}

// newChunkMerger creates a merger that flushes every flushInterval and sends
// flushed chunks through sender.
func newChunkMerger(flushInterval time.Duration, sender func(types.StreamResult) bool) *chunkMerger {
	return &chunkMerger{
		flushInterval: flushInterval,
		sender:        sender,
		lastFlush:     time.Now(),
	}
}

// Add appends a chunk fragment, flushing first when the pending merge has
// grown past the byte cap or been building longer than the flush interval.
// It reports whether the stream may continue (false when a flush send failed,
// i.e. the turn ctx was cancelled).
func (m *chunkMerger) Add(content string) bool {
	if m.sb.Len() > 0 {
		overBytes := m.sb.Len()+len(content) > chunkMergeMaxBytes
		overTime := time.Since(m.lastFlush) >= m.flushInterval
		if overBytes || overTime {
			if !m.Flush() {
				return false
			}
		}
	}
	m.sb.WriteString(content)
	if m.sb.Len() >= chunkMergeMaxBytes {
		return m.Flush()
	}
	return true
}

// Flush sends the pending merged chunk, if any, and returns whether the send
// succeeded (false when the turn ctx was cancelled mid-flush).
func (m *chunkMerger) Flush() bool {
	if m.sb.Len() == 0 {
		return true
	}
	ok := m.sender(types.StreamResult{Type: "chunk", Content: m.sb.String()})
	m.sb.Reset()
	m.lastFlush = time.Now()
	return ok
}

func (ae *AgentEngine) getConfig() *types.AgentConfig {
	ae.mu.RLock()
	defer ae.mu.RUnlock()
	return ae.config
}

func (ae *AgentEngine) getHooks() hooks.Hooks {
	ae.mu.RLock()
	defer ae.mu.RUnlock()
	if ae.hooks != nil {
		return ae.hooks
	}
	return hooks.NoOpHooks{}
}

// iterationDelay 每轮工具往返之间的等待。0（默认）= 不等待；
// 负值 = 旧的 100ms 行为（兼容需要节流的调用方，如某些限流场景）。
// maxToolCallsPerRound 单轮并发工具上限。0 = 不限制。
func (ae *AgentEngine) maxToolCallsPerRound() int {
	if c := ae.getConfig(); c != nil {
		return c.MaxToolCallsPerRound
	}
	return 0
}

func (ae *AgentEngine) iterationDelay() time.Duration {
	if c := ae.getConfig(); c != nil {
		switch {
		case c.IterationDelay < 0:
			return types.IterationDelay
		default:
			return c.IterationDelay
		}
	}
	return 0
}

func (ae *AgentEngine) getMaxIterations() int {
	if c := ae.getConfig(); c != nil {
		return c.MaxIterations
	}
	return 10
}

func (ae *AgentEngine) waitRateLimit(ctx context.Context) error {
	ae.mu.RLock()
	limiter := ae.rateLimiter
	ae.mu.RUnlock()
	if limiter == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	limitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := limiter.Wait(limitCtx); err != nil {
		return err
	}
	return nil
}

func toolCallData(tool string, toolInput interface{}, toolCallID, typeStr, observation string) types.ToolCallData {
	return types.ToolCallData{
		Action: types.ToolActionStep{
			Tool:       tool,
			ToolInput:  toolInput,
			ToolCallID: toolCallID,
			Type:       typeStr,
		},
		Observation: observation,
	}
}

// sendStreamResult sends a result to the stream channel, unblocking when the
// caller's turn ctx is cancelled so a stuck consumer (stopped range / slow UI)
// cannot deadlock the engine. It reports whether the result was actually sent.
// The channel is never closed before this returns, so a blocking send is safe.
// A nil ctx is treated as a background ctx (no cancellation guard).
func sendStreamResult(ctx context.Context, ch chan<- types.StreamResult, result types.StreamResult) bool {
	// Terminal error results must never be dropped: the consumer relies on them
	// to learn about cancellation/failure (e.g. subagents folding ctx cancel
	// into a "cancelled" status). With a cancelled ctx the select below would
	// randomly drop the send, so force-deliver error results.
	if result.Error != nil {
		ch <- result
		return true
	}
	if ctx == nil {
		ch <- result
		return true
	}
	select {
	case ch <- result:
		return true
	case <-ctx.Done():
		return false
	}
}

func toolObservationError(err error, toolName string, cached bool, maxLen int) string {
	if maxLen <= 0 {
		maxLen = types.ToolErrorMaxLen
	}
	detail := types.NormalizeToolError(err, maxLen)
	suffix := ""
	if cached {
		suffix = " (cached error)"
	}
	if stderrors.Is(err, errors.EC_TOOL_INPUT_ERROR) {
		return fmt.Sprintf("Tool '%s' was called with invalid arguments%s: %s. Please rewrite the input so it satisfies the expected schema.", toolName, suffix, detail)
	}
	if stderrors.Is(err, errors.EC_TOOL_AUTH_ERROR) {
		return fmt.Sprintf("Tool '%s' authorization denied%s: %s", toolName, suffix, detail)
	}
	return fmt.Sprintf("Tool '%s' execution failed%s: %s", toolName, suffix, detail)
}

// isFatalToolError reports whether err is a fatal tool error (F3): unrecoverable
// by retrying the same input, so it must surface to the engine and unwind the
// iteration rather than being fed back to the model as a recoverable {ok:false}
// result. nonFatalTool (dino/tools/tool_wrappers.go) mirrors this check; the
// engine uses it to short-circuit the errgroup and to refuse to swallow a fatal
// error coming from the tool cache. FatalToolErrorKindOf unwraps %w chains, so
// the veto/loop errors from dino (which implement FatalToolErrorKind) are caught
// here too. (P4.2)
func isFatalToolError(err error) bool {
	return types.IsFatalToolError(err)
}

type stepResult struct {
	result   interface{}
	err      error
	cached   bool
	duration time.Duration
}

// streamToolCallback wraps ToolCallback to send events to stream result channel
type streamToolCallback struct {
	userCallback  types.ToolCallback
	resultSender  func(types.StreamResult)
	mu            sync.Mutex
	toolCallState map[string]time.Time // toolCallID -> startTime
	closed        bool
}

func newStreamToolCallback(userCallback types.ToolCallback, sender func(types.StreamResult)) *streamToolCallback {
	return &streamToolCallback{
		userCallback:  userCallback,
		resultSender:  sender,
		toolCallState: make(map[string]time.Time),
		closed:        false,
	}
}

func (c *streamToolCallback) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	c.toolCallState = make(map[string]time.Time)
}

func (c *streamToolCallback) sendEvent(event *types.ToolEvent) {
	if c.closed || c.resultSender == nil {
		return
	}
	c.resultSender(types.StreamResult{
		Type:      "tool_event",
		ToolEvent: event,
	})
}

func (c *streamToolCallback) OnToolCall(toolName string, toolCallID string, input map[string]interface{}) {
	c.sendEvent(&types.ToolEvent{
		Event:      types.StreamEventToolCall,
		ToolName:   toolName,
		ToolCallID: toolCallID,
		State:      types.ToolStatePending,
		Input:      input,
	})
	if c.userCallback != nil {
		c.userCallback.OnToolCall(toolName, toolCallID, input)
	}
}

func (c *streamToolCallback) OnToolInputStart(toolName string, toolCallID string, input map[string]interface{}) {
	c.mu.Lock()
	c.toolCallState[toolCallID] = time.Now()
	c.mu.Unlock()

	c.sendEvent(&types.ToolEvent{
		Event:      types.StreamEventToolInputStart,
		ToolName:   toolName,
		ToolCallID: toolCallID,
		State:      types.ToolStateRunning,
		Input:      input,
	})
	if c.userCallback != nil {
		c.userCallback.OnToolInputStart(toolName, toolCallID, input)
	}
}

func (c *streamToolCallback) OnToolInputEnd(toolName string, toolCallID string, input map[string]interface{}) {
	c.sendEvent(&types.ToolEvent{
		Event:      types.StreamEventToolInputEnd,
		ToolName:   toolName,
		ToolCallID: toolCallID,
		State:      types.ToolStateRunning,
		Input:      input,
	})
	if c.userCallback != nil {
		c.userCallback.OnToolInputEnd(toolName, toolCallID, input)
	}
}

func (c *streamToolCallback) OnToolResult(toolName string, toolCallID string, output interface{}) {
	var duration time.Duration
	c.mu.Lock()
	if start, ok := c.toolCallState[toolCallID]; ok {
		duration = time.Since(start)
		delete(c.toolCallState, toolCallID)
	}
	c.mu.Unlock()

	c.sendEvent(&types.ToolEvent{
		Event:      types.StreamEventToolResult,
		ToolName:   toolName,
		ToolCallID: toolCallID,
		State:      types.ToolStateCompleted,
		Output:     output,
		Duration:   duration,
	})
	if c.userCallback != nil {
		c.userCallback.OnToolResult(toolName, toolCallID, output)
	}
}

func (c *streamToolCallback) OnToolError(toolName string, toolCallID string, err error) {
	var duration time.Duration
	errMsg := ""
	if err != nil {
		errMsg = err.Error()
	}
	c.mu.Lock()
	if start, ok := c.toolCallState[toolCallID]; ok {
		duration = time.Since(start)
		delete(c.toolCallState, toolCallID)
	}
	c.mu.Unlock()

	c.sendEvent(&types.ToolEvent{
		Event:      types.StreamEventToolError,
		ToolName:   toolName,
		ToolCallID: toolCallID,
		State:      types.ToolStateError,
		Error:      errMsg,
		Duration:   duration,
	})
	if c.userCallback != nil {
		c.userCallback.OnToolError(toolName, toolCallID, err)
	}
}

func (ae *AgentEngine) prepareToolCalls(toolCalls []types.ToolCall) ([]types.ToolCall, error) {
	if len(toolCalls) <= 1 {
		return toolCalls, nil
	}
	sorted, err := ae.sortToolCallsByDependencies(toolCalls)
	if err != nil {
		logger.LogError("prepareToolCalls", err, slog.String("phase", "sort_tool_calls"))
		sorted = toolCalls
	}
	cfg := ae.getConfig()
	if cfg != nil && cfg.MaxToolCallsPerIteration > 0 && len(sorted) > cfg.MaxToolCallsPerIteration {
		logger.Info("Capping tool calls per iteration", slog.Int("requested", len(sorted)), slog.Int("cap", cfg.MaxToolCallsPerIteration))
		sorted = sorted[:cfg.MaxToolCallsPerIteration]
	}
	return sorted, nil
}

func (ae *AgentEngine) buildToolCallResults(sortedToolCalls []types.ToolCall, exists []bool, results []stepResult, writeDir, logContext string) ([]types.ToolCallRequest, []types.ToolCallData) {
	toolCalls := make([]types.ToolCallRequest, 0, len(sortedToolCalls))
	intermediateSteps := make([]types.ToolCallData, 0, len(sortedToolCalls))
	for i, toolCall := range sortedToolCalls {
		name := toolCall.Function.Name
		args := toolCall.Function.Arguments
		if !exists[i] {
			errMsg := fmt.Sprintf("tool '%s' not found in available tools", name)
			intermediateSteps = append(intermediateSteps, toolCallData(name, args, toolCall.ID, toolCall.Type, errMsg))
			continue
		}
		r := results[i]
		if r.err != nil {
			if r.cached {
				logger.LogToolExecution(name, true, 0, slog.Bool("cached", true), slog.String("context", logContext))
			}
			errMsg := toolObservationError(r.err, name, r.cached, ae.getToolErrorMaxLen())
			logger.LogToolExecution(name, false, r.duration, slog.String("error", r.err.Error()), slog.Bool("cached", r.cached), slog.String("context", logContext))
			intermediateSteps = append(intermediateSteps, toolCallData(name, args, toolCall.ID, toolCall.Type, errMsg))
			continue
		}
		if r.cached {
			logger.LogToolExecution(name, true, 0, slog.Bool("cached", true), slog.String("context", logContext))
		} else {
			logger.LogToolExecution(name, true, r.duration, slog.Bool("cached", false), slog.String("context", logContext))
		}
		toolCalls = append(toolCalls, types.ToolCallRequest{
			Tool: name, ToolInput: args, ToolCallID: toolCall.ID, Type: toolCall.Type,
		})
		truncationLength := ae.getToolTruncationLength(name)
		sanitized := types.SanitizeToolResult(r.result, truncationLength)
		formatted := types.FormatToolResult(sanitized)
		header := ae.buildOutputHeader(toolCall, name, r, formatted)
		observation, _ := types.TruncateToolResult(formatted, truncationLength, writeDir, header)
		intermediateSteps = append(intermediateSteps, toolCallData(name, args, toolCall.ID, toolCall.Type, observation))
	}
	return toolCalls, intermediateSteps
}

// buildOutputHeader assembles the structured header for a tool observation.
// ExitCode is probed from Bash/command-style results (map with exit_code).
func (ae *AgentEngine) buildOutputHeader(toolCall types.ToolCall, name string, r stepResult, formatted string) types.OutputHeader {
	h := types.OutputHeader{
		ChunkID:        toolCall.ID,
		WallTime:       r.duration,
		OriginalBytes:  len(formatted),
		OriginalTokens: types.RoughTokenEstimate(formatted),
	}
	if lines := strings.Count(formatted, "\n"); lines > 0 {
		h.TotalLines = lines + 1
	}
	if m, ok := r.result.(map[string]interface{}); ok {
		if ec, ok := m["exit_code"]; ok {
			if code, ok := ec.(int); ok {
				h.ExitCode = &code
			}
		}
	}
	return h
}

func (ae *AgentEngine) getToolByName(name string) (types.Tool, bool) {
	ae.mu.RLock()
	defer ae.mu.RUnlock()
	if t, ok := ae.toolsMap[name]; ok {
		return t, true
	}
	for k, t := range ae.toolsMap {
		if strings.EqualFold(k, name) {
			return t, true
		}
	}
	return nil, false
}

func (ae *AgentEngine) runToolCallsByLayer(ctx context.Context, sortedToolCalls []types.ToolCall, timeout time.Duration) (exists []bool, results []stepResult) {
	return ae.runToolCallsByLayerIter(ctx, sortedToolCalls, timeout, -1)
}

// runToolCallsByLayerIter is runToolCallsByLayer with an iteration hint for
// tracing (Iteration=-1 when the caller has no meaningful iteration).
// toolConcurrencySafe reports whether a call may run alongside siblings in the
// same batch. Tools opt in via ConcurrencySafeProvider or Metadata; the default
// is a barrier (matching Claude Code's "custom tools run sequentially unless
// marked read-only").
func toolConcurrencySafe(tool types.Tool, args map[string]interface{}) bool {
	if tool == nil {
		return false
	}
	if p, ok := tool.(types.ConcurrencySafeProvider); ok {
		return p.IsConcurrencySafe(args)
	}
	return tool.Metadata().ConcurrencySafe
}

// toolCallJob is one prepared tool invocation dispatched to a worker goroutine.
type toolCallJob struct {
	idx        int
	iteration  int
	tool       types.Tool
	toolCallID string
	args       map[string]interface{}
	attempts   int
	retryDelay time.Duration
	callback   types.ToolCallback
	hooks      *hooks.Runner
}

func (ae *AgentEngine) runToolCallsByLayerIter(ctx context.Context, sortedToolCalls []types.ToolCall, timeout time.Duration, iteration int) (exists []bool, results []stepResult) {
	n := len(sortedToolCalls)
	tools := make([]types.Tool, n)
	exists = make([]bool, n)
	for i, tc := range sortedToolCalls {
		tools[i], exists[i] = ae.getToolByName(tc.Function.Name)
	}
	results = make([]stepResult, n)
	cfg := ae.getConfig()
	attempts := 1
	if cfg != nil && cfg.EnableToolRetry && cfg.RetryAttempts > 0 {
		attempts = cfg.RetryAttempts + 1
	}
	retryDelay := time.Second
	if cfg != nil && cfg.RetryDelay > 0 {
		retryDelay = cfg.RetryDelay
	}
	layers := ae.groupSortedToolCallsByLayer(sortedToolCalls)

	// Get callback for tool events
	ae.mu.RLock()
	callback := ae.toolCallback
	ae.mu.RUnlock()

	// Get hooks
	hookRunner := hooks.NewRunnerWithContext(ctx, ae.getHooks(), "", "")

	// Claude Code scheduling: read-only calls run concurrently, while mutating
	// calls (Write/Edit/Bash and custom tools without a read-only hint) are
	// barriers. Serialize a layer when it contains a barrier; otherwise run its
	// read-only calls concurrently up to the parallelism limit.
	limit := ae.getToolParallelismLimit()
	for _, layer := range layers {
		g, gctx := errgroup.WithContext(ctx)
		if layerLimit := layerParallelismLimit(tools, sortedToolCalls, exists, layer, limit); layerLimit > 0 {
			g.SetLimit(layerLimit)
		}
		for _, idx := range layer {
			if !exists[idx] {
				continue
			}
			tc := sortedToolCalls[idx]
			job := toolCallJob{
				idx:        idx,
				iteration:  iteration,
				tool:       tools[idx],
				toolCallID: tc.ID,
				args:       normalizeToolArgs(tc.Function.Arguments),
				attempts:   attempts,
				retryDelay: retryDelay,
				callback:   callback,
				hooks:      hookRunner,
			}
			g.Go(func() error {
				return ae.runToolCallJob(gctx, job, &results[job.idx])
			})
		}
		_ = g.Wait()
	}
	return exists, results
}

// layerParallelismLimit returns 1 when the layer contains a mutating call (a
// barrier), otherwise the configured parallelism limit.
func layerParallelismLimit(tools []types.Tool, calls []types.ToolCall, exists []bool, layer []int, limit int) int {
	for _, idx := range layer {
		if !exists[idx] {
			continue
		}
		if !toolConcurrencySafe(tools[idx], calls[idx].Function.Arguments) {
			return 1
		}
	}
	return limit
}

func normalizeToolArgs(args map[string]interface{}) map[string]interface{} {
	if args == nil {
		return make(map[string]interface{})
	}
	return args
}

func toolNoCache(tool types.Tool) bool {
	if meta := tool.Metadata(); meta.Extra != nil {
		if v, ok := meta.Extra["no_cache"].(bool); ok && v {
			return true
		}
	}
	return false
}

func (ae *AgentEngine) recordToolError(toolName, toolCallID string, iteration int, err error, durationMS int64) {
	ae.recordTrace(hooks.TraceEvent{
		Type:      traceToolError,
		Iteration: traceIterationPtr(iteration),
		Payload: traceToolErrorPayload{
			ToolName:   toolName,
			ToolCallID: toolCallID,
			Error:      err.Error(),
			DurationMS: durationMS,
		},
	})
}

func (ae *AgentEngine) recordToolResult(toolName, toolCallID string, iteration int, output interface{}, durationMS int64, cached bool) {
	ae.recordTrace(hooks.TraceEvent{
		Type:      traceToolResult,
		Iteration: traceIterationPtr(iteration),
		Payload: traceToolResultPayload{
			ToolName:   toolName,
			ToolCallID: toolCallID,
			Output:     output,
			DurationMS: durationMS,
			Cached:     cached,
		},
	})
}

// runToolCallJob executes one tool call: validation, cache lookup, execution
// with retry, and result/error recording. A non-nil error only unwinds the
// errgroup (turn cancellation); per-call failures are stored in slot.
func (ae *AgentEngine) runToolCallJob(gctx context.Context, job toolCallJob, slot *stepResult) error {
	start := time.Now()
	tool := job.tool
	args := job.args
	toolCallID := job.toolCallID
	callback := job.callback

	// context-trace: tool_call start recorded at dispatch (B2).
	ae.recordTrace(hooks.TraceEvent{
		Type:      traceToolCall,
		Iteration: traceIterationPtr(job.iteration),
		Payload: traceToolCallPayload{
			ToolName:    tool.Name(),
			ToolCallID:  toolCallID,
			Input:       args,
			StartWallMS: nowMillis(),
		},
	})

	// Emit tool call event and call OnBeforeToolCall hook
	if callback != nil {
		callback.OnToolCall(tool.Name(), toolCallID, args)
		callback.OnToolInputStart(tool.Name(), toolCallID, args)
	}
	job.hooks.BeforeToolCall(tool.Name(), args)

	if err := schema.ValidateInput(tool.Schema(), args, tool.Name()); err != nil {
		// Claude Code returns an error result for the failed call and still
		// executes its siblings. Record the error and let the batch continue;
		// only a cancelled turn unwinds the errgroup.
		*slot = stepResult{err: &types.FatalToolError{Err: err, Reason: "tool input validation failed"}, cached: false, duration: 0}
		ae.recordToolError(tool.Name(), toolCallID, job.iteration, err, 0)
		if callback != nil {
			callback.OnToolInputEnd(tool.Name(), toolCallID, args)
			callback.OnToolError(tool.Name(), toolCallID, err)
		}
		if gctx.Err() != nil {
			return gctx.Err()
		}
		return nil
	}

	noCache := toolNoCache(tool)
	canonicalName := tool.Name()

	if !noCache {
		if handled, err := ae.handleCachedToolResult(gctx, job, slot); handled {
			return err
		}
	}

	result, lastErr := ae.executeToolWithRetry(gctx, job)
	if lastErr == nil {
		*slot = stepResult{result: result, cached: false, duration: time.Since(start)}
		ae.recordToolResult(tool.Name(), toolCallID, job.iteration, result, time.Since(start).Milliseconds(), false)
		if !noCache {
			ae.setCachedToolResult(canonicalName, args, result, nil)
		}
		// A mutating tool (Write/Edit/Bash) invalidates previously cached
		// observations so a later Read cannot serve stale pre-write content.
		// Runs even for noCache tools.
		if toolInvalidatesCache(tool) {
			ae.InvalidateToolCache()
		}
		if callback != nil {
			callback.OnToolResult(tool.Name(), toolCallID, result)
		}
		job.hooks.AfterToolCall(tool.Name(), result, nil)
		return nil
	}

	*slot = stepResult{err: lastErr, cached: false, duration: time.Since(start)}
	ae.recordToolError(tool.Name(), toolCallID, job.iteration, lastErr, time.Since(start).Milliseconds())
	if callback != nil {
		callback.OnToolError(tool.Name(), toolCallID, lastErr)
	}
	job.hooks.AfterToolCall(tool.Name(), nil, lastErr)
	// Fatal errors (schema, user veto, loop) and retry exhaustion do not cancel
	// sibling calls; only a cancelled turn unwinds the batch.
	if isFatalToolError(lastErr) && gctx.Err() != nil {
		return gctx.Err()
	}
	return nil
}

// handleCachedToolResult reports a cache hit in slot. handled is false when
// there is no cached result (the caller executes normally).
func (ae *AgentEngine) handleCachedToolResult(gctx context.Context, job toolCallJob, slot *stepResult) (handled bool, err error) {
	tool := job.tool
	toolResult, cachedErr, cached := ae.getCachedToolResult(tool.Name(), job.args)
	if !cached {
		return false, nil
	}
	*slot = stepResult{result: toolResult, err: cachedErr, cached: true, duration: 0}
	if job.callback != nil {
		job.callback.OnToolInputEnd(tool.Name(), job.toolCallID, job.args)
		job.callback.OnToolResult(tool.Name(), job.toolCallID, toolResult)
	}
	// A cached fatal error (e.g. a rejected approval cached by an earlier
	// nonFatal wrap) must not be swallowed as a cached "error result":
	// nonFatalTool would convert it to {ok:false} and the model would retry the
	// vetoed tool. Unwind like the fresh-execution fatal path. (P4.2)
	if cachedErr != nil && isFatalToolError(cachedErr) {
		ae.recordToolError(tool.Name(), job.toolCallID, job.iteration, cachedErr, 0)
		if job.callback != nil {
			job.callback.OnToolError(tool.Name(), job.toolCallID, cachedErr)
		}
		// A denied/fatal cached call must not cancel siblings.
		if gctx.Err() != nil {
			return true, gctx.Err()
		}
		return true, nil
	}
	// context-trace: cached hit is a normal tool_result path
	// (B2 — cache is the common case, must not be missed).
	ae.recordToolResult(tool.Name(), job.toolCallID, job.iteration, toolResult, 0, true)
	return true, nil
}

// executeToolWithRetry runs the tool, retrying retryable errors up to
// job.attempts. Fatal errors stop retries immediately.
func (ae *AgentEngine) executeToolWithRetry(gctx context.Context, job toolCallJob) (interface{}, error) {
	var lastErr error
	for attempt := 0; attempt < job.attempts; attempt++ {
		select {
		case <-gctx.Done():
			return nil, gctx.Err()
		default:
		}
		// Emit running state
		if job.callback != nil && attempt == 0 {
			job.callback.OnToolInputEnd(job.tool.Name(), job.toolCallID, job.args)
		}
		toolTimeout := ae.getToolTimeout(job.tool.Name(), job.args)
		result, err := ae.executeToolCallWithTimeout(gctx, job.tool, job.toolCallID, job.args, toolTimeout)
		if err == nil {
			return result, nil
		}
		lastErr = err
		// Fatal errors (schema, user veto, loop) are not retryable, but they do
		// not cancel sibling calls: each call gets its own result.
		if isFatalToolError(err) {
			return nil, err
		}
		if attempt < job.attempts-1 && errors.IsRetryable(err) {
			timer := time.NewTimer(job.retryDelay)
			select {
			case <-gctx.Done():
				timer.Stop()
				return nil, lastErr
			case <-timer.C:
			}
		} else {
			break
		}
	}
	return nil, lastErr
}

func (ae *AgentEngine) enrichContextWithConfig(ctx context.Context) (context.Context, context.CancelFunc) {
	config := ae.getConfig()
	if ctx == nil {
		ctx = context.Background()
	}
	timeout := time.Duration(0)
	if config != nil {
		timeout = config.Timeout
	}
	if timeout > 0 {
		ctx, cancel := context.WithTimeout(ctx, timeout)
		return ae.addConfigValuesToContext(ctx), cancel
	}
	return ae.addConfigValuesToContext(ctx), func() {}
}

func (ae *AgentEngine) addConfigValuesToContext(ctx context.Context) context.Context {
	config := ae.getConfig()
	if config == nil {
		return ctx
	}
	if config.Temperature > 0 {
		ctx = context.WithValue(ctx, types.ContextKeyTemperature, config.Temperature)
	}
	if n := config.EffectiveMaxCompletionTokens(); n > 0 {
		ctx = context.WithValue(ctx, types.ContextKeyMaxCompletionTokens, n)
	}
	if config.TopP > 0 {
		ctx = context.WithValue(ctx, types.ContextKeyTopP, config.TopP)
	}
	return ctx
}

func memoryOutputMap(result *types.AgentResult, allIntermediate []types.ToolCallData) map[string]interface{} {
	if result == nil {
		return map[string]interface{}{"output": ""}
	}
	m := map[string]interface{}{"output": result.Output}
	steps := result.IntermediateSteps
	if len(allIntermediate) > 0 {
		steps = allIntermediate
	}
	if len(steps) > 0 {
		m["intermediate_steps"] = steps
	}
	return m
}

func (ae *AgentEngine) saveToMemoryAndMaybeCompress(ctx context.Context, inputMap, outputMap map[string]interface{}) {
	if ae.memory == nil {
		return
	}
	if err := ae.memory.SaveContext(ctx, inputMap, outputMap); err != nil {
		logger.LogError("saveToMemoryAndMaybeCompress", err, slog.String("phase", "save_context"))
		return
	}
	config := ae.getConfig()
	if config == nil || !config.EnableMemoryCompress {
		return
	}
	compressThreshold := config.MemoryCompressThreshold
	compactTurns := config.CompactAfterTurns
	if compressThreshold <= 0 && compactTurns <= 0 {
		return
	}

	// context-trace: memory_save (evidence for eval accounting).
	role := ""
	if v, ok := inputMap["role"].(string); ok {
		role = v
	}
	ae.recordTrace(hooks.TraceEvent{
		Type: traceMemorySave,
		Payload: traceMemorySavePayload{
			InputRole:         role,
			CompressTriggered: false,
		},
	})

	byTurn := false
	if compactTurns > 0 {
		n := ae.memoryCompletedTurns.Add(1)
		if int(n) >= compactTurns {
			byTurn = true
			ae.memoryCompletedTurns.Store(0)
		}
	}

	stored := 0
	if ctr, ok := ae.memory.(interface {
		StoredMessageCount(context.Context) (int, error)
	}); ok {
		n, err := ctr.StoredMessageCount(ctx)
		if err != nil {
			logger.LogError("saveToMemoryAndMaybeCompress", err, slog.String("phase", "stored_message_count"))
			return
		}
		stored = n
	} else {
		history, err := ae.memory.GetChatHistory(ctx)
		if err != nil {
			logger.LogError("saveToMemoryAndMaybeCompress", err, slog.String("phase", "chat_history_gate"))
			return
		}
		stored = len(history)
	}

	byCount := compressThreshold > 0 && stored > compressThreshold
	if !byTurn && !byCount {
		return
	}

	keepWindow := compressKeepWindow(config)

	ae.mu.RLock()
	llm := ae.model
	mem := ae.memory
	observer := ae.compactionObserver
	ae.mu.RUnlock()
	if llm == nil {
		return
	}
	reason := "threshold"
	if byTurn && !byCount {
		reason = "compact_after_turns"
	}
	if byTurn && byCount {
		reason = "threshold_and_turns"
	}
	// Register the compression with the engine's async tracker so Close/Wait
	// can drain it before the memory provider is released. A closed engine
	// refuses new compression instead of starting work past shutdown.
	ae.async.launch(func(baseCtx context.Context) {
		defer func() {
			if r := recover(); r != nil {
				logger.LogError("saveToMemoryAndMaybeCompress", fmt.Errorf("panic in compress memory async: %v", r))
			}
		}()
		ae.memoryCompressMu.Lock()
		defer ae.memoryCompressMu.Unlock()
		dt := config.Timeout
		if dt <= 0 {
			dt = 10 * time.Minute
		} else if dt < 2*time.Minute {
			dt = 2 * time.Minute
		}
		// Derive from the engine parent context: it outlives the turn (like the
		// old context.Background) but Close cancels it so a provider aborts
		// promptly instead of being waited out on shutdown.
		compressCtx, cancel := context.WithTimeout(baseCtx, dt)
		defer cancel()
		if err := mem.CompressMemory(compressCtx, llm, keepWindow); err != nil {
			logger.LogError("saveToMemoryAndMaybeCompress", err, slog.String("phase", "compress_memory_async"))
		} else {
			result := ae.buildCompactResult(compressCtx, mem, stored, true)
			logger.Info("Memory compressed successfully",
				slog.String("reason", reason),
				slog.Int("stored_message_count", stored),
				slog.Int("keep_window", keepWindow))
			if observer != nil {
				observer(reason, *result)
			}
		}
	})
}

// ==================== Core Execution Methods ====================

// Execute executes the agent task (supports multi-round iteration)
// Processes user input with tool calling and multi-round iteration, returning the complete execution result
// Parameters:
//   - ctx: context for cancellation
//   - input: user input
//   - previousRequests: previous tool call request history
//
// Returns:
//   - execution result containing output, tool calls, and intermediate steps
//   - error information
func (ae *AgentEngine) Execute(ctx context.Context, input types.AgentInput, previousRequests []types.ToolCallData) (*types.AgentResult, error) {
	if !ae.isRunning.CompareAndSwap(false, true) {
		return nil, errors.EC_AGENT_BUSY
	}

	defer ae.isRunning.Store(false)

	// Add execution tracking
	startTime := time.Now()
	logger.LogExecution("Execute", 0, "Starting agent execution",
		slog.String("input", types.TruncateString(input.String(), 100)),
		slog.Int("previousRequests", len(previousRequests)))

	if err := ae.waitRateLimit(ctx); err != nil {
		logger.LogError("Execute", err, slog.String("phase", "rate_limit"))
		return nil, errors.NewError(errors.EC_SYSTEM_OVERLOAD.Code, "rate limit exceeded").Wrap(err)
	}

	messages, err := ae.prepareMessages(ctx, input, previousRequests)
	if err != nil {
		logger.LogError("Execute", err, slog.String("phase", "prepare_messages"))
		return nil, errors.NewError(errors.EC_PREPARE_MESSAGES_FAILED.Code, errors.EC_PREPARE_MESSAGES_FAILED.Message).Wrap(err)
	}

	var finalResult *types.AgentResult
	iteration := 0
	maxIterations := ae.getMaxIterations()
	finalResult = &types.AgentResult{Output: ""}
	totalUsage := types.Usage{}
	config := ae.getConfig()
	doomThreshold := 0
	var onDoomLoop func(string, map[string]interface{}) bool
	if config != nil {
		doomThreshold = config.DoomLoopThreshold
		onDoomLoop = config.OnDoomLoop
	}
	var doomState doomLoopState
	var allIntermediateSteps []types.ToolCallData
	var hitDoomBlock bool
	var maxIterStop bool
	for iteration < maxIterations {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		default:
		}

		logger.LogExecution("Execute", iteration, fmt.Sprintf("Starting iteration %d/%d", iteration+1, maxIterations))

		result, continueIterating, err := ae.executeIteration(ctx, messages, iteration)
		if err != nil {
			logger.LogError("Execute", err, slog.Int("iteration", iteration+1))
			return nil, errors.NewError(errors.EC_ITERATION_FAILED.Code, fmt.Sprintf("iteration %d failed", iteration+1)).Wrap(err)
		}

		totalUsage.PromptTokens += result.Usage.PromptTokens
		totalUsage.CompletionTokens += result.Usage.CompletionTokens
		totalUsage.TotalTokens += result.Usage.TotalTokens
		totalUsage.CachedTokens += result.Usage.CachedTokens
		totalUsage.CacheCreationTokens += result.Usage.CacheCreationTokens
		totalUsage.ReasoningTokens += result.Usage.ReasoningTokens
		finalResult = result
		finalResult.Usage = totalUsage
		allIntermediateSteps = append(allIntermediateSteps, result.IntermediateSteps...)

		if !continueIterating || len(result.IntermediateSteps) == 0 {
			logger.LogExecution("Execute", iteration, "Execution completed, no more tool calls")
			break
		}

		doomState.appendSteps(result.IntermediateSteps)
		if doomState.shouldStop(doomThreshold, onDoomLoop) {
			logger.LogExecution("Execute", iteration, "Doom loop detected, stopping")
			hitDoomBlock = true
			break
		}

		messages = ae.buildNextMessages(messages, result)
		if iteration+1 >= maxIterations {
			maxIterStop = true
		}
		iteration++

		// 迭代之间的额外等待。旧实现硬编码 100ms，而模型/网络本身延迟远大于此，
		// 这段等待没有可观测收益，只是把几十轮工具往返的墙钟时间白白拉长。
		// 现在由 AgentConfig.IterationDelay 决定：0 = 不等待（默认），
		// 负值保留旧的 100ms 行为以兼容需要节流的调用方。
		if iteration < maxIterations {
			logger.LogExecution("Execute", iteration, "Preparing next iteration")
			if d := ae.iterationDelay(); d > 0 {
				time.Sleep(d)
			}
		} else {
			logger.LogExecution("Execute", iteration, "Reached maximum iterations")
		}
	}

	if iteration >= maxIterations {
		logger.LogExecution("Execute", iteration, fmt.Sprintf("Reached maximum iteration limit: %d", maxIterations))
	}

	executionTime := time.Since(startTime)
	outputLength := 0
	if finalResult != nil {
		outputLength = len(finalResult.Output)
	}
	logger.LogExecution("Execute", 0, "Agent execution completed successfully",
		slog.Duration("total_duration", executionTime),
		slog.Int("total_iterations", iteration+1),
		slog.Int("output_length", outputLength))

	if finalResult != nil {
		switch {
		case hitDoomBlock:
			finalResult.StopCause = types.AgentStopCauseDoomLoop
		case maxIterStop:
			finalResult.StopCause = types.AgentStopCauseMaxIterations
		}
	}

	if ae.memory != nil && finalResult != nil {
		chatRole := "user"
		if c := ae.getConfig(); c != nil && c.ChatMessageRole != "" {
			chatRole = c.ChatMessageRole
		}
		ae.saveToMemoryAndMaybeCompress(ctx, map[string]interface{}{
			"input": input.String(), "role": chatRole, "parts": input.Parts,
		}, memoryOutputMap(finalResult, allIntermediateSteps))
	}

	if finalResult != nil {
		ae.recordTrace(hooks.TraceEvent{
			Type: traceTurnEnd,
			Payload: traceTurnEndPayload{
				Output:     finalResult.Output,
				Usage:      finalResult.Usage,
				Iterations: iteration + 1,
				StopCause:  finalResult.StopCause,
				WallMS:     time.Since(startTime).Milliseconds(),
			},
		})
		if t := ae.getTracer(); t != nil {
			_ = t.Flush()
		}
	}

	return finalResult, nil
}

// ExecuteStream executes the agent task with streaming (supports multi-round iteration)
// Processes user input with real-time streaming output and multi-round tool calling
// Parameters:
//   - ctx: context for cancellation
//   - input: user input
//   - previousRequests: previous tool call request history
//
// Returns:
//   - streaming result channel for real-time content delivery during execution
//   - error information (only during initialization)
func (ae *AgentEngine) ExecuteStream(ctx context.Context, input types.AgentInput, previousRequests []types.ToolCallData) (<-chan types.StreamResult, error) {
	if !ae.isRunning.CompareAndSwap(false, true) {
		return nil, errors.EC_AGENT_BUSY
	}

	resultChan := make(chan types.StreamResult, ae.getStreamBufferSize())

	// Set result sender for tool events. It must honor the caller's turn ctx
	// (NOT ae.ctx, which is the engine-lifetime ctx and is never cancelled by
	// ExecuteStream): when the channel is full the send blocks so tool events
	// are never silently dropped, and it unblocks when the turn is cancelled so
	// a stuck consumer (stopped range / slow UI) cannot deadlock the engine.
	turnCtx := ctx
	ae.mu.Lock()
	ae.resultSender = func(result types.StreamResult) {
		select {
		case resultChan <- result:
		case <-turnCtx.Done():
		case <-ae.ctx.Done():
		}
	}
	ae.mu.Unlock()

	// Create wrapped tool callback that sends events to stream
	userCallback := ae.toolCallback
	var wrappedCallback *streamToolCallback
	if userCallback != nil || ae.resultSender != nil {
		wrappedCallback = newStreamToolCallback(userCallback, ae.resultSender)
		ae.mu.Lock()
		ae.toolCallback = wrappedCallback
		ae.mu.Unlock()
	}

	go func() {
		// Create hooks runner
		ae.mu.RLock()
		hookRunner := hooks.NewRunnerWithContext(ctx, ae.hooks, "", "")
		ae.mu.RUnlock()

		defer func() {
			// Clear result sender and restore original callback
			ae.mu.Lock()
			ae.resultSender = nil
			if userCallback != nil {
				ae.toolCallback = userCallback
			} else {
				ae.toolCallback = nil
			}
			ae.mu.Unlock()

			// Close stream callback to clean up resources
			if wrappedCallback != nil {
				wrappedCallback.Close()
			}

			close(resultChan)
			ae.isRunning.Store(false)
		}()

		startTime := time.Now()
		logger.LogExecution("ExecuteStream", 0, "Starting stream execution", slog.String("input", types.TruncateString(input.String(), 100)), slog.Int("previousRequests", len(previousRequests)))

		// context-trace: turn_start before OnBeforeStart (review B1 — a hook
		// failure must still leave a turn_start record).
		ae.recordTrace(hooks.TraceEvent{
			Type: traceTurnStart,
			Payload: traceTurnStartPayload{
				Input:           input,
				Model:           ae.getModelName(),
				SystemPromptLen: len(ae.getSystemMessage()),
				MaxIterations:   ae.getMaxIterations(),
				ToolNames:       ae.getToolNames(),
			},
		})

		// Call OnBeforeStart hook
		if err := hookRunner.BeforeStart(&input); err != nil {
			logger.LogError("ExecuteStream", err, slog.String("phase", "on_before_start"))
			sendStreamResult(ctx, resultChan, types.StreamResult{
				Type:  "error",
				Error: errors.NewError(errors.EC_HOOK_FAILED.Code, "hook OnBeforeStart failed").Wrap(err),
			})
			return
		}

		if err := ae.waitRateLimit(ctx); err != nil {
			logger.LogError("ExecuteStream", err, slog.String("phase", "rate_limit"))
			sendStreamResult(ctx, resultChan, types.StreamResult{
				Type:  "error",
				Error: errors.NewError(errors.EC_SYSTEM_OVERLOAD.Code, "rate limit exceeded").Wrap(err),
			})
			return
		}

		defer func() {
			if r := recover(); r != nil {
				logger.LogError("ExecuteStream", fmt.Errorf("panic recovered: %v", r))
				hookRunner.OnError(fmt.Errorf("panic: %v", r))
				sendStreamResult(ctx, resultChan, types.StreamResult{
					Type:  "error",
					Error: errors.NewError(errors.EC_STREAM_PANIC.Code, "panic in stream execution").Wrap(fmt.Errorf("%v", r)),
				})
			}
		}()

		// Prepare initial messages
		messages, err := ae.prepareMessages(ctx, input, previousRequests)
		if err != nil {
			logger.LogError("ExecuteStream", err, slog.String("phase", "prepare_messages"))
			sendStreamResult(ctx, resultChan, types.StreamResult{
				Type:      "error",
				Error:     errors.NewError(errors.EC_PREPARE_MESSAGES_FAILED.Code, "failed to prepare messages").Wrap(err),
				StopCause: types.StopCauseFromChatError(err),
			})
			return
		}

		// Stream iterative execution
		ae.executeStreamWithIterations(ctx, messages, resultChan)

		logger.LogExecution("ExecuteStream", 0, "Stream execution completed", slog.Duration("total_duration", time.Since(startTime)))
	}()

	return resultChan, nil
}

// prepareMessages prepares messages
// Builds a complete message list including system messages, chat history, tool call context, and user input
// Parameters:
//   - ctx: context
//   - input: user input
//   - previousRequests: previous tool call requests
//
// Returns:
//   - built message list
//   - error information
func (ae *AgentEngine) prepareMessages(ctx context.Context, input types.AgentInput, previousRequests []types.ToolCallData) ([]types.Message, error) {
	var history []types.Message
	var historyErr error
	if ae.memory != nil {
		history, historyErr = ae.memory.GetChatHistory(ctx)
		if historyErr != nil {
			return nil, errors.NewError(errors.EC_MEMORY_HISTORY_FAILED.Code, errors.EC_MEMORY_HISTORY_FAILED.Message).Wrap(historyErr)
		}
	}

	config := ae.getConfig()
	prevMsgs := 0
	if len(previousRequests) > 0 {
		prevMsgs = 1 + len(previousRequests)
	}
	systemMessage := ""
	if config != nil {
		systemMessage = config.EffectiveSystemMessageForSession(ae.SessionID())
	}
	estimatedSize := 1 + len(history) + prevMsgs
	if systemMessage != "" {
		estimatedSize++
	}

	messages := make([]types.Message, 0, estimatedSize)

	if systemMessage != "" {
		messages = append(messages, types.Message{
			Role:    "system",
			Content: systemMessage,
		})
	}

	// 压缩摘要：若 memory 实现了可选 GetSummary 接口，读出摘要字符串。
	// 注入位置取决于 CompactionPrefix：
	//   - 关闭（默认）：维持现状 —— 作为 system 消息插在 system 之后、history
	//     之前（R3 语义：L1 记忆在前、摘要在后）。
	//   - 开启：不再头部注入（避免双摘要，评审 R1），摘要作为独立 assistant
	//     消息放在 history 尾部之后、previousRequests 之前 —— 不进 system
	//     拼接，保 prompt-cache 段1/段2（B2）；参与三段式 trim 时若被折进
	//     mid 摘要则不再单独注入。
	hasSummary := false
	var summaryStr string
	if ae.memory != nil {
		if gs, ok := ae.memory.(interface {
			GetSummary(context.Context) (string, error)
		}); ok {
			if summary, sErr := gs.GetSummary(ctx); sErr == nil && summary != "" {
				hasSummary = true
				summaryStr = summary
			}
		}
	}

	compactionEnabled := config != nil && config.CompactionPrefix

	// CompactionPrefix 关闭：头部 system 摘要注入，与现状逐字节一致。
	if !compactionEnabled && hasSummary {
		messages = append(messages, types.Message{
			Role:    "system",
			Content: "Previous conversation summary:\n" + summaryStr,
		})
	}

	budgetCap := 0
	budgetTrim := false
	if config != nil {
		if config.MaxBudgetTokens > 0 {
			budgetCap = config.MaxBudgetTokens
			budgetTrim = true
		}
		if config.RemainPromptTokens != nil {
			if r := config.RemainPromptTokens(); r >= 0 {
				budgetTrim = true
				if budgetCap > 0 {
					budgetCap = min(budgetCap, r)
				} else {
					budgetCap = r
				}
			}
		}
	}

	summaryFolded := false
	beforeCount := len(history)
	trimmed := false
	if compactionEnabled && budgetTrim {
		// 三段式 trim：保头（缓存锚）+ 压缩中间（SummaryGenerator）+ 保尾。
		// existingSummary 折进摘要，避免跨多次压缩的累积摘要丢失（R3）。
		history, summaryFolded = trimHistoryToTokenBudgetCompactionCtx(
			ctx, history, budgetCap, config, ae.getCompactionOptions(), summaryStr, previousRequests, input, &ae.compactionCache)
		trimmed = true
	} else if budgetTrim {
		history = trimHistoryToTokenBudget(history, budgetCap, config, previousRequests, input)
		trimmed = true
	}
	history = repairLLMMessageToolOrdering(history)
	if trimmed {
		// context-trace: compaction event (evidence for eval accounting).
		mode := "tail_only"
		if compactionEnabled {
			mode = "three_phase"
		}
		ae.recordTrace(hooks.TraceEvent{
			Type: traceCompaction,
			Payload: traceCompactionPayload{
				BeforeCount:   beforeCount,
				AfterCount:    len(history),
				BudgetTokens:  budgetCap,
				SummaryFolded: summaryFolded,
				HasSummary:    hasSummary,
				Mode:          mode,
			},
		})
	}

	if len(history) > 0 {
		messages = append(messages, history...)
	}

	// CompactionPrefix 开启：摘要（assistant）追加在 history 之后、
	// previousRequests 之前（未折进三段式 trim 时）。
	if compactionEnabled && hasSummary && !summaryFolded {
		messages = append(messages, summaryMessage(summaryStr))
	}

	if len(previousRequests) > 0 {
		messages = append(messages, types.MessagesFromToolSteps("", previousRequests)...)
	}

	messages = append(messages, input.ToMessage("user"))

	return messages, nil
}

// repairLLMMessageToolOrdering fixes history after token trim or DB compress: drops leading orphan tools,
// drops tools not after an assistant with tool_calls, and strips tool_calls (and following partial tool
// block) when not every tool_call_id has a matching tool message (OpenAI 400 otherwise).
func repairLLMMessageToolOrdering(history []types.Message) []types.Message {
	if len(history) == 0 {
		return history
	}
	i := 0
	for i < len(history) && strings.EqualFold(history[i].Role, "tool") {
		i++
	}
	history = history[i:]
	if len(history) == 0 {
		return history
	}
	out := make([]types.Message, 0, len(history))
	k := 0
	for k < len(history) {
		m := history[k]
		if !strings.EqualFold(m.Role, "assistant") || len(m.ToolCalls) == 0 {
			if strings.EqualFold(m.Role, "tool") {
				if len(out) == 0 {
					k++
					continue
				}
				prev := out[len(out)-1]
				if !strings.EqualFold(prev.Role, "assistant") || len(prev.ToolCalls) == 0 {
					k++
					continue
				}
			}
			out = append(out, m)
			k++
			continue
		}
		need := make(map[string]struct{})
		for _, tc := range m.ToolCalls {
			if tc.ID != "" {
				need[tc.ID] = struct{}{}
			}
		}
		if len(need) == 0 {
			mm := m
			mm.ToolCalls = nil
			out = append(out, mm)
			k++
			continue
		}
		tEnd := k + 1
		for tEnd < len(history) && strings.EqualFold(history[tEnd].Role, "tool") {
			tEnd++
		}
		toolRun := history[k+1 : tEnd]
		got := make(map[string]struct{})
		for _, t := range toolRun {
			if t.ToolCallID != "" {
				if _, ok := need[t.ToolCallID]; ok {
					got[t.ToolCallID] = struct{}{}
				}
			}
		}
		complete := true
		for id := range need {
			if _, ok := got[id]; !ok {
				complete = false
				break
			}
		}
		if !complete {
			mm := m
			mm.ToolCalls = nil
			out = append(out, mm)
			k = tEnd
			continue
		}
		out = append(out, m)
		out = append(out, toolRun...)
		k = tEnd
	}
	return out
}

// executeIteration executes a single iteration
// Processes one round of LLM calling and tool execution, supporting caching and error handling
// Parameters:
//   - ctx: context for cancellation
//   - messages: current round messages
//   - iteration: current iteration index
//
// Returns:
//   - execution result
//   - whether to continue iteration
//   - error information
func (ae *AgentEngine) executeIteration(ctx context.Context, messages []types.Message, iteration int) (*types.AgentResult, bool, error) {
	messages = repairToolPairing(messages)
	ae.mu.RLock()
	tools := ae.tools
	toolExecutionTimeout := time.Duration(0)
	if ae.config != nil {
		toolExecutionTimeout = ae.config.ToolExecutionTimeout
	}
	ae.mu.RUnlock()
	maxIterations := ae.getMaxIterations()
	ctx, cancel := ae.enrichContextWithConfig(ctx)
	defer cancel()
	startTime := time.Now()
	logger.LogExecution("executeIteration", iteration, fmt.Sprintf("Starting iteration %d/%d", iteration+1, maxIterations))

	if ae.model == nil {
		return nil, false, errors.NewError(errors.EC_LLM_CALL_FAILED.Code, "LLM model provider is nil")
	}

	// context-trace: llm_call before the model call (messages captured here),
	// llm_call_end after with usage/duration.
	toolNames := make([]string, 0, len(tools))
	for _, t := range tools {
		toolNames = append(toolNames, t.Name())
	}
	estIn := 0
	for _, m := range messages {
		estIn += types.RoughTokensForMessage(m)
	}
	ae.recordTrace(hooks.TraceEvent{
		Type:      traceLLMCall,
		Iteration: traceIterationPtr(iteration),
		Payload: traceLLMCallPayload{
			Messages:    messages,
			Tools:       toolNames,
			EstTokensIn: estIn,
		},
	})

	llmStart := time.Now()
	response, err := ae.chatWithToolsRetry(ctx, messages, tools)
	if err != nil {
		ae.recordTrace(hooks.TraceEvent{
			Type:      traceLLMCallEnd,
			Iteration: traceIterationPtr(iteration),
			Payload: traceLLMCallEndPayload{
				DurationMS: time.Since(llmStart).Milliseconds(),
				HasError:   true,
				Error:      err.Error(),
			},
		})
		logger.LogError("executeIteration", err, slog.Int("iteration", iteration))
		return nil, false, errors.NewError(errors.EC_CHAT_FAILED.Code, "failed to chat with tools").Wrap(err)
	}

	toolCallRequests := make([]types.ToolCallRequest, 0, len(response.ToolCalls))
	for _, tc := range response.ToolCalls {
		toolCallRequests = append(toolCallRequests, types.ToolCallRequest{
			Tool:       tc.Function.Name,
			ToolInput:  tc.Function.Arguments,
			ToolCallID: tc.ID,
			Type:       tc.Type,
		})
	}
	ae.recordTrace(hooks.TraceEvent{
		Type:      traceLLMCallEnd,
		Iteration: traceIterationPtr(iteration),
		Payload: traceLLMCallEndPayload{
			Usage:      response.Usage,
			DurationMS: time.Since(llmStart).Milliseconds(),
			OutputLen:  len(response.Content),
			ToolCalls:  toolCallRequests,
		},
	})

	result := &types.AgentResult{
		Output: response.Content,
		Usage:  response.Usage,
	}

	// Handle tool calls
	if len(response.ToolCalls) > 0 {
		logger.Info("LLM requested tool calls",
			slog.Int("tool_count", len(response.ToolCalls)),
			slog.Int("iteration", iteration+1))

		if iteration+1 >= maxIterations {
			logger.Info("Reached maximum iterations, skipping tool execution",
				slog.Int("iteration", iteration+1),
				slog.Int("max_iterations", maxIterations))
			return result, false, nil
		}

		sortedToolCalls, _ := ae.prepareToolCalls(response.ToolCalls)
		exists, results := ae.runToolCallsByLayerIter(ctx, sortedToolCalls, toolExecutionTimeout, iteration)
		cfg := ae.getConfig()
		writeDir := ""
		if cfg != nil {
			writeDir = cfg.ToolResultWriteDir
		}
		toolCalls, intermediateSteps := ae.buildToolCallResults(sortedToolCalls, exists, results, writeDir, "")

		result.ToolCalls = toolCalls
		result.IntermediateSteps = intermediateSteps

		// Log iteration completion information
		logger.LogExecution("executeIteration", iteration,
			fmt.Sprintf("Iteration %d completed with %d tool calls", iteration+1, len(toolCalls)),
			slog.Int("tool_calls", len(toolCalls)),
			slog.Duration("duration", time.Since(startTime)))

		// question 工具哨兵 → 结束本轮（回答会作为新输入回流，question-reflow §2.1）。
		if hasQuestionSentinel(ctx, intermediateSteps) {
			return result, false, nil
		}

		return result, len(intermediateSteps) > 0, nil
	}

	logger.LogExecution("executeIteration", iteration, fmt.Sprintf("Iteration %d completed with no tool calls", iteration+1))
	return result, false, nil
}

// executeStreamWithIterations executes streaming iterations (supports multi-round tool calling)
func (ae *AgentEngine) executeStreamWithIterations(ctx context.Context, initialMessages []types.Message, resultChan chan<- types.StreamResult) {
	messages := initialMessages
	finalResult := &types.AgentResult{}
	turnStartTime := time.Now()
	maxIterations := ae.getMaxIterations()
	estimatedToolCalls := maxIterations * 3
	toolCalls := make([]types.ToolCallRequest, 0, estimatedToolCalls)
	intermediateSteps := make([]types.ToolCallData, 0, estimatedToolCalls)
	config := ae.getConfig()
	doomThreshold := 0
	var onDoomLoop func(string, map[string]interface{}) bool
	if config != nil {
		doomThreshold = config.DoomLoopThreshold
		onDoomLoop = config.OnDoomLoop
	}
	var doomState doomLoopState
	var iteration int
	var hitDoom bool
	var lastHasMore bool
	overflowRetried := false

	// Get hooks
	hookRunner := hooks.NewRunnerWithContext(ctx, ae.getHooks(), "", "")

	for iteration = 0; iteration < maxIterations; iteration++ {
		// Call OnBeforeIteration hook
		if err := hookRunner.BeforeIteration(iteration); err != nil {
			logger.LogError("executeStreamWithIterations", err, slog.Int("iteration", iteration+1), slog.String("phase", "on_before_iteration"))
		}

		select {
		case <-ctx.Done():
			hookRunner.OnError(ctx.Err())
			sendStreamResult(ctx, resultChan, types.StreamResult{
				Type:      "error",
				Error:     ctx.Err(),
				StopCause: types.StopCauseFromChatError(ctx.Err()),
			})
			return
		default:
		}

		iterationStartTime := time.Now()
		logger.LogExecution("executeStreamWithIterations", iteration,
			fmt.Sprintf("Starting streaming iteration %d/%d", iteration+1, maxIterations))

		iterationResult, hasMore, err := ae.executeStreamIteration(ctx, messages, resultChan, iteration)
		if err != nil && !overflowRetried && isContextOverflowError(err) {
			overflowRetried = true
			logger.LogExecution("executeStreamWithIterations", iteration,
				"Context overflow; compacting memory and retrying once")
			if _, cerr := ae.CompactMemory(ctx); cerr != nil {
				logger.LogError("executeStreamWithIterations", cerr, slog.String("phase", "compact_after_overflow"))
			}
			if trimmed := trimMessagesForOverflow(messages, 10); len(trimmed) < len(messages) {
				messages = trimmed
				iteration-- // retry the same iteration
				continue
			}
		}
		if err != nil {
			logger.LogError("executeStreamWithIterations", err, slog.Int("iteration", iteration+1))
			hookRunner.OnError(err)
			sendStreamResult(ctx, resultChan, types.StreamResult{
				Type:      "error",
				Error:     errors.NewError(errors.EC_STREAM_ITERATION_FAILED.Code, fmt.Sprintf("iteration %d failed", iteration+1)).Wrap(err),
				StopCause: types.StopCauseFromChatError(err),
			})
			return
		}
		lastHasMore = hasMore

		finalResult.Output = iterationResult.Output
		finalResult.Usage.PromptTokens += iterationResult.Usage.PromptTokens
		finalResult.Usage.CompletionTokens += iterationResult.Usage.CompletionTokens
		finalResult.Usage.TotalTokens += iterationResult.Usage.TotalTokens
		finalResult.Usage.CachedTokens += iterationResult.Usage.CachedTokens
		finalResult.Usage.CacheCreationTokens += iterationResult.Usage.CacheCreationTokens
		toolCalls = append(toolCalls, iterationResult.ToolCalls...)
		intermediateSteps = append(intermediateSteps, iterationResult.IntermediateSteps...)

		// Call OnAfterIteration hook
		hookRunner.AfterIteration(iteration, iterationResult)

		if !hasMore {
			logger.LogExecution("executeStreamWithIterations", iteration,
				"Streaming execution completed",
				slog.Int("total_iterations", iteration+1),
				slog.Duration("iteration_duration", time.Since(iterationStartTime)))
			break
		}

		doomState.appendSteps(iterationResult.IntermediateSteps)
		if doomState.shouldStop(doomThreshold, onDoomLoop) {
			logger.LogExecution("executeStreamWithIterations", iteration, "Doom loop detected, stopping")
			hitDoom = true
			break
		}

		if iteration+1 < maxIterations {
			logger.LogExecution("executeStreamWithIterations", iteration, "Preparing next iteration messages")
			messages = ae.buildNextMessages(messages, iterationResult)
		} else {
			logger.LogExecution("executeStreamWithIterations", iteration, "Reached maximum iterations")
		}
	}

	// Set final result's tool calls and intermediate steps
	finalResult.ToolCalls = toolCalls
	finalResult.IntermediateSteps = intermediateSteps

	switch {
	case hitDoom:
		finalResult.StopCause = types.AgentStopCauseDoomLoop
	case lastHasMore:
		finalResult.StopCause = types.AgentStopCauseMaxIterations
	}

	if ae.memory != nil && len(initialMessages) > 0 {
		chatRole := "user"
		if c := ae.getConfig(); c != nil && c.ChatMessageRole != "" {
			chatRole = c.ChatMessageRole
		}
		lastMsg := initialMessages[len(initialMessages)-1]
		ae.saveToMemoryAndMaybeCompress(ctx, map[string]interface{}{
			"input": lastMsg.Content, "role": chatRole, "parts": lastMsg.Parts,
		}, memoryOutputMap(finalResult, intermediateSteps))
	}

	// Update total usage
	ae.mu.Lock()
	ae.totalUsage.PromptTokens += finalResult.Usage.PromptTokens
	ae.totalUsage.CompletionTokens += finalResult.Usage.CompletionTokens
	ae.totalUsage.TotalTokens += finalResult.Usage.TotalTokens
	ae.totalUsage.CachedTokens += finalResult.Usage.CachedTokens
	ae.totalUsage.CacheCreationTokens += finalResult.Usage.CacheCreationTokens
	ae.mu.Unlock()

	logger.LogExecution("executeStreamWithIterations", 0, "Stream execution completed successfully",
		slog.Int("total_iterations", iteration+1),
		slog.Int("total_tools", len(toolCalls)),
		slog.Int("total_tokens", finalResult.Usage.TotalTokens))

	// Call OnAfterEnd hook
	hookRunner.AfterEnd(finalResult)

	// context-trace: turn_end after the end event; finalResult is in scope here
	// (review B1 — the ExecuteStream defer has no finalResult).
	ae.recordTrace(hooks.TraceEvent{
		Type: traceTurnEnd,
		Payload: traceTurnEndPayload{
			Output:     finalResult.Output,
			Usage:      finalResult.Usage,
			Iterations: iteration + 1,
			StopCause:  finalResult.StopCause,
			WallMS:     time.Since(turnStartTime).Milliseconds(),
		},
	})
	if t := ae.getTracer(); t != nil {
		_ = t.Flush() // guarantee the completed turn is readable
	}

	sendStreamResult(ctx, resultChan, types.StreamResult{
		Type:   "end",
		Result: finalResult,
	})
}

// executeStreamIteration executes a single streaming iteration
// Processes one round of streaming LLM calling and tool execution, supporting real-time content delivery
// Parameters:
//   - ctx: context for cancellation
//   - messages: current round messages
//   - resultChan: streaming result channel
//   - iteration: current iteration index
//
// Returns:
//   - execution result
//   - whether to continue iteration
//   - error information
func (ae *AgentEngine) executeStreamIteration(ctx context.Context, messages []types.Message, resultChan chan<- types.StreamResult, iteration int) (*types.AgentResult, bool, error) {
	messages = repairToolPairing(messages)
	result := &types.AgentResult{}
	ae.mu.RLock()
	tools := ae.tools
	toolExecutionTimeout := time.Duration(0)
	if ae.config != nil {
		toolExecutionTimeout = ae.config.ToolExecutionTimeout
	}
	ae.mu.RUnlock()
	maxIterations := ae.getMaxIterations()
	ctx, cancel := ae.enrichContextWithConfig(ctx)
	defer cancel()

	// Get hooks
	hookRunner := hooks.NewRunnerWithContext(ctx, ae.getHooks(), "", "")

	if ae.model == nil {
		return nil, false, errors.NewError(errors.EC_STREAM_CHAT_FAILED.Code, "LLM model provider is nil")
	}

	// Call OnBeforeLLMCall hook
	hookRunner.BeforeLLMCall(messages)

	stream, llmStart, err := ae.openStreamWithTrace(ctx, messages, tools, iteration, hookRunner)
	if err != nil {
		return nil, false, err
	}

	var outputBuilder strings.Builder
	outputBuilder.Grow(2048)

	// F6 second-stage chunk coalescing. Only "chunk" fragments are buffered;
	// reasoning/tool_event/end/error bypass the buffer and are delivered
	// immediately. A flush interval <0 disables merging (each fragment sent
	// as-is, preserving the previous behavior).
	flushInterval := chunkMergeFlushInterval
	if c := ae.getConfig(); c != nil && c.ChunkMergeFlushInterval != 0 {
		flushInterval = c.ChunkMergeFlushInterval
	}
	var merged *chunkMerger
	if flushInterval >= 0 {
		merged = newChunkMerger(flushInterval, func(r types.StreamResult) bool {
			return sendStreamResult(ctx, resultChan, r)
		})
	}
	// Flush buffered text on every exit path so no fragment is dropped. A
	// cancelled turn makes the guarded send abort (returns false) — the caller
	// then delivers the terminal error, so the fragment is simply not sent.
	if merged != nil {
		defer func() { merged.Flush() }()
	}
	// flushText flushes buffered text; reports false when the turn was
	// cancelled mid-flush (the caller should abort the iteration).
	flushText := func() bool {
		if merged == nil {
			return true
		}
		return merged.Flush()
	}

	if err := ae.consumeStream(ctx, stream, resultChan, result, merged, &outputBuilder, hookRunner); err != nil {
		return nil, false, err
	}

	ae.recordStreamLLMCallEnd(result, outputBuilder.Len(), llmStart, iteration)

	// Call OnAfterLLMCall hook with the response
	hookRunner.AfterLLMCall(&types.Message{Content: outputBuilder.String()})
	result.Output = outputBuilder.String()

	if len(result.ToolCalls) > 0 {
		// Flush buffered text BEFORE tool execution: tool events are emitted by
		// runToolCallsByLayer and must arrive strictly after the assistant text
		// that precedes them. Without this, the deferred flush would deliver
		// text chunks after tool_events, reordering the stream.
		if !flushText() {
			return nil, false, ctx.Err()
		}
		return result, ae.executeStreamToolCalls(ctx, result, iteration, maxIterations, toolExecutionTimeout), nil
	}

	logger.LogExecution("executeStreamIteration", iteration, "No tool calls in this iteration")
	return result, false, nil
}

// openStreamWithTrace records the llm_call trace and opens the tool stream with
// retry, returning the stream and its start time.
func (ae *AgentEngine) openStreamWithTrace(ctx context.Context, messages []types.Message, tools []types.Tool, iteration int, hookRunner *hooks.Runner) (<-chan types.StreamMessage, time.Time, error) {
	// context-trace: llm_call before the stream call.
	toolNames := make([]string, 0, len(tools))
	for _, t := range tools {
		toolNames = append(toolNames, t.Name())
	}
	estIn := 0
	for _, m := range messages {
		estIn += types.RoughTokensForMessage(m)
	}
	ae.recordTrace(hooks.TraceEvent{
		Type:      traceLLMCall,
		Iteration: traceIterationPtr(iteration),
		Payload: traceLLMCallPayload{
			Messages:    messages,
			Tools:       toolNames,
			EstTokensIn: estIn,
		},
	})

	llmStart := time.Now()
	stream, err := ae.openToolStreamRetry(ctx, messages, tools)
	if err != nil {
		ae.recordTrace(hooks.TraceEvent{
			Type:      traceLLMCallEnd,
			Iteration: traceIterationPtr(iteration),
			Payload: traceLLMCallEndPayload{
				DurationMS: time.Since(llmStart).Milliseconds(),
				HasError:   true,
				Error:      err.Error(),
			},
		})
		hookRunner.OnError(err)
		return nil, llmStart, errors.NewError(errors.EC_STREAM_CHAT_FAILED.Code, "failed to chat with tools stream").Wrap(err)
	}
	return stream, llmStart, nil
}

// consumeStream forwards stream messages to the caller and accumulates the
// iteration result. A non-nil error means the turn was cancelled or the
// provider reported a stream error.
func (ae *AgentEngine) consumeStream(ctx context.Context, stream <-chan types.StreamMessage, resultChan chan<- types.StreamResult, result *types.AgentResult, merged *chunkMerger, output *strings.Builder, hookRunner *hooks.Runner) error {
	for msg := range stream {
		if msg.Usage != nil {
			result.Usage = *msg.Usage
		}
		switch msg.Type {
		case "chunk":
			output.WriteString(msg.Content)
			// Buffer the fragment into the merge window instead of sending one
			// StreamResult per token; the merged chunk preserves order and the
			// consumer sees far fewer events on high-throughput streams.
			if merged != nil {
				if !merged.Add(msg.Content) {
					return ctx.Err()
				}
			} else if !sendStreamResult(ctx, resultChan, types.StreamResult{
				Type:    "chunk",
				Content: msg.Content,
			}) {
				return ctx.Err()
			}
		case "reasoning":
			if !sendStreamResult(ctx, resultChan, types.StreamResult{
				Type:    "reasoning",
				Content: msg.Reasoning,
			}) {
				return ctx.Err()
			}
		case "tool_input_delta":
			// 参数增量：直接转发给消费方（dino session → 协议帧），不参与
			// result.ToolCalls 的组装——完整参数仍在 content_block_stop 的
			// tool_calls 里给出，增量只用于「边收边渲染」。
			sendStreamResult(ctx, resultChan, types.StreamResult{
				Type: "tool_input_delta",
				ToolEvent: &types.ToolEvent{
					Event:      "tool_input_delta",
					ToolName:   msg.ToolName,
					ToolCallID: msg.ToolCallID,
					Input:      map[string]interface{}{"delta": msg.Content},
				},
			})
		case "tool_calls":
			for _, tc := range msg.ToolCalls {
				result.ToolCalls = append(result.ToolCalls, types.ToolCallRequest{
					Tool:       tc.Function.Name,
					ToolInput:  tc.Function.Arguments,
					ToolCallID: tc.ID,
					Type:       tc.Type,
				})
			}
		case "error":
			err := errors.NewError(errors.EC_STREAM_ERROR.Code, "stream error occurred").Wrap(fmt.Errorf("%s", msg.Error))
			hookRunner.OnError(err)
			return err
		}
	}
	return nil
}

// recordStreamLLMCallEnd records the llm_call_end trace for a completed stream.
func (ae *AgentEngine) recordStreamLLMCallEnd(result *types.AgentResult, outputLen int, llmStart time.Time, iteration int) {
	// context-trace: llm_call_end after the stream. Data source is result.Usage
	// (the per-round usage accumulated in the loop); output_len is the builder's
	// length (review R2).
	streamToolCalls := make([]types.ToolCallRequest, 0, len(result.ToolCalls))
	for _, tc := range result.ToolCalls {
		streamToolCalls = append(streamToolCalls, types.ToolCallRequest{
			Tool:       tc.Tool,
			ToolInput:  tc.ToolInput,
			ToolCallID: tc.ToolCallID,
			Type:       tc.Type,
		})
	}
	ae.recordTrace(hooks.TraceEvent{
		Type:      traceLLMCallEnd,
		Iteration: traceIterationPtr(iteration),
		Payload: traceLLMCallEndPayload{
			Usage:      result.Usage,
			DurationMS: time.Since(llmStart).Milliseconds(),
			OutputLen:  outputLen,
			ToolCalls:  streamToolCalls,
		},
	})
}

// executeStreamToolCalls runs the iteration's tool calls and reports whether
// another iteration is needed.
func (ae *AgentEngine) executeStreamToolCalls(ctx context.Context, result *types.AgentResult, iteration, maxIterations int, toolExecutionTimeout time.Duration) bool {
	logger.LogExecution("executeStreamIteration", iteration, "Processing tool calls",
		slog.Int("tool_count", len(result.ToolCalls)))

	// Align with Claude Code: every tool_use block in the assistant message
	// is executed. MaxToolCallsPerRound is a concurrency bound, not a drop
	// policy — dropping calls makes the model re-request them next round and
	// breaks tool_call/result pairing. The engine's parallelism limit is
	// wired from this value in dino/factory.go.
	if limit := ae.maxToolCallsPerRound(); limit > 0 && len(result.ToolCalls) > limit {
		logger.LogExecution("executeStreamIteration", iteration,
			"Tool calls exceed concurrency limit; executing all with bounded parallelism",
			slog.Int("tool_count", len(result.ToolCalls)), slog.Int("parallelism", limit))
	}

	if iteration+1 >= maxIterations {
		logger.LogExecution("executeStreamIteration", iteration, "Reached maximum iterations, skipping tool execution")
		return false
	}

	// Convert ToolCallRequest to ToolCall for sorting
	toolCallsForSorting := make([]types.ToolCall, 0, len(result.ToolCalls))
	for _, tc := range result.ToolCalls {
		toolCallsForSorting = append(toolCallsForSorting, types.ToolCall{
			ID:   tc.ToolCallID,
			Type: tc.Type,
			Function: types.ToolFunction{
				Name:      tc.Tool,
				Arguments: tc.ToolInput,
			},
		})
	}

	sortedToolCalls, _ := ae.prepareToolCalls(toolCallsForSorting)
	existsStream, resultsStream := ae.runToolCallsByLayerIter(ctx, sortedToolCalls, toolExecutionTimeout, iteration)
	cfg := ae.getConfig()
	writeDir := ""
	if cfg != nil {
		writeDir = cfg.ToolResultWriteDir
	}
	streamToolCalls, intermediateSteps := ae.buildToolCallResults(sortedToolCalls, existsStream, resultsStream, writeDir, "streaming")

	result.ToolCalls = streamToolCalls
	result.IntermediateSteps = intermediateSteps

	logger.LogExecution("executeStreamIteration", iteration, "Tool execution completed",
		slog.Int("executed_tools", len(streamToolCalls)),
		slog.Int("intermediate_steps", len(intermediateSteps)))

	// question 工具哨兵 → 结束本轮（回答会作为新输入回流，question-reflow §2.1）。
	if hasQuestionSentinel(ctx, intermediateSteps) {
		return false
	}
	return len(intermediateSteps) > 0
}
