package engine

import (
	"context"
	"errors"
	"strings"

	"github.com/xichan96/cortex/agent/types"
)

// ErrSteerInactive is returned by Steer when no turn is running or the running
// turn has already made its final stop decision. Callers should submit the
// message as a new turn instead.
var ErrSteerInactive = errors.New("engine: no active turn to steer")

// steerSegment records one user message injected mid-turn together with how
// many tool steps had completed when it arrived, so the persisted transcript
// preserves the order: input, steps before the steer, steer message, rest.
type steerSegment struct {
	msg         types.Message
	stepsBefore int
}

// Steer queues a user message for the active turn. The message is appended to
// the conversation before the next LLM iteration (or continues the turn when
// the model was about to stop) without cancelling in-flight model calls or
// tool execution. It returns ErrSteerInactive when no turn is running.
//
// Steer is safe for concurrent use.
func (ae *AgentEngine) Steer(input types.AgentInput) error {
	ae.steerMu.Lock()
	defer ae.steerMu.Unlock()
	if !ae.steerOpen {
		return ErrSteerInactive
	}
	ae.steerInbox = append(ae.steerInbox, input)
	return nil
}

// Busy reports whether a turn is currently executing.
func (ae *AgentEngine) Busy() bool {
	return ae.isRunning.Load()
}

// openSteer marks the start of a turn as accepting mid-turn messages.
func (ae *AgentEngine) openSteer() {
	ae.steerMu.Lock()
	ae.steerOpen = true
	ae.steerMu.Unlock()
}

// closeSteer marks the turn closed and discards anything left in the inbox.
// It runs on every ExecuteStream exit path so stale messages never leak into a
// later, unrelated turn.
func (ae *AgentEngine) closeSteer() {
	ae.steerMu.Lock()
	ae.steerOpen = false
	ae.steerInbox = nil
	ae.steerMu.Unlock()
}

// drainSteerOrClose drains queued steer inputs as user messages. When finalize
// is true and nothing is queued it atomically closes the inbox, so a Steer call
// that arrives afterwards reports ErrSteerInactive; a message that raced in
// before the lock is still drained and returned. Returns nil when empty.
func (ae *AgentEngine) drainSteerOrClose(finalize bool) []types.Message {
	ae.steerMu.Lock()
	defer ae.steerMu.Unlock()
	if len(ae.steerInbox) == 0 {
		if finalize {
			ae.steerOpen = false
		}
		return nil
	}
	inbox := ae.steerInbox
	ae.steerInbox = nil
	out := make([]types.Message, 0, len(inbox))
	for _, in := range inbox {
		out = append(out, in.ToMessage("user"))
	}
	return out
}

// emitSteerMessages notifies consumers that user messages were injected into
// the running turn, so they can render them in order.
func (ae *AgentEngine) emitSteerMessages(ctx context.Context, resultChan chan<- types.StreamResult, msgs []types.Message) {
	for _, m := range msgs {
		ae.send(ctx, resultChan, types.StreamResult{
			Type:    "steer",
			Content: steerMessageText(m),
		})
	}
}

func steerMessageText(m types.Message) string {
	if m.Content != "" {
		return m.Content
	}
	var b strings.Builder
	for _, p := range m.Parts {
		if tp, ok := p.(types.TextPart); ok {
			b.WriteString(tp.Text)
		}
	}
	return b.String()
}

// appendSteerMessages appends the finished iteration's assistant/tool messages
// followed by the injected user messages, so the next LLM call sees them in
// conversation order.
func (ae *AgentEngine) appendSteerMessages(messages []types.Message, result *types.AgentResult, pending []types.Message) []types.Message {
	messages = ae.buildNextMessages(messages, result)
	return append(messages, pending...)
}

// extendIterationsForSteer grants one extra iteration beyond maxIterations for
// a mid-turn user message when the budget is already exhausted, so the injected
// message is not dropped. Unlimited (<= 0) stays unlimited.
func (ae *AgentEngine) extendIterationsForSteer(maxIterations, iteration int) int {
	if unlimitedIterations(maxIterations) {
		return maxIterations
	}
	if iteration+1 >= maxIterations {
		return maxIterations + 1
	}
	return maxIterations
}

// saveSteeredMemory persists a turn that had user messages injected mid-turn.
// SaveContext stores one user message followed by its output/tool steps as a
// single unit, so the turn is saved in segments around each injection point.
func (ae *AgentEngine) saveSteeredMemory(ctx context.Context, chatRole string, initial types.Message, finalResult *types.AgentResult, steps []types.ToolCallData, steers []steerSegment) {
	inputFor := func(m types.Message) map[string]interface{} {
		return map[string]interface{}{"input": m.Content, "role": chatRole, "parts": m.Parts}
	}
	prev := 0
	curInput := initial
	for _, seg := range steers {
		bound := seg.stepsBefore
		if bound > len(steps) {
			bound = len(steps)
		}
		if bound < prev {
			bound = prev
		}
		var out map[string]interface{}
		if bound > prev {
			out = map[string]interface{}{"output": "", "intermediate_steps": steps[prev:bound]}
		}
		ae.saveToMemoryAndMaybeCompress(ctx, inputFor(curInput), out)
		curInput = seg.msg
		prev = bound
	}
	out := map[string]interface{}{"output": finalResult.Output}
	if tail := steps[prev:]; len(tail) > 0 {
		out["intermediate_steps"] = tail
	}
	ae.saveToMemoryAndMaybeCompress(ctx, inputFor(curInput), out)
}
