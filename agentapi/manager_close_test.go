package agentapi

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/xichan96/cortex/session"
	"github.com/xichan96/cortex/session/proto"
)

// blockingUsageStore blocks UpdateUsage until its context is done, recording
// whether a write completed after the store was marked closed. It models a
// store that is torn down while a usage write is in flight.
type blockingUsageStore struct {
	*runtimeStore

	entered chan struct{}
	done    chan struct{}
	once    sync.Once

	mu         sync.Mutex
	canceled   bool
	ctxErr     error
	closed     bool
	lateWrites int
	calls      int
}

func newBlockingUsageStore() *blockingUsageStore {
	return &blockingUsageStore{
		runtimeStore: newRuntimeStore(),
		entered:      make(chan struct{}),
		done:         make(chan struct{}),
	}
}

func (s *blockingUsageStore) UpdateUsage(ctx context.Context, _ string, _ string) error {
	s.mu.Lock()
	s.calls++
	s.mu.Unlock()
	s.once.Do(func() { close(s.entered) })
	<-ctx.Done()
	s.mu.Lock()
	s.canceled = true
	s.ctxErr = ctx.Err()
	if s.closed {
		s.lateWrites++
	}
	s.mu.Unlock()
	close(s.done)
	return ctx.Err()
}

func (s *blockingUsageStore) markClosed() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
}

func (s *blockingUsageStore) snapshot() (calls int, canceled bool, late int, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls, s.canceled, s.lateWrites, s.ctxErr
}

// usageRuntime emits a message followed by a token-usage event so the mapper
// spawns the async usage write.
type usageRuntime struct {
	events    chan *session.Event
	sendWG    sync.WaitGroup
	closeOnce sync.Once
}

func (r *usageRuntime) ID() string { return "usage-1" }
func (r *usageRuntime) Send(context.Context, []sessionproto.AgentMessagePart) (string, error) {
	r.sendWG.Add(1)
	go func() {
		defer r.sendWG.Done()
		r.events <- &session.Event{Type: session.EventTypeMessage, Content: "hi"}
		r.events <- &session.Event{
			Type:  session.EventTypeTokenUsage,
			Usage: &session.Usage{PromptTokens: 3, CompletionTokens: 2},
		}
		r.events <- &session.Event{Type: session.EventTypeDone}
	}()
	return "", nil
}
func (r *usageRuntime) Cancel(context.Context) error  { return nil }
func (r *usageRuntime) Events() <-chan *session.Event { return r.events }
func (r *usageRuntime) Close(context.Context) error {
	// End the event stream like a real runtime so Manager's pump can exit; see
	// fakeRuntime.Close.
	r.sendWG.Wait()
	r.closeOnce.Do(func() { close(r.events) })
	return nil
}

type usageFactory struct{ rt *usageRuntime }

func (f usageFactory) NewSession(context.Context, SessionConfig) (SessionRuntime, error) {
	return f.rt, nil
}

// TestManagerCloseDrainsInFlightUsage covers M7: the async OnUsage write must
// run on a manager-cancellable context and Close must drain it, so a store that
// is torn down right after Close can never observe a late usage write.
func TestManagerCloseDrainsInFlightUsage(t *testing.T) {
	store := newBlockingUsageStore()
	rt := &usageRuntime{events: make(chan *session.Event, 8)}
	mgr, err := NewManager(Options{Store: store, Runtime: usageFactory{rt: rt}})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := mgr.SendMessage(context.Background(), "u1", "c1", &sessionproto.MessageSendData{
		ClientMsgID: "cm-usage",
		ConvID:      "c1",
		Parts:       []sessionproto.AgentMessagePart{{Idx: 0, Type: sessionproto.AgentPartTypeText, Content: "hello"}},
	}); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}

	select {
	case <-store.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("async usage write never started")
	}

	closed := make(chan struct{})
	go func() {
		mgr.Close(context.Background())
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(3 * time.Second):
		t.Fatal("Close did not return")
	}

	// The store is only torn down once Close has returned; a write that lands
	// after this point is exactly the race M7 describes.
	store.markClosed()

	select {
	case <-store.done:
	case <-time.After(3 * time.Second):
		t.Fatal("in-flight usage write was never drained")
	}

	calls, canceled, late, ctxErr := store.snapshot()
	if calls == 0 {
		t.Fatal("UpdateUsage was not called")
	}
	if !canceled || ctxErr != context.Canceled {
		t.Fatalf("usage write context = %v, want context.Canceled (manager must cancel it)", ctxErr)
	}
	if late != 0 {
		t.Fatalf("usage wrote to a closed store %d time(s)", late)
	}
}
