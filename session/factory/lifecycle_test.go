package factory

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/hooks"
	"github.com/xichan96/cortex/pkg/shell"
)

// blockingTracer simulates slow teardown (drain + fsync). Close signals closed
// on entry and blocks until release is closed.
type blockingTracer struct {
	closed  chan struct{}
	release chan struct{}
	once    sync.Once
}

func newBlockingTracer() *blockingTracer {
	return &blockingTracer{closed: make(chan struct{}), release: make(chan struct{})}
}

func (b *blockingTracer) Record(hooks.TraceEvent) {}
func (b *blockingTracer) Flush() error            { return nil }
func (b *blockingTracer) Close() error {
	b.once.Do(func() { close(b.closed) })
	<-b.release
	return nil
}

// waitFor runs fn in a goroutine and fails the test if it does not return
// within d. It is used to prove that the factory lock is not held by a slow
// teardown path.
func waitFor(t *testing.T, d time.Duration, what string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("%s blocked for more than %v", what, d)
	}
}

// TestCloseSessionSlowTeardownDoesNotBlockFactoryLock is the H5 regression
// guard: a session whose Close/drain is slow must not hold f.mu while it runs,
// so unrelated lookups and session creation keep working.
func TestCloseSessionSlowTeardownDoesNotBlockFactoryLock(t *testing.T) {
	factory, err := NewDinoFactory(getTestConfig())
	if err != nil {
		t.Fatalf("NewDinoFactory: %v", err)
	}
	impl := factory.(*dinoFactory)
	tracer := newBlockingTracer()
	defer func() {
		select {
		case <-tracer.release:
		default:
			close(tracer.release)
		}
		_ = factory.Shutdown(context.Background())
	}()

	if _, err := factory.CreateSession(context.Background(), "slow-close"); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	impl.traceMu.Lock()
	impl.sessionTracers["slow-close"] = tracer
	impl.traceMu.Unlock()

	closed := make(chan struct{})
	go func() {
		factory.CloseSession("slow-close")
		close(closed)
	}()

	select {
	case <-tracer.closed:
	case <-time.After(5 * time.Second):
		t.Fatal("CloseSession never reached the slow tracer close")
	}

	// The session is already detached from the map, and the factory lock must
	// be free while the tracer close is still blocked.
	waitFor(t, 2*time.Second, "GetSession during slow CloseSession", func() {
		if got := factory.GetSession("slow-close"); got != nil {
			t.Errorf("GetSession(slow-close) = %+v, want nil after detachment", got)
		}
	})
	waitFor(t, 2*time.Second, "CreateSession during slow CloseSession", func() {
		if _, err := factory.CreateSession(context.Background(), "other-session"); err != nil {
			t.Errorf("CreateSession(other-session): %v", err)
		}
	})
	waitFor(t, 2*time.Second, "CloseSession of another session during slow CloseSession", func() {
		factory.CloseSession("other-session")
	})

	close(tracer.release)
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("CloseSession did not finish after the tracer was released")
	}
}

// TestShutdownTimeoutReleasesFactoryLock is the H4 regression guard: when
// Shutdown returns because its context expired, the background cleanup may
// still be running, but it must not keep f.mu held.
func TestShutdownTimeoutReleasesFactoryLock(t *testing.T) {
	factory, err := NewDinoFactory(getTestConfig())
	if err != nil {
		t.Fatalf("NewDinoFactory: %v", err)
	}
	impl := factory.(*dinoFactory)
	tracer := newBlockingTracer()

	impl.traceMu.Lock()
	impl.sessionTracers["stuck"] = tracer
	impl.traceMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	err = factory.Shutdown(ctx)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Shutdown error = %v, want context deadline exceeded", err)
	}

	// The shutdown goroutine is still blocked inside tracer.Close, yet the
	// factory lock must be acquirable.
	waitFor(t, 2*time.Second, "f.mu after Shutdown timeout", func() {
		impl.mu.Lock()
		impl.mu.Unlock()
	})

	// Release the cleanup goroutine; it finishes on its own after the test.
	close(tracer.release)
}

// startFactoryShell creates a session and starts a long-running background
// shell on the manager the factory tracks for it.
func startFactoryShell(t *testing.T, factory DinoFactory, sessionID string) *shellHandle {
	t.Helper()
	impl, ok := factory.(*dinoFactory)
	if !ok {
		t.Fatalf("unexpected factory type %T", factory)
	}
	if _, err := factory.CreateSession(context.Background(), sessionID); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	mgr := impl.sessionBgManagers[sessionID]
	if mgr == nil {
		t.Fatal("factory did not track a per-session background manager")
	}
	bs, err := mgr.Start(context.Background(), "", nil, "sleep 30")
	if err != nil {
		t.Fatalf("Start background shell: %v", err)
	}
	return &shellHandle{factory: impl, sessionID: sessionID, done: bs}
}

type shellHandle struct {
	factory   *dinoFactory
	sessionID string
	done      *shell.BackgroundShell
}

// TestFactoryCloseSessionStopsBackgroundShells verifies closing one session
// terminates only that session's background jobs and drops the factory's
// handle.
func TestFactoryCloseSessionStopsBackgroundShells(t *testing.T) {
	factory, err := NewDinoFactory(getTestConfig())
	if err != nil {
		t.Fatalf("NewDinoFactory: %v", err)
	}
	defer factory.Shutdown(context.Background())

	h := startFactoryShell(t, factory, "bg-close-session")
	factory.CloseSession(h.sessionID)

	if !h.done.IsDone() {
		t.Fatal("background shell should be terminated by CloseSession")
	}
	if _, exists := h.factory.sessionBgManagers[h.sessionID]; exists {
		t.Fatal("factory should drop the manager handle after CloseSession")
	}

	// CloseSession is idempotent.
	factory.CloseSession(h.sessionID)
}

// TestFactoryShutdownStopsBackgroundShells verifies Shutdown terminates every
// tracked background shell, whether or not the session was closed first.
func TestFactoryShutdownStopsBackgroundShells(t *testing.T) {
	factory, err := NewDinoFactory(getTestConfig())
	if err != nil {
		t.Fatalf("NewDinoFactory: %v", err)
	}

	h := startFactoryShell(t, factory, "bg-shutdown-session")

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := factory.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	if !h.done.IsDone() {
		t.Fatal("background shell should be terminated by Shutdown")
	}
	if len(h.factory.sessionBgManagers) != 0 {
		t.Fatalf("factory still tracks %d background managers", len(h.factory.sessionBgManagers))
	}

	// Shutdown is idempotent.
	if err := factory.Shutdown(context.Background()); err != nil {
		t.Fatalf("second Shutdown: %v", err)
	}
}
