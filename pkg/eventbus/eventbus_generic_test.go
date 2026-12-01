package eventbus

import (
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestGenericBusNilHandlerIsIgnored(t *testing.T) {
	logs := captureSlog(t)
	bus := NewGeneric[int]()

	// The generic API has no error return; a nil handler must be reported and
	// skipped instead of panicking later inside the handler call.
	bus.Slot("topic", nil)
	bus.SlotAsync("topic", nil, false)
	bus.SlotOnce("topic", nil)
	bus.SlotOnceAsync("topic", nil)

	if bus.HasSlot("topic") {
		t.Fatal("nil handlers must not be registered")
	}
	bus.Emit("topic", 1) // must not panic
	bus.WaitAsync()

	if !strings.Contains(logs.String(), "nil handler") {
		t.Fatalf("expected a logged nil-handler diagnostic, got %q", logs.String())
	}
}

func TestGenericBusEmitNilPointer(t *testing.T) {
	bus := NewGeneric[*int]()

	called := false
	bus.Slot("topic", func(p *int) {
		called = true
		if p != nil {
			t.Errorf("expected nil pointer, got %v", *p)
		}
	})

	bus.Emit("topic", nil)
	if !called {
		t.Fatal("handler did not run for a typed nil pointer event")
	}
}

func TestGenericBusEmitNilInterface(t *testing.T) {
	bus := NewGeneric[any]()

	called := false
	bus.Slot("topic", func(v any) {
		called = true
		if v != nil {
			t.Errorf("expected nil event, got %#v", v)
		}
	})

	// Emitting nil for an interface-typed T reaches the bus as a nil any and
	// must not panic on the type assertion.
	bus.Emit("topic", nil)
	if !called {
		t.Fatal("handler did not run for a nil interface event")
	}
}

func TestGenericBusSyncPanicIsRecovered(t *testing.T) {
	logs := captureSlog(t)
	bus := NewGeneric[int]()

	bus.Slot("topic", func(int) { panic("generic boom") })
	bus.Emit("topic", 1) // must not panic

	if !strings.Contains(logs.String(), "handler failed") || !strings.Contains(logs.String(), "generic boom") {
		t.Fatalf("expected a logged panic with its value, got %q", logs.String())
	}
}

func TestGenericBusAsyncPanicIsRecovered(t *testing.T) {
	logs := captureSlog(t)
	bus := NewGeneric[int]()

	done := make(chan struct{})
	bus.SlotAsync("topic", func(int) { panic("generic async boom") }, false)
	bus.SlotAsync("topic", func(int) { close(done) }, false)

	bus.Emit("topic", 1)
	bus.WaitAsync()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("non-panicking async handler did not run")
	}
	if !strings.Contains(logs.String(), "asynchronous handler failed") {
		t.Fatalf("expected a logged async failure, got %q", logs.String())
	}
}

func TestGenericBusOnceConcurrentEmit(t *testing.T) {
	bus := NewGeneric[int]()

	const emits = 100
	var onceCalls, normalCalls int32
	bus.SlotOnce("topic", func(int) { atomic.AddInt32(&onceCalls, 1) })
	bus.Slot("topic", func(int) { atomic.AddInt32(&normalCalls, 1) })

	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < emits; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			bus.Emit("topic", 1)
		}()
	}
	close(start)
	wg.Wait()
	bus.WaitAsync()

	if got := atomic.LoadInt32(&onceCalls); got != 1 {
		t.Fatalf("once handler calls = %d, want 1", got)
	}
	if got := atomic.LoadInt32(&normalCalls); got != emits {
		t.Fatalf("normal handler calls = %d, want %d", got, emits)
	}
}

func TestGenericBusUnslot(t *testing.T) {
	bus := NewGeneric[int]()

	handler := func(int) {}
	bus.Slot("topic", handler)
	if !bus.HasSlot("topic") {
		t.Fatal("expected a registered handler")
	}
	if !bus.Unslot("topic", handler) {
		t.Fatal("Unslot should report removal")
	}
	if bus.HasSlot("topic") {
		t.Fatal("topic should be empty after Unslot")
	}
	if bus.Unslot("topic", handler) {
		t.Fatal("Unslot on a missing topic should return false")
	}
	if bus.Unslot("topic", nil) {
		t.Fatal("Unslot(nil) should return false")
	}
}

func TestGenericBusConcurrentEmitAndUnslot(t *testing.T) {
	bus := NewGeneric[int]()

	const (
		emitters = 8
		emits    = 100
	)

	var normalCalls int32
	normal := func(int) { atomic.AddInt32(&normalCalls, 1) }
	churn := func(int) {}
	bus.Slot("stable", normal)

	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < emitters; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for j := 0; j < emits; j++ {
				bus.Emit("stable", j)
				bus.Emit("churn", j)
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		for j := 0; j < emits; j++ {
			bus.Slot("churn", churn)
			bus.Emit("churn", j)
			bus.Unslot("churn", churn)
		}
	}()
	close(start)
	wg.Wait()
	bus.WaitAsync()

	if got := atomic.LoadInt32(&normalCalls); got != emitters*emits {
		t.Fatalf("stable handler calls = %d, want %d", got, emitters*emits)
	}
	if !bus.HasSlot("stable") {
		t.Fatal("stable handler must survive concurrent churn on another topic")
	}
	if bus.HasSlot("churn") {
		t.Fatal("churn topic should be empty after the final Unslot")
	}
}

func TestGenericBusTransactionalAsyncRunsInEmitOrder(t *testing.T) {
	bus := NewGeneric[int]()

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

func TestGenericBusWaitAsyncWaitsForAsyncHandlers(t *testing.T) {
	bus := NewGeneric[int]()

	entered := make(chan struct{})
	release := make(chan struct{})
	bus.SlotAsync("topic", func(int) {
		close(entered)
		<-release
	}, false)

	bus.Emit("topic", 1)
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
