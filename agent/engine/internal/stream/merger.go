package stream

import (
	"strings"
	"time"

	"github.com/xichan96/cortex/agent/types"
)

const (
	// DefaultFlushInterval is how long a chunk is held in the merge buffer
	// before being flushed as one merged chunk. Streaming feels synchronous for
	// the consumer while cutting event volume on high-throughput streams.
	DefaultFlushInterval = 50 * time.Millisecond
	// maxBytes bounds the pending merged chunk. Reached, the buffer flushes
	// immediately instead of growing unboundedly (128KB ~ 32k tokens).
	maxBytes = 128 * 1024
)

// Merger coalesces consecutive "chunk" stream results into one larger "chunk",
// flushing on a time interval, on a size cap, or on an explicit Flush. It is
// single-goroutine by construction (owned by one iteration loop), so it needs
// no locking or background timer.
//
// Time-based flushing is self-paced: each Add checks how long the current merge
// has been building and flushes when the interval elapses. On a real-time LLM
// stream the fragments arrive spread over time, so this bounds how late the
// first fragment of a merge can arrive (≈ the interval) exactly like a timer
// would — with zero goroutines and no lock. On a synthetic stream that floods
// instantly, the size cap takes over.
//
// The merged stream result is sent through the same guarded send path as
// ordinary chunk results (Send with the caller's turn ctx), so cancellation
// semantics are unchanged: a full channel blocks, and ctx cancellation aborts
// the flush — nothing is leaked or silently dropped.
type Merger struct {
	flushInterval time.Duration
	sender        func(types.StreamResult) bool

	sb        strings.Builder
	lastFlush time.Time
}

// NewMerger creates a merger that flushes every flushInterval and sends flushed
// chunks through sender.
func NewMerger(flushInterval time.Duration, sender func(types.StreamResult) bool) *Merger {
	return &Merger{
		flushInterval: flushInterval,
		sender:        sender,
		lastFlush:     time.Now(),
	}
}

// Add appends a chunk fragment, flushing first when the pending merge has
// grown past the byte cap or been building longer than the flush interval.
// It reports whether the stream may continue (false when a flush send failed,
// i.e. the turn ctx was cancelled).
func (m *Merger) Add(content string) bool {
	if m.sb.Len() > 0 {
		overBytes := m.sb.Len()+len(content) > maxBytes
		overTime := time.Since(m.lastFlush) >= m.flushInterval
		if overBytes || overTime {
			if !m.Flush() {
				return false
			}
		}
	}
	m.sb.WriteString(content)
	if m.sb.Len() >= maxBytes {
		return m.Flush()
	}
	return true
}

// Flush sends the pending merged chunk, if any, and returns whether the send
// succeeded (false when the turn ctx was cancelled mid-flush).
func (m *Merger) Flush() bool {
	if m.sb.Len() == 0 {
		return true
	}
	ok := m.sender(types.StreamResult{Type: "chunk", Content: m.sb.String()})
	m.sb.Reset()
	m.lastFlush = time.Now()
	return ok
}
