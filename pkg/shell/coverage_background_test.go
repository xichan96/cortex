package shell

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestWithBackgroundMaxOutputBytes(t *testing.T) {
	tests := []struct {
		name string
		in   int
		want int
	}{
		{name: "zero disables the cap", in: 0, want: 0},
		{name: "negative disables the cap", in: -5, want: 0},
		{name: "positive sets the cap", in: 64, want: 64},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := NewBackgroundShellManager(WithBackgroundMaxOutputBytes(tt.in))
			if m.maxOutputBytes != tt.want {
				t.Fatalf("maxOutputBytes = %d, want %d", m.maxOutputBytes, tt.want)
			}
		})
	}

	if got := NewBackgroundShellManager().maxOutputBytes; got != DefaultBackgroundMaxOutputBytes {
		t.Fatalf("default maxOutputBytes = %d, want %d", got, DefaultBackgroundMaxOutputBytes)
	}
}

func TestBackgroundShellManagerGetKill(t *testing.T) {
	m := NewBackgroundShellManager()
	defer m.Cleanup()

	if _, ok := m.Get("missing"); ok {
		t.Fatal("Get returned a shell for an unknown ID")
	}
	if err := m.Kill("missing"); err == nil {
		t.Fatal("Kill accepted an unknown ID")
	}

	bs, err := m.Start(context.Background(), "", nil, "sleep 30")
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	got, ok := m.Get(bs.ID)
	if !ok || got != bs {
		t.Fatalf("Get(%q) = %v/%v, want the started shell", bs.ID, got, ok)
	}

	if err := m.Kill(bs.ID); err != nil {
		t.Fatalf("Kill: %v", err)
	}
	if _, ok := m.Get(bs.ID); ok {
		t.Fatal("Kill left the shell tracked")
	}

	// The cancellation must let the exec goroutine finish; otherwise goleak
	// would (rightly) flag it.
	select {
	case <-bs.done:
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled background shell did not exit")
	}
}

func TestBackgroundShellManagerFromContextNil(t *testing.T) {
	if mgr, ok := BackgroundShellManagerFromContext(nil); ok || mgr != nil {
		t.Fatalf("BackgroundShellManagerFromContext(nil) = %v/%v, want nil/false", mgr, ok)
	}

	// A typed-nil manager in the context must be rejected too.
	ctx := context.WithValue(context.Background(), backgroundManagerContextKey{}, (*BackgroundShellManager)(nil))
	if mgr, ok := BackgroundShellManagerFromContext(ctx); ok || mgr != nil {
		t.Fatalf("typed-nil manager returned: %v/%v", mgr, ok)
	}
}

// TestBackgroundShellManagerCloseNilContext covers the nil-context fallback in
// Close: a manager with no shells closes immediately.
func TestBackgroundShellManagerCloseNilContext(t *testing.T) {
	m := NewBackgroundShellManager()
	if err := m.Close(nil); err != nil {
		t.Fatalf("Close(nil) = %v, want nil", err)
	}
	// It stays closed and idempotent.
	if err := m.Close(nil); err != nil {
		t.Fatalf("second Close(nil) = %v, want nil", err)
	}
}

// TestBackgroundShellManagerCloseWaiterHonoursContext covers the branch where a
// caller observes an already-closing manager whose close has not finished: it
// must return its own context error instead of blocking.
func TestBackgroundShellManagerCloseWaiterHonoursContext(t *testing.T) {
	m := NewBackgroundShellManager()
	m.mu.Lock()
	m.closed = true // simulate a Close in progress whose closeDone is still open
	m.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := m.Close(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Close(cancelled ctx) = %v, want context.Canceled", err)
	}
}
