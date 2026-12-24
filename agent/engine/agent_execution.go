package engine

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/xichan96/cortex/agent/engine/internal/stream"
	"github.com/xichan96/cortex/agent/hooks"
	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/pkg/errors"
	"github.com/xichan96/cortex/pkg/logger"
)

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

// send delivers one stream result to the per-turn channel and, when
// Options.Callbacks.StreamSender is set, mirrors it to that host sink first.
// Mirroring before the (possibly blocking) channel send keeps push consumers
// in the same order as channel consumers even when the latter drain slowly.
func (ae *AgentEngine) send(ctx context.Context, resultChan chan<- types.StreamResult, result types.StreamResult) bool {
	if ae.streamSender != nil {
		ae.streamSender(result)
	}
	return stream.Send(ctx, resultChan, result)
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

// unlimitedIterations reports whether MaxIterations disables the per-turn cap.
// MaxIterations <= 0 means unlimited.
func unlimitedIterations(maxIterations int) bool { return maxIterations <= 0 }

// maxIterationsLabel formats the iteration budget for logs; <= 0 is "unlimited".
func maxIterationsLabel(maxIterations int) string {
	if maxIterations <= 0 {
		return "unlimited"
	}
	return strconv.Itoa(maxIterations)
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
		compressCtx, cancel := context.WithTimeout(contextWithValuesFrom(baseCtx, ctx), dt)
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
	lengthRetried := false
	desiredMaxOutput := 0
	if config != nil {
		desiredMaxOutput = config.EffectiveMaxCompletionTokens()
	}
	for unlimitedIterations(maxIterations) || iteration < maxIterations {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		default:
		}

		logger.LogExecution("Execute", iteration, fmt.Sprintf("Starting iteration %d/%s", iteration+1, maxIterationsLabel(maxIterations)))

		messages = ae.maybeAutoCompactMessages(ctx, messages, iteration)
		result, continueIterating, err := ae.executeIteration(ctx, messages, iteration)
		if err != nil {
			logger.LogError("Execute", err, slog.Int("iteration", iteration+1))
			return nil, errors.NewError(errors.EC_ITERATION_FAILED.Code, fmt.Sprintf("iteration %d failed", iteration+1)).Wrap(err)
		}
		if result.StopCause == types.AgentStopCauseLength {
			if !lengthRetried && isRecoverableLength(result, desiredMaxOutput) {
				lengthRetried = true
				messages = ae.recoverFromLength(ctx, messages)
				continue
			}
			result.ToolCalls, result.IntermediateSteps = ae.failTruncatedToolCalls(iteration, result.ToolCalls)
		}

		totalUsage.PromptTokens += result.Usage.PromptTokens
		totalUsage.CompletionTokens += result.Usage.CompletionTokens
		totalUsage.TotalTokens += result.Usage.TotalTokens
		totalUsage.CachedTokens += result.Usage.CachedTokens
		totalUsage.CacheCreationTokens += result.Usage.CacheCreationTokens
		totalUsage.ReasoningTokens += result.Usage.ReasoningTokens
		totalUsage.LastPromptTokens = result.Usage.PromptTokens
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
		if maxIterations > 0 && iteration+1 >= maxIterations {
			maxIterStop = true
		}
		iteration++

		// 迭代之间的额外等待。旧实现硬编码 100ms，而模型/网络本身延迟远大于此，
		// 这段等待没有可观测收益，只是把几十轮工具往返的墙钟时间白白拉长。
		// 现在由 AgentConfig.IterationDelay 决定：0 = 不等待（默认），
		// 负值保留旧的 100ms 行为以兼容需要节流的调用方。
		if unlimitedIterations(maxIterations) || iteration < maxIterations {
			logger.LogExecution("Execute", iteration, "Preparing next iteration")
			if d := ae.iterationDelay(); d > 0 {
				time.Sleep(d)
			}
		} else {
			logger.LogExecution("Execute", iteration, "Reached maximum iterations")
		}
	}

	if maxIterations > 0 && iteration >= maxIterations {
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
	ae.openSteer()

	resultChan := make(chan types.StreamResult, ae.getStreamBufferSize())

	// Set result sender for tool events. It must honor the caller's turn ctx
	// (NOT ae.ctx, which is the engine-lifetime ctx and is never cancelled by
	// ExecuteStream): when the channel is full the send blocks so tool events
	// are never silently dropped, and it unblocks when the turn is cancelled so
	// a stuck consumer (stopped range / slow UI) cannot deadlock the engine.
	turnCtx := ctx
	ae.mu.Lock()
	ae.resultSender = func(result types.StreamResult) {
		if ae.streamSender != nil {
			ae.streamSender(result)
		}
		select {
		case resultChan <- result:
		case <-turnCtx.Done():
		case <-ae.ctx.Done():
		}
	}
	ae.mu.Unlock()

	// Create wrapped tool callback that sends events to stream
	userCallback := ae.toolCallback
	var wrappedCallback *stream.Callback
	if userCallback != nil || ae.resultSender != nil {
		wrappedCallback = stream.NewToolCallback(userCallback, ae.resultSender)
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

			// Clear the running flag before closing the result channel.
			// Consumers treat the closed channel as "turn finished" and may
			// start the next turn immediately; clearing afterwards makes
			// back-to-back turns intermittently fail with EC_AGENT_BUSY.
			ae.closeSteer()
			ae.isRunning.Store(false)
			close(resultChan)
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
			ae.send(ctx, resultChan, types.StreamResult{
				Type:  "error",
				Error: errors.NewError(errors.EC_HOOK_FAILED.Code, "hook OnBeforeStart failed").Wrap(err),
			})
			return
		}

		if err := ae.waitRateLimit(ctx); err != nil {
			logger.LogError("ExecuteStream", err, slog.String("phase", "rate_limit"))
			ae.send(ctx, resultChan, types.StreamResult{
				Type:  "error",
				Error: errors.NewError(errors.EC_SYSTEM_OVERLOAD.Code, "rate limit exceeded").Wrap(err),
			})
			return
		}

		defer func() {
			if r := recover(); r != nil {
				logger.LogError("ExecuteStream", fmt.Errorf("panic recovered: %v", r))
				hookRunner.OnError(fmt.Errorf("panic: %v", r))
				ae.send(ctx, resultChan, types.StreamResult{
					Type:  "error",
					Error: errors.NewError(errors.EC_STREAM_PANIC.Code, "panic in stream execution").Wrap(fmt.Errorf("%v", r)),
				})
			}
		}()

		// Prepare initial messages
		messages, err := ae.prepareMessages(ctx, input, previousRequests)
		if err != nil {
			logger.LogError("ExecuteStream", err, slog.String("phase", "prepare_messages"))
			ae.send(ctx, resultChan, types.StreamResult{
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
	logger.LogExecution("executeIteration", iteration, fmt.Sprintf("Starting iteration %d/%s", iteration+1, maxIterationsLabel(maxIterations)))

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
		Output:    response.Content,
		Usage:     response.Usage,
		StopCause: response.StopCause,
	}

	// Handle tool calls
	if len(response.ToolCalls) > 0 {
		logger.Info("LLM requested tool calls",
			slog.Int("tool_count", len(response.ToolCalls)),
			slog.Int("iteration", iteration+1))

		if response.StopCause == types.AgentStopCauseLength {
			// Response was cut off at the output token limit; tool arguments
			// may be incomplete. Return the requests without executing them so
			// the caller can retry or fail them explicitly.
			result.ToolCalls = toolCallRequests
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
	// Preallocate a bounded capacity: maxIterations may be unlimited (<= 0), so
	// multiplying it directly could be negative or overflow.
	const defaultToolCallCapacity = 32
	estimatedToolCalls := defaultToolCallCapacity
	if maxIterations > 0 && maxIterations*3 < estimatedToolCalls {
		estimatedToolCalls = maxIterations * 3
	}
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
	var steers []steerSegment
	var iteration int
	var hitDoom bool
	var lastHasMore bool
	overflowRetried := false
	lengthRetried := false
	desiredMaxOutput := 0
	if config != nil {
		desiredMaxOutput = config.EffectiveMaxCompletionTokens()
	}

	// Get hooks
	hookRunner := hooks.NewRunnerWithContext(ctx, ae.getHooks(), "", "")

	for iteration = 0; unlimitedIterations(maxIterations) || iteration < maxIterations; iteration++ {
		// Call OnBeforeIteration hook
		if err := hookRunner.BeforeIteration(iteration); err != nil {
			logger.LogError("executeStreamWithIterations", err, slog.Int("iteration", iteration+1), slog.String("phase", "on_before_iteration"))
		}

		select {
		case <-ctx.Done():
			hookRunner.OnError(ctx.Err())
			ae.send(ctx, resultChan, types.StreamResult{
				Type:      "error",
				Error:     ctx.Err(),
				StopCause: types.StopCauseFromChatError(ctx.Err()),
			})
			return
		default:
		}

		iterationStartTime := time.Now()
		logger.LogExecution("executeStreamWithIterations", iteration,
			fmt.Sprintf("Starting streaming iteration %d/%s", iteration+1, maxIterationsLabel(maxIterations)))

		messages = ae.maybeAutoCompactMessages(ctx, messages, iteration)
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
			ae.send(ctx, resultChan, types.StreamResult{
				Type:      "error",
				Error:     errors.NewError(errors.EC_STREAM_ITERATION_FAILED.Code, fmt.Sprintf("iteration %d failed", iteration+1)).Wrap(err),
				StopCause: types.StopCauseFromChatError(err),
			})
			return
		}
		if iterationResult.StopCause == types.AgentStopCauseLength {
			if !lengthRetried && isRecoverableLength(iterationResult, desiredMaxOutput) {
				lengthRetried = true
				messages = ae.recoverFromLength(ctx, messages)
				iteration-- // retry the same iteration once
				continue
			}
			iterationResult.ToolCalls, iterationResult.IntermediateSteps = ae.failTruncatedToolCalls(iteration, iterationResult.ToolCalls)
		}
		lastHasMore = hasMore

		finalResult.Output = iterationResult.Output
		finalResult.StopCause = iterationResult.StopCause
		finalResult.Usage.PromptTokens += iterationResult.Usage.PromptTokens
		finalResult.Usage.CompletionTokens += iterationResult.Usage.CompletionTokens
		finalResult.Usage.TotalTokens += iterationResult.Usage.TotalTokens
		finalResult.Usage.CachedTokens += iterationResult.Usage.CachedTokens
		finalResult.Usage.CacheCreationTokens += iterationResult.Usage.CacheCreationTokens
		if iterationResult.Usage.PromptTokens > 0 {
			finalResult.Usage.LastPromptTokens = iterationResult.Usage.PromptTokens
		}
		toolCalls = append(toolCalls, iterationResult.ToolCalls...)
		intermediateSteps = append(intermediateSteps, iterationResult.IntermediateSteps...)

		// Call OnAfterIteration hook
		hookRunner.AfterIteration(iteration, iterationResult)

		if hasMore {
			doomState.appendSteps(iterationResult.IntermediateSteps)
			if doomState.shouldStop(doomThreshold, onDoomLoop) {
				logger.LogExecution("executeStreamWithIterations", iteration, "Doom loop detected, stopping")
				hitDoom = true
				break
			}
		}

		// Mid-turn steering: a user message injected while the turn is running
		// joins the conversation before the next LLM iteration. It also keeps
		// the turn alive when the model was about to stop or the iteration
		// budget is exhausted.
		if pending := ae.drainSteerOrClose(false); len(pending) > 0 {
			messages = ae.appendSteerMessages(messages, iterationResult, pending)
			for _, m := range pending {
				steers = append(steers, steerSegment{msg: m, stepsBefore: len(intermediateSteps)})
			}
			ae.emitSteerMessages(ctx, resultChan, pending)
			maxIterations = ae.extendIterationsForSteer(maxIterations, iteration)
			continue
		}

		if !hasMore {
			// Stop decision and inbox close happen under the same lock: a
			// Steer that raced in before this point still continues the turn,
			// while a later one gets ErrSteerInactive and starts a new turn.
			pending := ae.drainSteerOrClose(true)
			if len(pending) == 0 {
				logger.LogExecution("executeStreamWithIterations", iteration,
					"Streaming execution completed",
					slog.Int("total_iterations", iteration+1),
					slog.Duration("iteration_duration", time.Since(iterationStartTime)))
				break
			}
			messages = ae.appendSteerMessages(messages, iterationResult, pending)
			for _, m := range pending {
				steers = append(steers, steerSegment{msg: m, stepsBefore: len(intermediateSteps)})
			}
			ae.emitSteerMessages(ctx, resultChan, pending)
			maxIterations = ae.extendIterationsForSteer(maxIterations, iteration)
			continue
		}

		if unlimitedIterations(maxIterations) || iteration+1 < maxIterations {
			logger.LogExecution("executeStreamWithIterations", iteration, "Preparing next iteration messages")
			messages = ae.buildNextMessages(messages, iterationResult)
		} else {
			// Last allowed iteration: close the inbox atomically with the stop
			// decision so a racing steer still gets a continuation iteration.
			if pending := ae.drainSteerOrClose(true); len(pending) > 0 {
				messages = ae.appendSteerMessages(messages, iterationResult, pending)
				for _, m := range pending {
					steers = append(steers, steerSegment{msg: m, stepsBefore: len(intermediateSteps)})
				}
				ae.emitSteerMessages(ctx, resultChan, pending)
				maxIterations = ae.extendIterationsForSteer(maxIterations, iteration)
				continue
			}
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
		if len(steers) > 0 {
			ae.saveSteeredMemory(ctx, chatRole, lastMsg, finalResult, intermediateSteps, steers)
		} else {
			ae.saveToMemoryAndMaybeCompress(ctx, map[string]interface{}{
				"input": lastMsg.Content, "role": chatRole, "parts": lastMsg.Parts,
			}, memoryOutputMap(finalResult, intermediateSteps))
		}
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

	ae.send(ctx, resultChan, types.StreamResult{
		Type:   "end",
		Result: finalResult,
	})
}
