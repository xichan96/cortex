package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/extensions"
)

func TestFrameTypeString(t *testing.T) {
	cases := map[FrameType]string{
		FrameRequest:  "request",
		FrameResponse: "response",
		FrameError:    "error",
		FrameEvent:    "event",
		FrameCancel:   "cancel",
		FramePing:     "ping",
		FrameType(99): "frame(99)",
	}
	for typ, want := range cases {
		if got := typ.String(); got != want {
			t.Errorf("%d.String() = %q, want %q", typ, got, want)
		}
	}
}

func TestRPCErrorFormatting(t *testing.T) {
	var nilErr *RPCError
	if got := nilErr.Error(); got != "<nil>" {
		t.Fatalf("nil error = %q", got)
	}
	if got := (&RPCError{Message: "boom"}).Error(); got != "pluginhost: boom" {
		t.Fatalf("code 0 = %q", got)
	}
	if got := (&RPCError{Code: CodeInternal, Message: "boom"}).Error(); got != "pluginhost: rpc error -32603: boom" {
		t.Fatalf("coded = %q", got)
	}
}

func TestDecodeRPCError(t *testing.T) {
	err := decodeRPCError(Frame{})
	rpc, ok := err.(*RPCError)
	if !ok || rpc.Code != CodeInternal || rpc.Message != "empty error frame" {
		t.Fatalf("empty frame = %#v", err)
	}

	err = decodeRPCError(Frame{JSON: []byte("{not json")})
	rpc, ok = err.(*RPCError)
	if !ok || rpc.Code != CodeInternal || rpc.Message != "{not json" {
		t.Fatalf("bad json = %#v", err)
	}

	err = decodeRPCError(Frame{JSON: []byte(`{"code":-1,"message":"nope"}`)})
	rpc, ok = err.(*RPCError)
	if !ok || rpc.Code != -1 || rpc.Message != "nope" {
		t.Fatalf("coded = %#v", err)
	}
}

func TestDecodeResultVariants(t *testing.T) {
	if out, err := decodeResult(Frame{}, "m"); err != nil || out != nil {
		t.Fatalf("empty = %s/%v", out, err)
	}
	if _, err := decodeResult(Frame{JSON: []byte("{not json")}, "m"); err == nil {
		t.Fatal("invalid response must fail")
	}
	out, err := decodeResult(Frame{JSON: []byte(`{"result":{"a":1}}`)}, "m")
	if err != nil || string(out) != `{"a":1}` {
		t.Fatalf("result = %s/%v", out, err)
	}
}

func TestOptionsNormalized(t *testing.T) {
	opts := Options{Timeout: 0, MaxRestarts: 0}.normalized()
	if opts.Timeout != DefaultTimeout || opts.MaxRestarts != DefaultMaxRestarts {
		t.Fatalf("defaults = %+v", opts)
	}
	opts = Options{Timeout: time.Second, MaxRestarts: -5}.normalized()
	if opts.Timeout != time.Second || opts.MaxRestarts != 0 {
		t.Fatalf("negative restarts = %+v", opts)
	}
}

func TestNilHostMethods(t *testing.T) {
	var h *Host
	if got := h.Info(); got.Name != "" {
		t.Fatalf("nil Info = %+v", got)
	}
	if err := h.Shutdown(context.Background()); err != nil {
		t.Fatalf("nil Shutdown: %v", err)
	}
	if err := h.Close(); err != nil {
		t.Fatalf("nil Close: %v", err)
	}
}

func TestHostArgumentValidation(t *testing.T) {
	h := startHelper(t, "echo", Options{Timeout: 5 * time.Second})
	// Nil contexts are normalized instead of panicking.
	if _, err := h.ListTools(nil); err != nil {
		t.Fatalf("ListTools(nil): %v", err)
	}
	if _, err := h.CallToolStream(context.Background(), "", nil, nil); err == nil {
		t.Fatal("empty tool name must fail")
	}
	if _, err := h.Emit(context.Background(), "", EmitGate, nil); err == nil {
		t.Fatal("empty event must fail")
	}
	// An unknown kind is still forwarded (downgraded to a notification).
	if _, err := h.Emit(context.Background(), "evt", EmitKind("weird"), json.RawMessage(`{}`)); err != nil {
		t.Fatalf("Emit unknown kind: %v", err)
	}
}

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }

func newUnitSession() *session {
	return &session{
		stdin:   nopWriteCloser{&bytes.Buffer{}},
		pending: make(map[uint32]*pendingCall),
		deadCh:  make(chan struct{}),
	}
}

type errorWriter struct{}

func (errorWriter) Write([]byte) (int, error) { return 0, errors.New("write failed") }
func (errorWriter) Close() error              { return nil }

func TestSessionCallEncodingErrors(t *testing.T) {
	s := newUnitSession()
	if _, err := s.call(context.Background(), "m", make(chan int), nil); err == nil {
		t.Fatal("unencodable params must fail")
	}

	s = newUnitSession()
	s.stdin = errorWriter{}
	if _, err := s.call(context.Background(), "m", nil, nil); err == nil {
		t.Fatal("write failure must fail")
	}

	s = newUnitSession()
	s.stdin = errorWriter{}
	close(s.deadCh)
	if _, err := s.call(context.Background(), "m", nil, nil); !errors.Is(err, ErrPluginExited) {
		t.Fatalf("dead session write = %v", err)
	}
}

func TestSessionCallContextCancel(t *testing.T) {
	s := newUnitSession()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := s.call(ctx, "m", nil, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("cancel took too long")
	}
	if len(s.pending) != 0 {
		t.Fatalf("pending call leaked: %d", len(s.pending))
	}
}

func TestSessionDispatch(t *testing.T) {
	s := newUnitSession()

	// Unknown response id is ignored.
	s.dispatch(Frame{Type: FrameResponse, ID: 42})

	resp := newPendingCall(1, nil)
	s.mu.Lock()
	s.pending[1] = resp
	s.mu.Unlock()
	s.dispatch(Frame{Type: FrameResponse, ID: 1, JSON: []byte(`{"result":1}`)})
	select {
	case got := <-resp.results:
		if got.err != nil || got.frame.ID != 1 {
			t.Fatalf("result = %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("response was not delivered")
	}

	// Ping/cancel frames are no-ops.
	s.dispatch(Frame{Type: FramePing})
	s.dispatch(Frame{Type: FrameCancel})

	// Invalid event JSON is dropped.
	s.dispatch(Frame{Type: FrameEvent, ID: 1, JSON: []byte("{not json")})

	// A pending call without an update handler ignores events.
	noHandler := newPendingCall(2, nil)
	s.mu.Lock()
	s.pending[2] = noHandler
	s.mu.Unlock()
	s.dispatch(Frame{Type: FrameEvent, ID: 2, JSON: []byte(`{"event":"e"}`)})
	if len(noHandler.updates) != 0 {
		t.Fatal("event delivered without a handler")
	}

	// Events are routed by the id inside the payload (falling back to the
	// frame id) and buffered for the call loop to hand to the handler.
	withHandler := newPendingCall(3, func(ToolUpdate) error { return nil })
	s.mu.Lock()
	s.pending[3] = withHandler
	s.mu.Unlock()
	s.dispatch(Frame{Type: FrameEvent, ID: 99, JSON: []byte(`{"event":"one","id":3}`)})
	s.dispatch(Frame{Type: FrameEvent, ID: 3, JSON: []byte(`{"event":"two"}`)})
	if len(withHandler.updates) != 2 {
		t.Fatalf("buffered updates = %d", len(withHandler.updates))
	}
	if first, second := <-withHandler.updates, <-withHandler.updates; first.Event != "one" || second.Event != "two" {
		t.Fatalf("events = %q, %q", first.Event, second.Event)
	}
}

func TestDrainUpdatesHandlerError(t *testing.T) {
	want := errors.New("stop")
	p := newPendingCall(1, func(ToolUpdate) error { return want })
	p.updates <- ToolUpdate{Event: "e"}
	if err := drainUpdates(p); !errors.Is(err, want) {
		t.Fatalf("err = %v", err)
	}
	if err := drainUpdates(newPendingCall(2, nil)); err != nil {
		t.Fatalf("no handler = %v", err)
	}
}

func TestReadLoopMarksSessionDead(t *testing.T) {
	s := newUnitSession()
	// A length prefix below the minimum header size is malformed.
	s.stdout = io.NopCloser(bytes.NewReader([]byte{0, 0, 0, 1}))
	s.readLoop()
	if !s.isDead() {
		t.Fatal("session not marked dead after a malformed frame")
	}
	if s.err() == nil {
		t.Fatal("exit error not recorded")
	}
}

func TestPluginExtensionNaming(t *testing.T) {
	var nilExt *PluginExtension
	if nilExt.Name() != "" {
		t.Fatal("nil extension has a name")
	}
	if err := nilExt.Shutdown(context.Background()); err != nil {
		t.Fatalf("nil Shutdown: %v", err)
	}
	if err := nilExt.Init(context.Background(), &extensions.API{}); !errors.Is(err, ErrNilHost) {
		t.Fatalf("nil Init = %v", err)
	}

	if ext := NewPluginExtension("", nil); ext.Name() != "plugin" {
		t.Fatalf("nil host name = %q", ext.Name())
	}

	h := startHelper(t, "echo", Options{Timeout: 5 * time.Second})
	if ext := NewPluginExtension("", h); ext.Name() != "fake-plugin" {
		t.Fatalf("derived name = %q", ext.Name())
	}
	if err := NewPluginExtension("acme", h).Init(context.Background(), &extensions.API{}); !errors.Is(err, ErrNoToolRegistrar) {
		t.Fatalf("nil registrar = %v", err)
	}
}

func TestPluginToolDescriptionAndEmptyInput(t *testing.T) {
	h := startHelper(t, "echo", Options{Timeout: 5 * time.Second})
	tool := NewPluginTool(h, ToolSpec{Name: "echo", Description: "desc"})
	if tool.Description() != "desc" || tool.Name() != "echo" {
		t.Fatalf("tool = %q/%q", tool.Name(), tool.Description())
	}
	// Empty input is normalized to an empty object.
	out, err := tool.Execute(context.Background(), nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out == nil {
		t.Fatal("empty result")
	}
}
