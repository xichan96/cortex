package stream

import (
	"strings"
	"sync"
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
// flushing on a time interval, on a size cap, or on an explicit Flush.
//
// A background ticker drives the interval flush, so buffered text is delivered
// even when the upstream stream goes quiet mid-turn (a slow model, a long
// reasoning pause, a tool round-trip). Relying on the next Add to notice the
// elapsed interval is not enough: consumeStream blocks reading the provider
// stream, so with no further fragment the buffer would sit undelivered until
// the stream ends — which makes a client that reconnects mid-turn see nothing.
//
// All state is guarded by mu because the ticker and the caller's Add/Flush run
// on different goroutines. Close must be called when the turn ends to stop the
// ticker.
//
// The merged stream result is sent through the same guarded send path as
// ordinary chunk results (Send with the caller's turn ctx), so cancellation
// semantics are unchanged: a full channel blocks, and ctx cancellation aborts
// the flush — nothing is leaked or silently dropped.
type Merger struct {
	flushInterval time.Duration
	sender        func(types.StreamResult) bool

	mu     sync.Mutex
	sb     strings.Builder
	closed bool

	stop chan struct{}
	done chan struct{}
}

// NewMerger creates a merger that flushes every flushInterval and sends flushed
// chunks through sender. A non-positive flushInterval disables the ticker; the
// caller then relies on the size cap and explicit Flush only.
func NewMerger(flushInterval time.Duration, sender func(types.StreamResult) bool) *Merger {
	m := &Merger{
		flushInterval: flushInterval,
		sender:        sender,
		stop:          make(chan struct{}),
		done:          make(chan struct{}),
	}
	if flushInterval > 0 {
		go m.tick()
	} else {
		close(m.done)
	}
	return m
}

// tick flushes the pending buffer on every interval tick until Close.
func (m *Merger) tick() {
	defer close(m.done)
	t := time.NewTicker(m.flushInterval)
	defer t.Stop()
	for {
		select {
		case <-m.stop:
			return
		case <-t.C:
			m.mu.Lock()
			// A failed send means the turn ctx was cancelled; the caller
			// learns about it from its own send path, so keep the buffer
			// cleared and let the next Add/Flush report the failure.
			m.flushLocked()
			m.mu.Unlock()
		}
	}
}

// Add appends a chunk fragment, flushing first when the pending merge has
// grown past the byte cap. It reports whether the stream may continue (false
// when a flush send failed, i.e. the turn ctx was cancelled). The interval
// flush is driven by the ticker, not here.
func (m *Merger) Add(content string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sb.Len() > 0 && m.sb.Len()+len(content) > maxBytes {
		if !m.flushLocked() {
			return false
		}
	}
	m.sb.WriteString(content)
	if m.sb.Len() >= maxBytes {
		return m.flushLocked()
	}
	return true
}

// Flush sends the pending merged chunk, if any, and returns whether the send
// succeeded (false when the turn ctx was cancelled mid-flush).
func (m *Merger) Flush() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.flushLocked()
}

// flushLocked sends the pending merged chunk. The caller must hold mu.
func (m *Merger) flushLocked() bool {
	if m.sb.Len() == 0 {
		return true
	}
	ok := m.sender(types.StreamResult{Type: "chunk", Content: m.sb.String()})
	m.sb.Reset()
	return ok
}

// Close stops the interval ticker and flushes whatever is still buffered. It is
// safe to call more than once. Callers must Close before abandoning the merger
// so the ticker goroutine does not outlive the turn.
func (m *Merger) Close() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	m.mu.Unlock()

	close(m.stop)
	<-m.done
	m.Flush()
}
