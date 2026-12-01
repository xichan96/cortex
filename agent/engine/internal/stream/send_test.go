package stream

import (
	"context"
	"errors"
	"testing"

	"github.com/xichan96/cortex/agent/types"
)

func TestSend_Delivers(t *testing.T) {
	ch := make(chan types.StreamResult, 1)
	if !Send(context.Background(), ch, types.StreamResult{Type: "chunk", Content: "hi"}) {
		t.Fatal("Send reported failure on an open channel")
	}
	got := <-ch
	if got.Content != "hi" {
		t.Fatalf("got %+v", got)
	}
}

func TestSend_NilContextDelivers(t *testing.T) {
	ch := make(chan types.StreamResult, 1)
	if !Send(nil, ch, types.StreamResult{Type: "chunk"}) { //nolint:staticcheck // nil ctx is an explicit contract
		t.Fatal("nil ctx must behave like background")
	}
	<-ch
}

func TestSend_CancelledTurnDropsNonError(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ch := make(chan types.StreamResult) // unbuffered: would block without the guard

	// Deterministic: the select returns as soon as ctx.Done is ready, so this
	// cannot block even without a receiver.
	if Send(ctx, ch, types.StreamResult{Type: "chunk", Content: "x"}) {
		t.Fatal("cancelled ctx should report the send as not delivered")
	}
}

func TestSend_ErrorResultIsNeverDropped(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ch := make(chan types.StreamResult, 1) // buffered so the forced send cannot block
	boom := errors.New("boom")
	if !Send(ctx, ch, types.StreamResult{Type: "error", Error: boom}) {
		t.Fatal("error results must be delivered regardless of ctx")
	}
	got := <-ch
	if !errors.Is(got.Error, boom) {
		t.Fatalf("got %+v", got)
	}
}
