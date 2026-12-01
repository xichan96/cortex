package session

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/types"
	sessionQueue "github.com/xichan96/cortex/session/queue"
)

func newStartedSession(t *testing.T, id string, prov *streamProvider) *Session {
	t.Helper()
	s := NewSession(SessionOptions{
		ID:      id,
		Agent:   newTestEngine(t, prov),
		Factory: fakeFactory{},
		Ctx:     context.Background(),
		Config:  DefaultConfig(),
	})
	s.Start()
	t.Cleanup(s.Close)
	return s
}

func waitQueueResult(t *testing.T, ch <-chan *sessionQueue.Result) *sessionQueue.Result {
	t.Helper()
	select {
	case res := <-ch:
		return res
	case <-time.After(3 * time.Second):
		t.Fatal("queue result did not arrive")
		return nil
	}
}

// TestSessionQueueRoundTrip drives the session queue end to end: Enqueue →
// queue processor → run loop → turn → Complete with the turn's output.
func TestSessionQueueRoundTrip(t *testing.T) {
	prov := &streamProvider{}
	s := newStartedSession(t, "queue", prov)

	high, err := s.Enqueue("high priority", sessionQueue.PriorityHigh)
	if err != nil {
		t.Fatalf("Enqueue(high): %v", err)
	}
	low, err := s.Enqueue("low priority", sessionQueue.PriorityLow)
	if err != nil {
		t.Fatalf("Enqueue(low): %v", err)
	}

	for _, ch := range []<-chan *sessionQueue.Result{high, low} {
		res := waitQueueResult(t, ch)
		if res.Error != nil {
			t.Fatalf("queued turn failed: %v", res.Error)
		}
		if !strings.Contains(res.Output, "processed:") {
			t.Errorf("output = %q, want the provider echo", res.Output)
		}
		if res.Duration <= 0 {
			t.Errorf("duration = %v, want > 0", res.Duration)
		}
	}

	stats := s.QueueStats()
	if stats.TotalEnqueued != 2 || stats.TotalProcessed != 2 {
		t.Errorf("stats = %+v, want 2 enqueued / 2 processed", stats)
	}
	if s.QueueSize() != 0 || s.QueuePending() != 0 {
		t.Errorf("queue not drained: size=%d pending=%d", s.QueueSize(), s.QueuePending())
	}
}

func TestSessionQueueEnqueueBatch(t *testing.T) {
	s := newStartedSession(t, "batch", &streamProvider{})
	chans, err := s.EnqueueBatch([]string{"a", "b"}, sessionQueue.PriorityNormal)
	if err != nil {
		t.Fatalf("EnqueueBatch: %v", err)
	}
	if len(chans) != 2 {
		t.Fatalf("channels = %d, want 2", len(chans))
	}
	for _, ch := range chans {
		if res := waitQueueResult(t, ch); res.Error != nil {
			t.Fatalf("batch item failed: %v", res.Error)
		}
	}
}

func TestSessionEnqueueAfterClose(t *testing.T) {
	s := NewSession(SessionOptions{ID: "closed-queue", Config: DefaultConfig()})
	s.Close()
	if _, err := s.Enqueue("x", sessionQueue.PriorityNormal); err == nil {
		t.Fatal("Enqueue after Close must fail")
	}
}

// TestSessionRunInputVariants covers the AgentInput and generic fallback
// branches of the run loop's type switch.
func TestSessionRunInputVariants(t *testing.T) {
	prov := &streamProvider{}
	s := newStartedSession(t, "inputs", prov)

	done := make(chan struct{}, 8)
	s.Subscribe(ObserverFunc(func(ev *Event) {
		if ev.IsDone() {
			select {
			case done <- struct{}{}:
			default:
			}
		}
	}))

	s.Input() <- types.NewAgentInput("agent input")
	waitDone(t, done, "AgentInput turn")
	prov.mu.Lock()
	last := prov.lastIn
	prov.mu.Unlock()
	if last != "agent input" {
		t.Errorf("provider saw %q for AgentInput", last)
	}

	s.Input() <- 42
	waitDone(t, done, "fallback turn")
	prov.mu.Lock()
	last = prov.lastIn
	prov.mu.Unlock()
	if last != "42" {
		t.Errorf("provider saw %q for non-string input", last)
	}
}

func waitDone(t *testing.T, done <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatalf("%s did not complete", what)
	}
}

// TestSessionOutputClosedAfterClose verifies the run loop closes the output
// channel on shutdown so ranged consumers terminate.
func TestSessionOutputClosedAfterClose(t *testing.T) {
	s := NewSession(SessionOptions{ID: "close-output", Config: DefaultConfig()})
	s.Start()
	s.Close()

	select {
	case _, ok := <-s.Output():
		if ok {
			t.Fatal("output should be closed after Close")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("output channel was not closed")
	}
}

// TestSessionConcurrentClose verifies Close is idempotent under concurrency.
// A nil agent keeps the test focused on the session's own lifecycle locks.
func TestSessionConcurrentClose(t *testing.T) {
	s := NewSession(SessionOptions{ID: "concurrent-close", Config: DefaultConfig()})
	s.Start()

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.Close()
		}()
	}
	wg.Wait()

	if s.IsRunning() {
		t.Fatal("session must not be running after Close")
	}
}

// TestSessionStopLifecycle pins Stop's idempotence and the running flag.
func TestSessionStopLifecycle(t *testing.T) {
	s := NewSession(SessionOptions{ID: "stop", Config: DefaultConfig()})
	s.Start()
	if !s.IsRunning() {
		t.Fatal("session should be running after Start")
	}
	s.Stop()
	if s.IsRunning() {
		t.Fatal("session should stop running after Stop")
	}
	s.Stop()
	s.Close()
	s.Close()
}

// TestCancelCurrentTurn covers cancel registration and a cancel with no turn
// in flight.
func TestCancelCurrentTurn(t *testing.T) {
	s := newTurnHelperSession("cancel", nil)
	s.CancelCurrentTurn() // no turn: must be a no-op

	turnCtx, finish := s.beginTurn(context.Background())
	defer finish()
	s.CancelCurrentTurn()
	select {
	case <-turnCtx.Done():
	default:
		t.Fatal("CancelCurrentTurn did not cancel the active turn")
	}
	s.CancelCurrentTurn()
}
