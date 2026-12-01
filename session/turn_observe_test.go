package session

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/types"
)

func TestTurnErrorTypes(t *testing.T) {
	base := errors.New("boom")
	canceled := TurnCanceledError{Err: base}
	if canceled.Error() != "boom" || !errors.Is(canceled, base) {
		t.Errorf("TurnCanceledError = %q / unwrap mismatch", canceled.Error())
	}
	if (TurnCanceledError{}).Error() != "turn canceled" {
		t.Errorf("empty TurnCanceledError = %q", (TurnCanceledError{}).Error())
	}

	closed := TurnSessionClosedError{Err: base}
	if closed.Error() != "boom" || !errors.Is(closed, base) {
		t.Errorf("TurnSessionClosedError = %q / unwrap mismatch", closed.Error())
	}
	if (TurnSessionClosedError{}).Error() != "session closed" {
		t.Errorf("empty TurnSessionClosedError = %q", (TurnSessionClosedError{}).Error())
	}
}

func TestObserveOneUserTurnNilSession(t *testing.T) {
	if _, _, err := ObserveOneUserTurn(context.Background(), nil, types.NewAgentInput("x")); err == nil {
		t.Fatal("nil session must fail")
	}
}

// inertObserveSession builds a session literal with an unbuffered input so the
// caller context decides the send branch without a run loop consuming it.
func inertObserveSession(id string) *Session {
	ctx, cancel := context.WithCancel(context.Background())
	return &Session{
		id:        id,
		input:     make(chan interface{}),
		output:    make(chan *Event, 4),
		ctx:       ctx,
		cancel:    cancel,
		config:    DefaultConfig(),
		observers: make(map[string]Observer),
	}
}

func TestObserveOneUserTurnCanceledBeforeSend(t *testing.T) {
	s := inertObserveSession("obs-cancel")
	defer s.cancel()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, ok, err := ObserveOneUserTurn(ctx, s, types.NewAgentInput("x"))
	var canceled TurnCanceledError
	if ok || !errors.As(err, &canceled) {
		t.Fatalf("ok=%v err=%v, want TurnCanceledError", ok, err)
	}
	if len(s.observers) != 0 {
		t.Fatalf("observer leaked: %d", len(s.observers))
	}
}

func TestObserveOneUserTurnSessionClosed(t *testing.T) {
	s := inertObserveSession("obs-closed")
	s.input = make(chan interface{}, 1)
	defer s.cancel()

	errCh := make(chan error, 1)
	go func() {
		_, _, err := ObserveOneUserTurn(context.Background(), s, types.NewAgentInput("x"))
		errCh <- err
	}()

	// The turn never completes (no run loop), so canceling the session context
	// is what must unblock the observer.
	s.cancel()
	select {
	case err := <-errCh:
		var closed TurnSessionClosedError
		if !errors.As(err, &closed) {
			t.Fatalf("err = %v, want TurnSessionClosedError", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("observer did not return after session close")
	}
}
