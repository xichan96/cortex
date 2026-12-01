package engine

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/types"
)

// drainMemory is a MemoryProvider whose CompressMemory blocks until the test
// releases it. ignoreCtx=true makes it ignore cancellation, modelling a
// provider (or DB write) that cannot be interrupted — the case the bounded
// Close wait exists for.
type drainMemory struct {
	stored    int
	started   chan struct{}
	release   chan struct{}
	canceled  chan struct{}
	ignoreCtx bool

	mu       sync.Mutex
	calls    int
	finished bool
	cancelCh sync.Once
}

func newDrainMemory(stored int, ignoreCtx bool) *drainMemory {
	return &drainMemory{
		stored:    stored,
		started:   make(chan struct{}, 8),
		release:   make(chan struct{}),
		canceled:  make(chan struct{}),
		ignoreCtx: ignoreCtx,
	}
}

func (m *drainMemory) LoadMemoryVariables(context.Context) (map[string]interface{}, error) {
	return nil, nil
}

func (m *drainMemory) SaveContext(context.Context, map[string]interface{}, map[string]interface{}) error {
	return nil
}

func (m *drainMemory) Clear(context.Context) error { return nil }

func (m *drainMemory) GetChatHistory(context.Context) ([]types.Message, error) {
	return make([]types.Message, m.stored), nil
}

func (m *drainMemory) StoredMessageCount(context.Context) (int, error) { return m.stored, nil }

func (m *drainMemory) CompressMemory(ctx context.Context, _ types.LLMProvider, _ int) error {
	m.mu.Lock()
	m.calls++
	m.mu.Unlock()

	select {
	case m.started <- struct{}{}:
	default:
	}
	if m.ignoreCtx {
		<-m.release
	} else {
		select {
		case <-m.release:
		case <-ctx.Done():
			m.cancelCh.Do(func() { close(m.canceled) })
			return ctx.Err()
		}
	}

	m.mu.Lock()
	m.finished = true
	m.mu.Unlock()
	return nil
}

func (m *drainMemory) callCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls
}

func (m *drainMemory) didFinish() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.finished
}

// newCompressEngine builds an engine whose async-compression gate is armed.
func newCompressEngine(tb testing.TB, mem types.MemoryProvider) *AgentEngine {
	tb.Helper()
	cfg := types.NewAgentConfig()
	cfg.EnableMemoryCompress = true
	cfg.MemoryCompressThreshold = 1
	cfg.CompactAfterTurns = 0
	return newTestEngineWith(tb, NewMockLLMProvider(), Options{Config: cfg, Memory: mem})
}

// triggerAsyncCompress runs one memory save that crosses the threshold and
// waits until the compression goroutine has entered CompressMemory.
func triggerAsyncCompress(t *testing.T, ae *AgentEngine, mem *drainMemory) {
	t.Helper()
	ae.saveToMemoryAndMaybeCompress(context.Background(),
		map[string]interface{}{"input": "hello", "role": "user"},
		map[string]interface{}{"output": "world"})
	select {
	case <-mem.started:
	case <-time.After(2 * time.Second):
		t.Fatal("async compression did not start")
	}
}

// TestEngineCloseWaitsForInFlightCompression verifies Close does not return
// while a compression goroutine is still writing to the provider.
func TestEngineCloseWaitsForInFlightCompression(t *testing.T) {
	mem := newDrainMemory(5, true)
	ae := newCompressEngine(t, mem)
	triggerAsyncCompress(t, ae, mem)

	closed := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		closed <- ae.Close(ctx)
	}()

	select {
	case err := <-closed:
		t.Fatalf("Close returned while compression was still in flight (err=%v)", err)
	case <-time.After(50 * time.Millisecond):
	}

	close(mem.release)
	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("Close: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not return after compression finished")
	}
	if !mem.didFinish() {
		t.Fatal("Close returned before the provider write completed")
	}
}

// TestEngineCloseTimesOut verifies a wedged provider cannot block Close
// forever: the caller's deadline wins and the timeout is reported.
func TestEngineCloseTimesOut(t *testing.T) {
	mem := newDrainMemory(5, true)
	ae := newCompressEngine(t, mem)
	triggerAsyncCompress(t, ae, mem)

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := ae.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Close = %v, want context.DeadlineExceeded", err)
	}

	close(mem.release)
	waitCtx, waitCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer waitCancel()
	if err := ae.Wait(waitCtx); err != nil {
		t.Fatalf("Wait after releasing the provider: %v", err)
	}
	if !mem.didFinish() {
		t.Fatal("provider should finish once released")
	}

	// Close is idempotent and now reports success.
	if err := ae.Close(context.Background()); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

// TestEngineCloseCancelsProvider verifies Close cancels the compression
// context so a cooperative provider aborts promptly.
func TestEngineCloseCancelsProvider(t *testing.T) {
	mem := newDrainMemory(5, false)
	ae := newCompressEngine(t, mem)
	triggerAsyncCompress(t, ae, mem)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := ae.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}
	select {
	case <-mem.canceled:
	case <-time.After(time.Second):
		t.Fatal("Close should cancel the provider's context")
	}
}

// TestEngineCloseRejectsNewCompression verifies no compression can be
// scheduled after Close; otherwise a late turn could write to a provider that
// has already been torn down.
func TestEngineCloseRejectsNewCompression(t *testing.T) {
	mem := newDrainMemory(5, false)
	ae := newCompressEngine(t, mem)
	triggerAsyncCompress(t, ae, mem)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := ae.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}

	before := mem.callCount()
	ae.saveToMemoryAndMaybeCompress(context.Background(),
		map[string]interface{}{"input": "late", "role": "user"},
		map[string]interface{}{"output": "write"})
	time.Sleep(50 * time.Millisecond)
	if got := mem.callCount(); got != before {
		t.Fatalf("compression scheduled after Close: calls = %d, want %d", got, before)
	}
}

// TestEngineWaitWithoutWork is the happy path: Wait returns immediately when
// nothing is in flight.
func TestEngineWaitWithoutWork(t *testing.T) {
	ae := newTestEngine(t, nil, types.NewAgentConfig())
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := ae.Wait(ctx); err != nil {
		t.Fatalf("Wait: %v", err)
	}
}

// TestAsyncTrackerWaitRacesWithLaunch exercises the public contract that Wait
// and launch may run concurrently. A sync.WaitGroup-based implementation can
// hit the "reused before previous Wait has returned" panic here; the idle
// channel implementation must not.
func TestAsyncTrackerWaitRacesWithLaunch(t *testing.T) {
	var tr asyncTracker
	tr.init()
	release := make(chan struct{})

	var launchers sync.WaitGroup
	for i := 0; i < 50; i++ {
		launchers.Add(1)
		go func() {
			defer launchers.Done()
			tr.launch(func(context.Context) { <-release })
		}()
	}

	var waiters sync.WaitGroup
	for i := 0; i < 20; i++ {
		waiters.Add(1)
		go func() {
			defer waiters.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
			defer cancel()
			_ = tr.wait(ctx)
		}()
	}
	waiters.Wait()
	close(release)
	launchers.Wait()

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := tr.wait(ctx); err != nil {
		t.Fatalf("final wait: %v", err)
	}
}
