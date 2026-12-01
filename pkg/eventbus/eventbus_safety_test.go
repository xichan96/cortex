package eventbus

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// logCapture is a concurrency-safe slog sink used to prove that handler
// failures are not silently swallowed.
type logCapture struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (c *logCapture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.Write(p)
}

func (c *logCapture) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.String()
}

func captureSlog(t *testing.T) *logCapture {
	t.Helper()
	cap := &logCapture{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(cap, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return cap
}

type emitRecorder struct {
	calls  int
	values [][]interface{}
}

func (r *emitRecorder) record(values ...interface{}) {
	r.calls++
	r.values = append(r.values, values)
}

func TestStandardEmitBindsArguments(t *testing.T) {
	tests := []struct {
		name      string
		handler   func(r *emitRecorder) interface{}
		args      []interface{}
		wantErr   error
		wantCalls int
		verify    func(t *testing.T, r *emitRecorder)
	}{
		{
			name:      "zero parameters without arguments",
			handler:   func(r *emitRecorder) interface{} { return func() { r.record() } },
			wantCalls: 1,
		},
		{
			name:      "zero parameters ignore payload",
			handler:   func(r *emitRecorder) interface{} { return func() { r.record() } },
			args:      []interface{}{1, "x"},
			wantCalls: 1,
		},
		{
			name:      "nil bound to interface parameter",
			handler:   func(r *emitRecorder) interface{} { return func(v interface{}) { r.record(v) } },
			args:      []interface{}{nil},
			wantCalls: 1,
			verify: func(t *testing.T, r *emitRecorder) {
				t.Helper()
				if got := r.values[0][0]; got != nil {
					t.Fatalf("expected nil interface argument, got %#v", got)
				}
			},
		},
		{
			name:      "nil bound to pointer parameter",
			handler:   func(r *emitRecorder) interface{} { return func(p *int) { r.record(p) } },
			args:      []interface{}{nil},
			wantCalls: 1,
			verify: func(t *testing.T, r *emitRecorder) {
				t.Helper()
				p, ok := r.values[0][0].(*int)
				if !ok || p != nil {
					t.Fatalf("expected nil *int argument, got %#v", r.values[0][0])
				}
			},
		},
		{
			name:      "nil bound to slice parameter",
			handler:   func(r *emitRecorder) interface{} { return func(s []int) { r.record(s) } },
			args:      []interface{}{nil},
			wantCalls: 1,
			verify: func(t *testing.T, r *emitRecorder) {
				t.Helper()
				s, ok := r.values[0][0].([]int)
				if !ok || s != nil {
					t.Fatalf("expected nil []int argument, got %#v", r.values[0][0])
				}
			},
		},
		{
			name:    "nil rejected for value parameter",
			handler: func(r *emitRecorder) interface{} { return func(n int) { r.record(n) } },
			args:    []interface{}{nil},
			wantErr: ErrHandlerMismatch,
		},
		{
			name:    "type mismatch rejected",
			handler: func(r *emitRecorder) interface{} { return func(s string) { r.record(s) } },
			args:    []interface{}{42},
			wantErr: ErrHandlerMismatch,
		},
		{
			name: "multiple matching arguments",
			handler: func(r *emitRecorder) interface{} {
				return func(n int, s string, ok bool) { r.record(n, s, ok) }
			},
			args:      []interface{}{7, "x", true},
			wantCalls: 1,
			verify: func(t *testing.T, r *emitRecorder) {
				t.Helper()
				got := r.values[0]
				if got[0] != 7 || got[1] != "x" || got[2] != true {
					t.Fatalf("unexpected arguments: %#v", got)
				}
			},
		},
		{
			name: "multiple arguments wrong count",
			handler: func(r *emitRecorder) interface{} {
				return func(n int, s string) { r.record(n, s) }
			},
			args:    []interface{}{7},
			wantErr: ErrHandlerMismatch,
		},
		{
			name: "multiple arguments wrong type",
			handler: func(r *emitRecorder) interface{} {
				return func(n int, s string) { r.record(n, s) }
			},
			args:    []interface{}{7, 8},
			wantErr: ErrHandlerMismatch,
		},
		{
			name:    "single parameter extra arguments",
			handler: func(r *emitRecorder) interface{} { return func(n int) { r.record(n) } },
			args:    []interface{}{1, 2},
			wantErr: ErrHandlerMismatch,
		},
		{
			name:    "single parameter missing argument",
			handler: func(r *emitRecorder) interface{} { return func(n int) { r.record(n) } },
			wantErr: ErrHandlerMismatch,
		},
		{
			name: "legacy slice spread",
			handler: func(r *emitRecorder) interface{} {
				return func(n int, s string) { r.record(n, s) }
			},
			args:      []interface{}{[]interface{}{7, "x"}},
			wantCalls: 1,
			verify: func(t *testing.T, r *emitRecorder) {
				t.Helper()
				got := r.values[0]
				if got[0] != 7 || got[1] != "x" {
					t.Fatalf("unexpected arguments: %#v", got)
				}
			},
		},
		{
			name: "legacy slice wrong length",
			handler: func(r *emitRecorder) interface{} {
				return func(n int, s string) { r.record(n, s) }
			},
			args:    []interface{}{[]interface{}{7}},
			wantErr: ErrHandlerMismatch,
		},
		{
			name: "variadic arguments",
			handler: func(r *emitRecorder) interface{} {
				return func(prefix string, nums ...int) { r.record(prefix, nums) }
			},
			args:      []interface{}{"p", 1, 2, 3},
			wantCalls: 1,
			verify: func(t *testing.T, r *emitRecorder) {
				t.Helper()
				got := r.values[0]
				if got[0] != "p" {
					t.Fatalf("unexpected prefix: %#v", got[0])
				}
				nums, ok := got[1].([]int)
				if !ok || len(nums) != 3 || nums[0] != 1 || nums[2] != 3 {
					t.Fatalf("unexpected variadic args: %#v", got[1])
				}
			},
		},
		{
			name: "variadic without trailing arguments",
			handler: func(r *emitRecorder) interface{} {
				return func(nums ...int) { r.record(nums) }
			},
			wantCalls: 1,
			verify: func(t *testing.T, r *emitRecorder) {
				t.Helper()
				nums, ok := r.values[0][0].([]int)
				if !ok || len(nums) != 0 {
					t.Fatalf("expected empty variadic slice, got %#v", r.values[0][0])
				}
			},
		},
		{
			name:      "interface parameter accepts value",
			handler:   func(r *emitRecorder) interface{} { return func(v interface{}) { r.record(v) } },
			args:      []interface{}{42},
			wantCalls: 1,
			verify: func(t *testing.T, r *emitRecorder) {
				t.Helper()
				if r.values[0][0] != 42 {
					t.Fatalf("unexpected value: %#v", r.values[0][0])
				}
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := &emitRecorder{}
			bus := New()
			if err := bus.Slot("topic", tc.handler(rec)); err != nil {
				t.Fatalf("Slot failed: %v", err)
			}

			err := bus.EmitE("topic", tc.args...)
			if tc.wantErr == nil && err != nil {
				t.Fatalf("EmitE returned unexpected error: %v", err)
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("EmitE error = %v, want errors.Is(..., %v)", err, tc.wantErr)
			}
			if rec.calls != tc.wantCalls {
				t.Fatalf("handler calls = %d, want %d", rec.calls, tc.wantCalls)
			}
			if tc.verify != nil {
				tc.verify(t, rec)
			}
		})
	}
}

func TestStandardEmitErrorDoesNotBlockOtherHandlers(t *testing.T) {
	logs := captureSlog(t)
	bus := New()

	var goodCalls int
	if err := bus.Slot("topic", func(n int) {}); err != nil {
		t.Fatalf("Slot failed: %v", err)
	}
	if err := bus.Slot("topic", func() { goodCalls++ }); err != nil {
		t.Fatalf("Slot failed: %v", err)
	}

	err := bus.EmitE("topic", "not-an-int")
	if !errors.Is(err, ErrHandlerMismatch) {
		t.Fatalf("EmitE error = %v, want ErrHandlerMismatch", err)
	}
	if goodCalls != 1 {
		t.Fatalf("second handler calls = %d, want 1", goodCalls)
	}
	if !strings.Contains(logs.String(), "synchronous handler failed") {
		t.Fatalf("expected a logged failure, got %q", logs.String())
	}

	// Emit has no error return but must also not panic and must keep logging.
	bus.Emit("topic", "still-not-an-int")
	if goodCalls != 2 {
		t.Fatalf("second handler calls after Emit = %d, want 2", goodCalls)
	}
}

func TestStandardSyncHandlerPanicIsRecovered(t *testing.T) {
	logs := captureSlog(t)
	bus := New()

	bus.Slot("topic", func() { panic("boom") })
	err := bus.EmitE("topic")
	if !errors.Is(err, ErrHandlerPanic) {
		t.Fatalf("EmitE error = %v, want ErrHandlerPanic", err)
	}
	if !strings.Contains(err.Error(), "boom") {
		t.Fatalf("error should carry the panic value, got %v", err)
	}
	if !strings.Contains(logs.String(), "synchronous handler failed") {
		t.Fatalf("expected a logged failure, got %q", logs.String())
	}

	// Emit (no error return) must not panic either.
	bus.Emit("topic")
}

func TestStandardAsyncHandlerPanicIsRecovered(t *testing.T) {
	logs := captureSlog(t)
	bus := New()

	done := make(chan struct{})
	bus.SlotAsync("topic", func() { panic("async boom") }, false)
	bus.SlotAsync("topic", func() { close(done) }, false)

	bus.Emit("topic")
	bus.WaitAsync()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("non-panicking async handler did not run")
	}
	if !strings.Contains(logs.String(), "asynchronous handler failed") {
		t.Fatalf("expected a logged async failure, got %q", logs.String())
	}
	if !strings.Contains(logs.String(), "async boom") {
		t.Fatalf("expected the panic value in the log, got %q", logs.String())
	}
}

func TestStandardTransactionalHandlerPanicIsRecovered(t *testing.T) {
	logs := captureSlog(t)
	bus := New()

	done := make(chan struct{})
	bus.SlotAsync("topic", func() { panic("transactional boom") }, true)
	bus.SlotAsync("topic", func() { close(done) }, true)

	bus.Emit("topic")
	bus.WaitAsync()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("transactional batch stopped after the panicking handler")
	}
	if !strings.Contains(logs.String(), "transactional handler failed") {
		t.Fatalf("expected a logged transactional failure, got %q", logs.String())
	}
}

func TestStandardSlotRejectsInvalidHandlers(t *testing.T) {
	var nilFunc func()
	var nilIntFunc func(int)

	invalid := []struct {
		name string
		fn   interface{}
	}{
		{"untyped nil", nil},
		{"non-function", 42},
		{"typed nil func", nilFunc},
		{"typed nil func with args", nilIntFunc},
	}

	registrations := []struct {
		name string
		slot func(bus Bus, fn interface{}) error
	}{
		{"Slot", func(bus Bus, fn interface{}) error { return bus.Slot("topic", fn) }},
		{"SlotAsync", func(bus Bus, fn interface{}) error { return bus.SlotAsync("topic", fn, false) }},
		{"SlotOnce", func(bus Bus, fn interface{}) error { return bus.SlotOnce("topic", fn) }},
		{"SlotOnceAsync", func(bus Bus, fn interface{}) error { return bus.SlotOnceAsync("topic", fn) }},
	}

	for _, reg := range registrations {
		for _, tc := range invalid {
			t.Run(reg.name+"/"+tc.name, func(t *testing.T) {
				bus := New()
				err := reg.slot(bus, tc.fn)
				if !errors.Is(err, ErrInvalidHandler) {
					t.Fatalf("slot error = %v, want ErrInvalidHandler", err)
				}
				if bus.HasSlot("topic") {
					t.Fatal("invalid handler must not be registered")
				}
			})
		}
	}
}

func TestStandardUnslotInvalidHandlerDoesNotPanic(t *testing.T) {
	bus := New()
	registered := func() {}
	if err := bus.Slot("topic", registered); err != nil {
		t.Fatalf("Slot failed: %v", err)
	}

	if err := bus.Unslot("topic", "not a function"); !errors.Is(err, ErrInvalidHandler) {
		t.Fatalf("Unslot(non-func) error = %v, want ErrInvalidHandler", err)
	}
	if err := bus.Unslot("topic", nil); !errors.Is(err, ErrInvalidHandler) {
		t.Fatalf("Unslot(nil) error = %v, want ErrInvalidHandler", err)
	}
	if err := bus.Unslot("topic", func() {}); err == nil || !strings.Contains(err.Error(), "handler not found") {
		t.Fatalf("Unslot(unregistered) error = %v, want handler not found", err)
	}
	if err := bus.Unslot("missing", registered); err == nil || !strings.Contains(err.Error(), "topic not found") {
		t.Fatalf("Unslot(missing topic) error = %v, want topic not found", err)
	}
}

func TestStandardNilHandlerHandlersAreNotRegistered(t *testing.T) {
	bus := New()
	// Guard against regressions where a nil fn slipped through Slot and then
	// panicked inside reflect.Value.Call.
	if err := bus.Slot("topic", nil); err == nil {
		t.Fatal("Slot(nil) must fail")
	}
	if err := bus.SlotAsync("topic", nil, false); err == nil {
		t.Fatal("SlotAsync(nil) must fail")
	}
	if bus.HasSlot("topic") {
		t.Fatal("nil handlers must not be registered")
	}
}

func TestStandardAsyncHandlerBindingErrorIsLogged(t *testing.T) {
	logs := captureSlog(t)
	bus := New()

	var called int32
	bus.SlotAsync("topic", func(n int) { atomic.AddInt32(&called, 1) }, false)

	// Async failures cannot be returned by EmitE; they must reach the log.
	if err := bus.EmitE("topic", "not-an-int"); err != nil {
		t.Fatalf("EmitE should not report async binding failures, got %v", err)
	}
	bus.WaitAsync()

	if got := atomic.LoadInt32(&called); got != 0 {
		t.Fatalf("mismatched async handler calls = %d, want 0", got)
	}
	if !strings.Contains(logs.String(), "asynchronous handler failed") {
		t.Fatalf("expected a logged async binding failure, got %q", logs.String())
	}
}

func TestStandardOnceHandlerRunsOnce(t *testing.T) {
	bus := New()

	var calls int32
	if err := bus.SlotOnce("topic", func() { atomic.AddInt32(&calls, 1) }); err != nil {
		t.Fatalf("SlotOnce failed: %v", err)
	}

	bus.Emit("topic")
	bus.Emit("topic")
	bus.WaitAsync()

	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("once handler calls = %d, want 1", got)
	}
	if bus.HasSlot("topic") {
		t.Fatal("once handler should be removed after firing")
	}
}

func TestStandardOnceAsyncHandlerRunsOnce(t *testing.T) {
	bus := New()

	var calls int32
	done := make(chan struct{})
	bus.SlotOnceAsync("topic", func() {
		atomic.AddInt32(&calls, 1)
		close(done)
	})

	bus.Emit("topic")
	bus.Emit("topic")
	bus.WaitAsync()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("once async handler did not run")
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("once async handler calls = %d, want 1", got)
	}
}

func TestStandardOnceConcurrentEmit(t *testing.T) {
	bus := New()

	const emits = 100
	var onceCalls, normalCalls int32
	if err := bus.SlotOnce("topic", func() { atomic.AddInt32(&onceCalls, 1) }); err != nil {
		t.Fatalf("SlotOnce failed: %v", err)
	}
	if err := bus.Slot("topic", func() { atomic.AddInt32(&normalCalls, 1) }); err != nil {
		t.Fatalf("Slot failed: %v", err)
	}

	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < emits; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			bus.Emit("topic")
		}()
	}
	close(start)
	wg.Wait()
	bus.WaitAsync()

	if got := atomic.LoadInt32(&onceCalls); got != 1 {
		t.Fatalf("once handler calls = %d, want 1", got)
	}
	if got := atomic.LoadInt32(&normalCalls); got != emits {
		t.Fatalf("normal handler calls = %d, want %d (once removal must not delete it)", got, emits)
	}
}

func TestStandardWaitAsyncWaitsForAsyncHandlers(t *testing.T) {
	bus := New()

	entered := make(chan struct{})
	release := make(chan struct{})
	bus.SlotAsync("topic", func() {
		close(entered)
		<-release
	}, false)

	bus.Emit("topic")
	<-entered

	waited := make(chan struct{})
	go func() {
		bus.WaitAsync()
		close(waited)
	}()

	select {
	case <-waited:
		t.Fatal("WaitAsync returned while an async handler was still running")
	case <-time.After(20 * time.Millisecond):
	}

	close(release)
	select {
	case <-waited:
	case <-time.After(time.Second):
		t.Fatal("WaitAsync did not return after the async handler finished")
	}
}

func TestStandardGlobalEmitE(t *testing.T) {
	topic := "global." + t.Name()
	bus := GlobalBus

	called := false
	registered := func(n int) { called = true }
	if err := bus.Slot(topic, registered); err != nil {
		t.Fatalf("Slot failed: %v", err)
	}
	t.Cleanup(func() { _ = bus.Unslot(topic, registered) })

	if err := EmitE(topic, "wrong"); !errors.Is(err, ErrHandlerMismatch) {
		t.Fatalf("EmitE error = %v, want ErrHandlerMismatch", err)
	}
	if called {
		t.Fatal("handler must not run on binding mismatch")
	}
	if err := EmitE(topic, 1); err != nil {
		t.Fatalf("EmitE returned unexpected error: %v", err)
	}
	if !called {
		t.Fatal("handler did not run for a valid emit")
	}
}

func TestAsyncTrackerWaitSemantics(t *testing.T) {
	tracker := newAsyncTracker()
	tracker.add()

	waited := make(chan struct{})
	go func() {
		tracker.wait()
		close(waited)
	}()

	select {
	case <-waited:
		t.Fatal("wait returned while work was in flight")
	case <-time.After(20 * time.Millisecond):
	}

	tracker.add()
	tracker.done()

	select {
	case <-waited:
		t.Fatal("wait returned while work was still in flight")
	case <-time.After(20 * time.Millisecond):
	}

	tracker.done()
	select {
	case <-waited:
	case <-time.After(time.Second):
		t.Fatal("wait did not return once the tracker was idle")
	}
}

func TestAsyncTrackerConcurrentAddAndWait(t *testing.T) {
	tracker := newAsyncTracker()

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				tracker.add()
				tracker.done()
			}
		}()
	}
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				tracker.wait()
			}
		}()
	}
	wg.Wait()
	tracker.wait()
}

func TestRemoveHandlersByIdentity(t *testing.T) {
	var normalCalls int
	core := newBusCore()
	once := &internalHandler{invoke: func(any) error { return nil }, once: true, fnPtr: 1}
	normal := &internalHandler{invoke: func(any) error {
		normalCalls++
		return nil
	}, fnPtr: 2}
	core.add("topic", once)
	core.add("topic", normal)

	// Simulate Unslot winning the race before the emitter's deferred once
	// cleanup runs. Index-based removal would then delete the normal handler.
	if _, removed := core.unslot("topic", once.fnPtr); !removed {
		t.Fatal("expected once handler to be removed by Unslot")
	}
	core.removeHandlers("topic", []*internalHandler{once})

	if !core.hasSlot("topic") {
		t.Fatal("normal handler was removed by stale once cleanup")
	}

	_ = core.emit("topic", nil)
	if normalCalls != 1 {
		t.Fatalf("normal handler calls = %d, want 1", normalCalls)
	}
}

func TestStandardConcurrentEmitAndUnslot(t *testing.T) {
	bus := New()

	const (
		emitters = 8
		emits    = 100
	)

	var normalCalls int32
	var onceCalls int32
	normal := func() { atomic.AddInt32(&normalCalls, 1) }
	once := func() { atomic.AddInt32(&onceCalls, 1) }

	if err := bus.Slot("topic", normal); err != nil {
		t.Fatalf("Slot failed: %v", err)
	}
	if err := bus.SlotOnce("topic", once); err != nil {
		t.Fatalf("SlotOnce failed: %v", err)
	}

	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < emitters; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for j := 0; j < emits; j++ {
				bus.Emit("topic")
				if j%10 == 0 {
					_ = bus.Unslot("topic", once)
				}
			}
		}()
	}
	close(start)
	wg.Wait()
	bus.WaitAsync()

	if got := atomic.LoadInt32(&normalCalls); got != emitters*emits {
		t.Fatalf("normal handler calls = %d, want %d", got, emitters*emits)
	}
	if got := atomic.LoadInt32(&onceCalls); got > 1 {
		t.Fatalf("once handler calls = %d, want at most 1", got)
	}
}

func TestStandardTransactionalAsyncRunsInEmitOrder(t *testing.T) {
	bus := New()

	const emits = 50
	var mu sync.Mutex
	var order []int
	bus.SlotAsync("topic", func(n int) {
		mu.Lock()
		order = append(order, n)
		mu.Unlock()
		time.Sleep(time.Millisecond / 10)
	}, true)

	for i := 0; i < emits; i++ {
		bus.Emit("topic", i)
	}
	bus.WaitAsync()

	mu.Lock()
	defer mu.Unlock()
	if len(order) != emits {
		t.Fatalf("executed %d transactional handlers, want %d", len(order), emits)
	}
	for i, got := range order {
		if got != i {
			t.Fatalf("transactional order[%d] = %d, want %d (full order: %v)", i, got, i, order)
		}
	}
}

func TestStandardTransactionalAsyncBatchesDoNotOverlap(t *testing.T) {
	bus := New()

	var inFlight, maxInFlight int32
	bus.SlotAsync("topic", func(n int) {
		cur := atomic.AddInt32(&inFlight, 1)
		for {
			prev := atomic.LoadInt32(&maxInFlight)
			if cur <= prev || atomic.CompareAndSwapInt32(&maxInFlight, prev, cur) {
				break
			}
		}
		time.Sleep(time.Millisecond)
		atomic.AddInt32(&inFlight, -1)
	}, true)

	const emits = 10
	var wg sync.WaitGroup
	for i := 0; i < emits; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			bus.Emit("topic", n)
		}(i)
	}
	wg.Wait()
	bus.WaitAsync()

	if got := atomic.LoadInt32(&maxInFlight); got != 1 {
		t.Fatalf("max concurrent transactional handlers = %d, want 1", got)
	}
}
