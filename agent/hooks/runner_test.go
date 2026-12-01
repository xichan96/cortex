package hooks

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/types"
)

type runnerTestKey struct{}

// runnerTestHooks overrides only the callbacks a test needs; NoOpHooks
// provides the rest of the Hooks interface.
type runnerTestHooks struct {
	NoOpHooks

	onBeforeStart     func(ctx context.Context, hc *HookContext, input *types.AgentInput) error
	onBeforeIteration func(ctx context.Context, hc *HookContext, iteration int) error
	onBeforeToolCall  func(ctx context.Context, hc *HookContext, toolName string, input map[string]interface{}) error
}

func (h *runnerTestHooks) OnBeforeStart(ctx context.Context, hc *HookContext, input *types.AgentInput) error {
	if h.onBeforeStart != nil {
		return h.onBeforeStart(ctx, hc, input)
	}
	return nil
}

func (h *runnerTestHooks) OnBeforeIteration(ctx context.Context, hc *HookContext, iteration int) error {
	if h.onBeforeIteration != nil {
		return h.onBeforeIteration(ctx, hc, iteration)
	}
	return nil
}

func (h *runnerTestHooks) OnBeforeToolCall(ctx context.Context, hc *HookContext, toolName string, input map[string]interface{}) error {
	if h.onBeforeToolCall != nil {
		return h.onBeforeToolCall(ctx, hc, toolName, input)
	}
	return nil
}

func TestRunnerPropagatesContext(t *testing.T) {
	deadline := time.Now().Add(time.Minute)
	ctx, cancel := context.WithDeadline(context.WithValue(context.Background(), runnerTestKey{}, "turn"), deadline)
	defer cancel()

	var gotCtx context.Context
	var gotHC *HookContext
	h := &runnerTestHooks{onBeforeToolCall: func(c context.Context, hc *HookContext, _ string, _ map[string]interface{}) error {
		gotCtx = c
		gotHC = hc
		return nil
	}}
	r := NewRunnerWithContext(ctx, h, "agent-1", "session-1")
	if err := r.BeforeToolCall("Tool", nil); err != nil {
		t.Fatalf("BeforeToolCall: %v", err)
	}

	if gotCtx == nil {
		t.Fatal("hook received nil context")
	}
	if v := gotCtx.Value(runnerTestKey{}); v != "turn" {
		t.Fatalf("hook context lost caller value: %v", v)
	}
	if d, ok := gotCtx.Deadline(); !ok || !d.Equal(deadline) {
		t.Fatalf("hook context lost caller deadline: %v, %v", d, ok)
	}
	if gotHC.AgentID != "agent-1" || gotHC.SessionID != "session-1" {
		t.Fatalf("unexpected hook context: %+v", gotHC)
	}
}

func TestRunnerNilContextFallsBack(t *testing.T) {
	var gotCtx context.Context
	h := &runnerTestHooks{onBeforeStart: func(c context.Context, _ *HookContext, _ *types.AgentInput) error {
		gotCtx = c
		return nil
	}}
	r := NewRunnerWithContext(nil, h, "", "")
	if err := r.BeforeStart(&types.AgentInput{}); err != nil {
		t.Fatalf("BeforeStart: %v", err)
	}
	if gotCtx == nil {
		t.Fatal("hook received nil context")
	}
	if err := gotCtx.Err(); err != nil {
		t.Fatalf("fallback context should be active: %v", err)
	}
}

func TestRunnerIterationVisibleToHook(t *testing.T) {
	var seenIteration, seenHookIteration int
	h := &runnerTestHooks{onBeforeIteration: func(_ context.Context, hc *HookContext, iteration int) error {
		seenIteration = iteration
		seenHookIteration = hc.Iteration
		return nil
	}}
	r := NewRunnerWithContext(context.Background(), h, "", "")
	if err := r.BeforeIteration(3); err != nil {
		t.Fatalf("BeforeIteration: %v", err)
	}
	if seenIteration != 3 || seenHookIteration != 3 {
		t.Fatalf("iteration not reflected: arg=%d hc=%d", seenIteration, seenHookIteration)
	}
}

// TestRunnerConcurrentToolHooksDoNotShareState runs hook calls in parallel that
// mutate HookContext. With a shared HookContext/Metadata this trips the race
// detector or panics with concurrent map writes; per-call snapshots make it safe.
func TestRunnerConcurrentToolHooksDoNotShareState(t *testing.T) {
	const n = 8
	entered := make(chan struct{}, n)
	release := make(chan struct{})

	h := &runnerTestHooks{onBeforeToolCall: func(_ context.Context, hc *HookContext, toolName string, _ map[string]interface{}) error {
		entered <- struct{}{}
		<-release
		hc.Metadata["tool"] = toolName
		hc.Iteration = 99
		return nil
	}}
	r := NewRunnerWithContext(context.Background(), h, "", "")

	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_ = r.BeforeToolCall(fmt.Sprintf("tool-%d", i), nil)
		}(i)
	}
	for i := 0; i < n; i++ {
		<-entered
	}
	close(release)
	wg.Wait()

	// Hook mutations stay in the per-call snapshot.
	if got := r.snapshot(); len(got.Metadata) != 0 || got.Iteration != 0 {
		t.Fatalf("hook mutations leaked into runner state: %+v", got)
	}
}
