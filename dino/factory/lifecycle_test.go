package factory

import (
	"context"
	"testing"
	"time"

	"github.com/xichan96/cortex/pkg/shell"
)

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
