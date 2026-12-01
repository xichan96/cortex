package engine

import (
	"context"
	"sync"
	"time"
)

// DefaultCompressionDrainTimeout bounds how long Close waits for in-flight
// asynchronous memory compression. Compression calls a memory provider, so a
// wedged provider must not block session shutdown forever.
const DefaultCompressionDrainTimeout = 5 * time.Second

// asyncTracker tracks the engine's fire-and-forget work that must not outlive
// the engine (currently asynchronous memory compression).
//
// It uses a counter plus an "idle" channel instead of sync.WaitGroup: Wait may
// legitimately race with launch (both are public lifecycle operations), and a
// WaitGroup must not receive Add calls once its counter has reached zero while
// a Wait is returning. The idle channel has no such restriction: it is closed
// when the count drops to zero and replaced the next time work starts.
type asyncTracker struct {
	mu     sync.Mutex
	closed bool
	n      int
	idle   chan struct{} // closed iff n == 0

	// ctx is the parent of every tracked task. Close cancels it so providers
	// observing their context abort promptly instead of being waited out.
	// Nil (zero-value tracker) falls back to context.Background.
	ctx    context.Context
	cancel context.CancelFunc
}

// init installs the shared parent context. It must be called once before the
// engine is shared; the zero value still works for engines built as literals
// in tests.
func (t *asyncTracker) init() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.ctx == nil {
		t.ctx, t.cancel = context.WithCancel(context.Background())
	}
	if t.idle == nil {
		t.idle = make(chan struct{})
		close(t.idle)
	}
}

// launch runs fn on a new goroutine unless the tracker is closed, in which
// case it reports false and runs nothing. fn receives the tracker's parent
// context so Close can cancel it.
func (t *asyncTracker) launch(fn func(context.Context)) bool {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return false
	}
	if t.idle == nil {
		t.idle = make(chan struct{})
		close(t.idle)
	}
	if t.n == 0 {
		// Transition 0 -> 1: the previous idle channel is closed; publish a
		// fresh open one before the count becomes positive.
		t.idle = make(chan struct{})
	}
	t.n++
	parent := t.ctx
	if parent == nil {
		parent = context.Background()
	}
	t.mu.Unlock()

	go func() {
		defer t.done()
		fn(parent)
	}()
	return true
}

func (t *asyncTracker) done() {
	t.mu.Lock()
	t.n--
	if t.n == 0 {
		close(t.idle)
	}
	t.mu.Unlock()
}

// close stops accepting work and cancels in-flight tasks. It does not wait;
// call wait for that. Safe to call more than once.
func (t *asyncTracker) close() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return
	}
	t.closed = true
	if t.cancel != nil {
		t.cancel()
	}
}

// wait blocks until every task launched so far has finished or ctx is done.
// It returns ctx.Err() on timeout; the tracked tasks keep running until they
// observe cancellation on their own. Work launched after the call may not be
// awaited; use Close for a strict shutdown barrier.
func (t *asyncTracker) wait(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	t.mu.Lock()
	idle := t.idle
	if t.n == 0 || idle == nil {
		t.mu.Unlock()
		return nil
	}
	t.mu.Unlock()

	select {
	case <-idle:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Wait blocks until the engine's in-flight asynchronous work (memory
// compression) finishes or ctx is done. It returns ctx.Err() when the wait
// times out. Waits for the work in flight when called; new work may still be
// scheduled afterwards unless Close has been called.
func (ae *AgentEngine) Wait(ctx context.Context) error {
	return ae.async.wait(ctx)
}

// Close stops the engine from scheduling new asynchronous work, cancels the
// work already in flight (so providers observe a cancelled context) and waits
// for it to finish. The wait is bounded by ctx; pass a deadline to avoid
// blocking shutdown forever. Close is idempotent.
//
// Closing before a session's memory provider is released prevents the
// compression goroutine from writing to a provider that has already been
// closed underneath it.
func (ae *AgentEngine) Close(ctx context.Context) error {
	ae.async.close()
	return ae.async.wait(ctx)
}
