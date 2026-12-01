package client

import (
	"sync"
	"sync/atomic"
	"testing"
)

func TestBusPublishSubscribe(t *testing.T) {
	bus := NewBus()

	var got BusEvent
	bus.Subscribe("test.event", func(event BusEvent) { got = event })

	bus.Publish("test.event", "session-1", map[string]string{"key": "value"})

	if got.Type != "test.event" || got.SessionID != "session-1" {
		t.Fatalf("unexpected event: %+v", got)
	}
	data, ok := got.Data.(map[string]string)
	if !ok || data["key"] != "value" {
		t.Fatalf("unexpected event data: %#v", got.Data)
	}
}

func TestBusSubscribeAsyncWaitAsync(t *testing.T) {
	bus := NewBus()

	var calls int32
	bus.SubscribeAsync("test.async", func(BusEvent) { atomic.AddInt32(&calls, 1) }, false)

	for i := 0; i < 10; i++ {
		bus.Publish("test.async", "session-1", nil)
	}
	bus.WaitAsync()

	if got := atomic.LoadInt32(&calls); got != 10 {
		t.Fatalf("async handler calls = %d, want 10", got)
	}
}

func TestBusSubscribeAsyncTransactionalOrder(t *testing.T) {
	bus := NewBus()

	var mu sync.Mutex
	var order []int
	bus.SubscribeAsync("test.tx", func(event BusEvent) {
		mu.Lock()
		order = append(order, event.Data.(int))
		mu.Unlock()
	}, true)

	for i := 0; i < 10; i++ {
		bus.Publish("test.tx", "session-1", i)
	}
	bus.WaitAsync()

	mu.Lock()
	defer mu.Unlock()
	if len(order) != 10 {
		t.Fatalf("transactional handler calls = %d, want 10", len(order))
	}
	for i, got := range order {
		if got != i {
			t.Fatalf("order[%d] = %d, want %d", i, got, i)
		}
	}
}

func TestBusSubscribeOnce(t *testing.T) {
	bus := NewBus()

	var calls int32
	bus.SubscribeOnce("test.once", func(BusEvent) { atomic.AddInt32(&calls, 1) })

	bus.Publish("test.once", "session-1", nil)
	bus.Publish("test.once", "session-1", nil)
	bus.WaitAsync()

	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("once handler calls = %d, want 1", got)
	}
	if bus.HasSubscribers("test.once") {
		t.Fatal("once handler should be removed after firing")
	}
}

func TestBusSubscribeOnceAsync(t *testing.T) {
	bus := NewBus()

	var calls int32
	bus.SubscribeOnceAsync("test.once.async", func(BusEvent) { atomic.AddInt32(&calls, 1) })

	bus.Publish("test.once.async", "session-1", nil)
	bus.Publish("test.once.async", "session-1", nil)
	bus.WaitAsync()

	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("once async handler calls = %d, want 1", got)
	}
}

func TestBusUnsubscribe(t *testing.T) {
	bus := NewBus()

	var calls int32
	handler := func(BusEvent) { atomic.AddInt32(&calls, 1) }
	bus.Subscribe("test.unsub", handler)

	if !bus.HasSubscribers("test.unsub") {
		t.Fatal("expected a subscriber")
	}
	if !bus.Unsubscribe("test.unsub", handler) {
		t.Fatal("Unsubscribe should report removal")
	}
	bus.Publish("test.unsub", "session-1", nil)
	bus.WaitAsync()

	if got := atomic.LoadInt32(&calls); got != 0 {
		t.Fatalf("unsubscribed handler calls = %d, want 0", got)
	}
}
