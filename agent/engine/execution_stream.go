package engine

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/xichan96/cortex/agent/engine/internal/stream"
	"github.com/xichan96/cortex/agent/hooks"
	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/pkg/errors"
	"github.com/xichan96/cortex/pkg/logger"
)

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
	ctx, cancel := ae.enrichContextWithConfig(ctx)
	defer cancel()

	// Get hooks
	hookRunner := hooks.NewRunnerWithContext(ctx, ae.getHooks(), "", "")

	if ae.model == nil {
		return nil, false, errors.NewError(errors.EC_STREAM_CHAT_FAILED.Code, "LLM model provider is nil")
	}

	// Call OnBeforeLLMCall hook
	hookRunner.BeforeLLMCall(messages)

	msgStream, llmStart, err := ae.openStreamWithTrace(ctx, messages, tools, iteration, hookRunner)
	if err != nil {
		return nil, false, err
	}

	var outputBuilder strings.Builder
	outputBuilder.Grow(2048)

	// F6 second-stage chunk coalescing. Only "chunk" fragments are buffered;
	// reasoning/tool_event/end/error bypass the buffer and are delivered
	// immediately. A flush interval <0 disables merging (each fragment sent
	// as-is, preserving the previous behavior).
	flushInterval := stream.DefaultFlushInterval
	if c := ae.getConfig(); c != nil && c.ChunkMergeFlushInterval != 0 {
		flushInterval = c.ChunkMergeFlushInterval
	}
	var merged *stream.Merger
	if flushInterval >= 0 {
		merged = stream.NewMerger(flushInterval, func(r types.StreamResult) bool {
			return ae.send(ctx, resultChan, r)
		})
	}
	// Stop the merge ticker and flush buffered text on every exit path so no
	// fragment is dropped and no goroutine outlives the iteration. A cancelled
	// turn makes the guarded send abort (returns false) — the caller then
	// delivers the terminal error, so the fragment is simply not sent.
	if merged != nil {
		defer merged.Close()
	}
	// flushText flushes buffered text; reports false when the turn was
	// cancelled mid-flush (the caller should abort the iteration).
	flushText := func() bool {
		if merged == nil {
			return true
		}
		return merged.Flush()
	}

	if err := ae.consumeStream(ctx, msgStream, resultChan, result, merged, &outputBuilder, hookRunner); err != nil {
		return nil, false, err
	}

	ae.recordStreamLLMCallEnd(result, outputBuilder.Len(), llmStart, iteration)

	// Call OnAfterLLMCall hook with the response
	hookRunner.AfterLLMCall(&types.Message{Content: outputBuilder.String()})
	result.Output = outputBuilder.String()

	// Emit per-request usage right after the model stream finishes (before
	// any tool events) so hosts can attribute tokens to this LLM span.
	usage := result.Usage
	ae.send(ctx, resultChan, types.StreamResult{Type: "llm_usage", Usage: &usage})

	if len(result.ToolCalls) > 0 {
		// Flush buffered text BEFORE tool execution: tool events are emitted by
		// runToolCallsByLayer and must arrive strictly after the assistant text
		// that precedes them. Without this, the deferred flush would deliver
		// text chunks after tool_events, reordering the stream.
		if !flushText() {
			return nil, false, ctx.Err()
		}
		if result.StopCause == types.AgentStopCauseLength {
			// Output hit the token limit while emitting tool calls; their
			// arguments may be truncated. Do not execute them — the caller
			// either retries after compaction or fails them explicitly.
			return result, false, nil
		}
		return result, ae.executeStreamToolCalls(ctx, result, iteration, toolExecutionTimeout), nil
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
	msgStream, err := ae.openToolStreamRetry(ctx, messages, tools)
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
	return msgStream, llmStart, nil
}

// consumeStream forwards stream messages to the caller and accumulates the
// iteration result. A non-nil error means the turn was cancelled or the
// provider reported a stream error.
func (ae *AgentEngine) consumeStream(ctx context.Context, msgStream <-chan types.StreamMessage, resultChan chan<- types.StreamResult, result *types.AgentResult, merged *stream.Merger, output *strings.Builder, hookRunner *hooks.Runner) error {
	for msg := range msgStream {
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
			} else if !ae.send(ctx, resultChan, types.StreamResult{
				Type:    "chunk",
				Content: msg.Content,
			}) {
				return ctx.Err()
			}
		case "reasoning":
			if !ae.send(ctx, resultChan, types.StreamResult{
				Type:    "reasoning",
				Content: msg.Reasoning,
			}) {
				return ctx.Err()
			}
		case "tool_input_delta":
			// 参数增量：直接转发给消费方（session session → 协议帧），不参与
			// result.ToolCalls 的组装——完整参数仍在 content_block_stop 的
			// tool_calls 里给出，增量只用于「边收边渲染」。
			ae.send(ctx, resultChan, types.StreamResult{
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
		case "end":
			if msg.StopCause != types.AgentStopCauseNone {
				result.StopCause = msg.StopCause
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
//
// Tools are always executed, including on the final allowed iteration: the
// caller decides whether another model call may follow, and if the iteration
// budget is exhausted the outer loop records StopCause=max_iterations so the
// host can tell the turn was cut short instead of seeing a silent stop. This
// matches pi's durable turn_limit semantics (the round that reaches the limit
// still runs its tools).
func (ae *AgentEngine) executeStreamToolCalls(ctx context.Context, result *types.AgentResult, iteration int, toolExecutionTimeout time.Duration) bool {
	logger.LogExecution("executeStreamIteration", iteration, "Processing tool calls",
		slog.Int("tool_count", len(result.ToolCalls)))

	// Align with Claude Code: every tool_use block in the assistant message
	// is executed. MaxToolCallsPerRound is a concurrency bound, not a drop
	// policy — dropping calls makes the model re-request them next round and
	// breaks tool_call/result pairing. The engine's parallelism limit is
	// wired from this value in session/factory.go.
	if limit := ae.maxToolCallsPerRound(); limit > 0 && len(result.ToolCalls) > limit {
		logger.LogExecution("executeStreamIteration", iteration,
			"Tool calls exceed concurrency limit; executing all with bounded parallelism",
			slog.Int("tool_count", len(result.ToolCalls)), slog.Int("parallelism", limit))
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
