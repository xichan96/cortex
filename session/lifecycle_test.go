package session

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/engine"
	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/pkg/shell"
)

// blockingMemory is a MemoryProvider whose compression blocks until the test
// releases it, modelling a provider write that is still in flight when the
// session is closed.
type blockingMemory struct {
	started chan struct{}
	release chan struct{}

	mu       sync.Mutex
	finished bool
}

func newBlockingMemory() *blockingMemory {
	return &blockingMemory{
		started: make(chan struct{}, 1),
		release: make(chan struct{}),
	}
}

func (m *blockingMemory) LoadMemoryVariables(context.Context) (map[string]interface{}, error) {
	return nil, nil
}

func (m *blockingMemory) SaveContext(context.Context, map[string]interface{}, map[string]interface{}) error {
	return nil
}

func (m *blockingMemory) Clear(context.Context) error { return nil }

func (m *blockingMemory) GetChatHistory(context.Context) ([]types.Message, error) {
	return nil, nil
}

func (m *blockingMemory) StoredMessageCount(context.Context) (int, error) { return 5, nil }

func (m *blockingMemory) CompressMemory(context.Context, types.LLMProvider, int) error {
	select {
	case m.started <- struct{}{}:
	default:
	}
	<-m.release
	m.mu.Lock()
	m.finished = true
	m.mu.Unlock()
	return nil
}

func (m *blockingMemory) didFinish() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.finished
}

// TestSessionOwnsBackgroundManager verifies every session resolves a manager
// from its context (or creates one), and that Close terminates its shells.
func TestSessionOwnsBackgroundManager(t *testing.T) {
	s := NewSession(SessionOptions{ID: "bg-close", Factory: fakeFactory{}, Ctx: context.Background(), Config: DefaultConfig(), Wake: NoWakeSource()})
	if s.bgManager == nil {
		t.Fatal("session should own a background manager")
	}

	bs, err := s.bgManager.Start(context.Background(), "", nil, "sleep 30")
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	s.Close()
	if !bs.IsDone() {
		t.Fatal("background shell should be terminated by Close")
	}
	if _, err := s.bgManager.Start(context.Background(), "", nil, "true"); err == nil {
		t.Fatal("manager should be closed after session Close")
	}

	// Repeated Close is idempotent and must not panic or hang.
	s.Close()
}

// TestSessionUsesInjectedBackgroundManager verifies a manager supplied on the
// context (the factory path) is adopted rather than replaced, so the factory
// and the session close the same instance.
func TestSessionUsesInjectedBackgroundManager(t *testing.T) {
	mgr := shell.NewBackgroundShellManager()
	ctx := shell.WithBackgroundShellManager(context.Background(), mgr)

	s := NewSession(SessionOptions{ID: "bg-inject", Factory: fakeFactory{}, Ctx: ctx, Config: DefaultConfig(), Wake: NoWakeSource()})
	if s.bgManager != mgr {
		t.Fatal("session should adopt the injected manager")
	}

	if _, err := mgr.Start(context.Background(), "", nil, "sleep 30"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	s.Close()
	if _, err := mgr.Start(context.Background(), "", nil, "true"); err == nil {
		t.Fatal("injected manager should be closed by session Close")
	}
}

// TestSessionCloseWaitsForInFlightCompression drives a real turn that triggers
// asynchronous compression, then verifies Close blocks until the provider
// write finishes — so the provider is never closed underneath a live write.
func TestSessionCloseWaitsForInFlightCompression(t *testing.T) {
	mem := newBlockingMemory()
	cfg := types.NewAgentConfig()
	cfg.EnableMemoryCompress = true
	cfg.MemoryCompressThreshold = 1
	eng := mustEngine(t, &streamProvider{}, engine.Options{Config: cfg, Memory: mem})

	s := NewSession(SessionOptions{ID: "compress-drain", Agent: eng, Factory: fakeFactory{}, Ctx: context.Background(), Config: DefaultConfig(), Wake: NoWakeSource()})
	s.Start()

	s.Input() <- "hello"
	select {
	case <-mem.started:
	case <-time.After(5 * time.Second):
		t.Fatal("turn did not trigger async compression")
	}

	closed := make(chan struct{})
	go func() {
		s.Close()
		close(closed)
	}()

	select {
	case <-closed:
		t.Fatal("Close returned while compression was still writing")
	case <-time.After(50 * time.Millisecond):
	}

	close(mem.release)
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not return after compression finished")
	}
	if !mem.didFinish() {
		t.Fatal("Close returned before the provider write completed")
	}

	// Close is idempotent after the drain.
	s.Close()
}
