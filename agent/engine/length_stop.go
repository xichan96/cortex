package engine

import (
	"context"
	"errors"
	"log/slog"

	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/pkg/logger"
)

// truncatedToolCallMessage is the synthetic tool observation used when the
// model hit its output token limit while emitting tool calls. Arguments in such
// a message may be cut off mid-JSON, so executing them is unsafe.
const truncatedToolCallMessage = "tool call not executed: the model response was truncated at the output token limit (stop_reason=length), so its arguments may be incomplete"

// isRecoverableLength reports whether a length stop ended before the requested
// output budget was reached (usage.output < desiredMaxOutput). This usually
// means the provider/clamped request limit rather than the model's real cap
// truncated the response, so compacting the context and retrying once can
// recover — mirrors pi's isRecoverableLength.
func isRecoverableLength(result *types.AgentResult, desiredMaxOutput int) bool {
	if result == nil || result.StopCause != types.AgentStopCauseLength {
		return false
	}
	return desiredMaxOutput > 0 && result.Usage.CompletionTokens < desiredMaxOutput
}

// recoverFromLength compacts persisted memory and trims the in-flight message
// slice so the next request has room to finish. The caller retries the same
// iteration exactly once.
func (ae *AgentEngine) recoverFromLength(ctx context.Context, messages []types.Message) []types.Message {
	logger.LogExecution("execute", 0, "Truncated response before output limit; compacting context and retrying once")
	if _, cerr := ae.CompactMemory(ctx); cerr != nil {
		logger.LogError("execute", cerr, slog.String("phase", "compact_after_length"))
	}
	return trimMessagesForOverflow(messages, 10)
}

// failTruncatedToolCalls converts tool calls from a truncated response into
// failed tool observations instead of executing possibly-corrupt arguments.
// It emits tool_call/tool_error events for hosts and keeps tool_use/tool_result
// pairing intact in the transcript.
func (ae *AgentEngine) failTruncatedToolCalls(iteration int, calls []types.ToolCallRequest) ([]types.ToolCallRequest, []types.ToolCallData) {
	if len(calls) == 0 {
		return nil, nil
	}
	ae.mu.RLock()
	callback := ae.toolCallback
	ae.mu.RUnlock()

	err := errors.New(truncatedToolCallMessage)
	steps := make([]types.ToolCallData, 0, len(calls))
	for _, tc := range calls {
		if callback != nil {
			callback.OnToolCall(tc.Tool, tc.ToolCallID, tc.ToolInput)
			callback.OnToolInputEnd(tc.Tool, tc.ToolCallID, tc.ToolInput)
			callback.OnToolError(tc.Tool, tc.ToolCallID, err)
		}
		ae.recordToolError(tc.Tool, tc.ToolCallID, iteration, err, 0)
		steps = append(steps, toolCallData(tc.Tool, tc.ToolInput, tc.ToolCallID, tc.Type, truncatedToolCallMessage))
	}
	return nil, steps
}
