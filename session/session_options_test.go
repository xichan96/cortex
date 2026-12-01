package session

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/types"
)

// TestNewSessionDefaults pins the zero-value contract of SessionOptions: nil
// Ctx/Config/Wake are replaced with safe defaults so a host can build an inert
// session with just an ID.
func TestNewSessionDefaults(t *testing.T) {
	s := NewSession(SessionOptions{ID: "defaults"})
	t.Cleanup(s.Close)

	if s.ID() != "defaults" {
		t.Fatalf("ID = %q", s.ID())
	}
	if s.Context() == nil {
		t.Fatal("Context must default to a background context")
	}
	if err := s.Context().Err(); err != nil {
		t.Fatalf("default context is already done: %v", err)
	}
	want := DefaultConfig()
	if s.config.InputBufferSize != want.InputBufferSize ||
		s.config.OutputBufferSize != want.OutputBufferSize ||
		s.config.QueueSize != want.QueueSize ||
		s.config.MaxPending != want.MaxPending {
		t.Fatalf("config = %+v, want DefaultConfig defaults", s.config)
	}
	if cap(s.input) != want.InputBufferSize || cap(s.output) != want.OutputBufferSize {
		t.Fatalf("buffers = (%d,%d), want (%d,%d)",
			cap(s.input), cap(s.output), want.InputBufferSize, want.OutputBufferSize)
	}
	if s.wake == nil {
		t.Fatal("Wake must default to NoWakeSource")
	}
	if s.queue == nil {
		t.Fatal("session must own a queue")
	}
	if s.bgManager == nil {
		t.Fatal("session must own a background manager")
	}
	if !s.IsRunning() {
		t.Fatal("new session must be running")
	}
	if s.GetAgent() != nil || s.GetMemory() != nil {
		t.Fatal("zero options must leave agent/memory absent")
	}
	if s.Output() == nil || s.Input() == nil {
		t.Fatal("input/output channels must exist")
	}
}

// TestNewSessionHonorsOptions verifies every SessionOptions field reaches the
// session unchanged.
func TestNewSessionHonorsOptions(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	cfg := DefaultConfig()
	cfg.InputBufferSize = 2
	cfg.OutputBufferSize = 3
	planner := NewPlannerHelper(true, "p", true, nil, nil)
	budget := &turnBudgetFake{can: true}
	wake := newFakeWakeSource()
	agent := newTestEngine(t, &streamProvider{})

	s := NewSession(SessionOptions{
		ID:      "opts",
		Agent:   agent,
		Factory: fakeFactory{},
		Ctx:     ctx,
		Config:  cfg,
		Planner: planner,
		Budget:  budget,
		Wake:    wake,
	})
	t.Cleanup(s.Close)

	if s.ID() != "opts" || s.agent != agent || s.factory == nil {
		t.Fatalf("identity fields not applied: %+v", s)
	}
	if s.config != cfg || s.planner != planner || s.budget != budget || s.wake != wake {
		t.Fatal("options not applied verbatim")
	}
	if cap(s.input) != 2 || cap(s.output) != 3 {
		t.Fatalf("buffers = (%d,%d), want (2,3)", cap(s.input), cap(s.output))
	}
	if s.Context() == ctx {
		t.Fatal("session context must be derived (cancellable) from the supplied context")
	}
	if s.GetAgent() != agent {
		t.Fatal("GetAgent must return the supplied agent")
	}
}

// TestConfigOptions covers every Option mutator.
func TestConfigOptions(t *testing.T) {
	cfg := DefaultConfig()
	opts := []Option{
		WithInputBufferSize(7),
		WithOutputBufferSize(8),
		WithExtraSystemPrompt("extra"),
		WithQueueEnabled(9, 10),
		WithPlannerEnabled(true, "plan please", true),
		WithUserID("user-1"),
		WithQuestionBlocking(true, 3*time.Second),
	}
	for _, opt := range opts {
		opt(cfg)
	}
	if cfg.InputBufferSize != 7 || cfg.OutputBufferSize != 8 {
		t.Errorf("buffer options = (%d,%d)", cfg.InputBufferSize, cfg.OutputBufferSize)
	}
	if cfg.ExtraSystemPrompt != "extra" {
		t.Errorf("ExtraSystemPrompt = %q", cfg.ExtraSystemPrompt)
	}
	if !cfg.EnableQueue || cfg.QueueSize != 9 || cfg.MaxPending != 10 {
		t.Errorf("queue option = (%v,%d,%d)", cfg.EnableQueue, cfg.QueueSize, cfg.MaxPending)
	}
	if !cfg.PlannerEnabled || cfg.PlannerPrompt != "plan please" || !cfg.PlannerAutoApprove {
		t.Errorf("planner option = (%v,%q,%v)", cfg.PlannerEnabled, cfg.PlannerPrompt, cfg.PlannerAutoApprove)
	}
	if cfg.UserID != "user-1" {
		t.Errorf("UserID = %q", cfg.UserID)
	}
	if !cfg.QuestionBlocking || cfg.QuestionTimeout != 3*time.Second {
		t.Errorf("question option = (%v,%v)", cfg.QuestionBlocking, cfg.QuestionTimeout)
	}
}

// TestExecuteWithoutAgent pins the safe failure mode for a session built
// without an engine: the turn reports an error instead of dereferencing nil.
func TestExecuteWithoutAgent(t *testing.T) {
	s := newTurnHelperSession("no-agent", nil)
	resp := s.executeWithInput(context.Background(), types.NewAgentInput("hi"), "hi")
	if resp == nil || resp.Error == nil {
		t.Fatalf("response = %+v, want an error", resp)
	}
	if resp.SessionID != "no-agent" {
		t.Errorf("SessionID = %q", resp.SessionID)
	}
	evs := drainEvents(s)
	if len(evs) != 1 || evs[0].Type != EventTypeError || evs[0].Error == "" {
		t.Fatalf("events = %+v, want one error event", evs)
	}
}

// TestExecuteOnStoppedSession verifies a stopped session refuses new work
// before touching the agent.
func TestExecuteOnStoppedSession(t *testing.T) {
	s := newTurnHelperSession("stopped", nil)
	s.cancel()
	resp := s.executeWithInput(context.Background(), types.NewAgentInput("hi"), "hi")
	if resp == nil || !errors.Is(resp.Error, context.Canceled) {
		t.Fatalf("response = %+v, want context.Canceled", resp)
	}
}
