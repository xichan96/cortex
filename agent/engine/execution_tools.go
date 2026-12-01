package engine

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	stderrors "errors"

	"github.com/xichan96/cortex/agent/hooks"
	"github.com/xichan96/cortex/agent/tools/schema"
	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/pkg/errors"
	"github.com/xichan96/cortex/pkg/logger"
	"golang.org/x/sync/errgroup"
)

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
// result. nonFatalTool (session/tools/tool_wrappers.go) mirrors this check; the
// engine uses it to short-circuit the errgroup and to refuse to swallow a fatal
// error coming from the tool cache. FatalToolErrorKindOf unwraps %w chains, so
// the veto/loop errors from session (which implement FatalToolErrorKind) are caught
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
