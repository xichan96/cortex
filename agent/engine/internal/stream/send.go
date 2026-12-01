// Package stream holds transport-agnostic helpers that deliver engine
// streaming results: the guarded channel send, the F6 chunk merger and the
// tool-event callback wrapper. It depends only on agent/types, so agent/engine
// can import it without a cycle.
package stream

import (
	"context"

	"github.com/xichan96/cortex/agent/types"
)

// Send sends a result to the stream channel, unblocking when the caller's turn
// ctx is cancelled so a stuck consumer (stopped range / slow UI) cannot
// deadlock the engine. It reports whether the result was actually sent.
// The channel is never closed before this returns, so a blocking send is safe.
// A nil ctx is treated as a background ctx (no cancellation guard).
func Send(ctx context.Context, ch chan<- types.StreamResult, result types.StreamResult) bool {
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
