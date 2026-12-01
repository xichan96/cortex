package factory

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/xichan96/cortex/session/runtime"
)

func TestSessionRuntimePromptAndEvents(t *testing.T) {
	cfg := getTestConfig()
	factory, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer factory.Shutdown(context.Background())

	client := NewClient(factory)
	defer client.CloseAll()
	cs, err := client.CreateSession(context.Background(), "runtime-adapter")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	rt := NewSessionRuntime(cs)
	defer rt.Close(context.Background())

	var mu sync.Mutex
	var events []sessionruntime.Event
	rt.Subscribe(func(ev sessionruntime.Event) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	})

	disp, err := rt.Prompt(context.Background(), sessionruntime.PromptInput{Text: "hello runtime"})
	if err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	if disp != sessionruntime.DispositionStarted {
		t.Fatalf("disposition = %s, want started", disp)
	}

	select {
	case <-rt.Settled():
	case <-time.After(5 * time.Second):
		t.Fatal("runtime did not settle")
	}

	mu.Lock()
	got := append([]sessionruntime.Event(nil), events...)
	mu.Unlock()
	if len(got) == 0 {
		t.Fatal("no runtime events emitted")
	}
	seen := make(map[sessionruntime.EventType]bool)
	for _, ev := range got {
		seen[ev.Type] = true
		if ev.Seq <= 0 {
			t.Errorf("event %s has non-positive seq %d", ev.Type, ev.Seq)
		}
	}
	for _, want := range []sessionruntime.EventType{
		sessionruntime.EventAgentStart,
		sessionruntime.EventAgentEnd,
		sessionruntime.EventAgentSettled,
	} {
		if !seen[want] {
			t.Errorf("missing event %s; got %v", want, seen)
		}
	}
	if state := rt.State(); state.IsStreaming {
		t.Error("State().IsStreaming = true after settle")
	}

	entries, err := rt.Entries(context.Background(), sessionruntime.EntryQuery{})
	if err != nil {
		t.Fatalf("Entries: %v", err)
	}
	if len(entries.Entries) == 0 {
		t.Fatal("Entries returned no messages")
	}
}

func TestSessionRuntimePromptBusy(t *testing.T) {
	cfg := getTestConfig()
	factory, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer factory.Shutdown(context.Background())

	client := NewClient(factory)
	defer client.CloseAll()
	cs, err := client.CreateSession(context.Background(), "runtime-busy")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	rt := NewSessionRuntime(cs)
	defer rt.Close(context.Background())

	if _, err := rt.Prompt(context.Background(), sessionruntime.PromptInput{Text: "first"}); err != nil {
		t.Fatalf("first Prompt: %v", err)
	}
	if _, err := rt.Prompt(context.Background(), sessionruntime.PromptInput{Text: "second"}); err != sessionruntime.ErrBusy {
		t.Fatalf("second Prompt err = %v, want ErrBusy", err)
	}
	select {
	case <-rt.Settled():
	case <-time.After(5 * time.Second):
		t.Fatal("runtime did not settle")
	}
}
