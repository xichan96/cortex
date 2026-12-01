package hooks

import (
	"context"
	"errors"
	"testing"

	"github.com/xichan96/cortex/agent/types"
)

func TestHooksFuncNilCallbacksAreNoOps(t *testing.T) {
	t.Parallel()

	h := &HooksFunc{}
	ctx := context.Background()
	hc := &HookContext{}
	if err := h.OnBeforeStart(ctx, hc, nil); err != nil {
		t.Fatalf("OnBeforeStart: %v", err)
	}
	if err := h.OnBeforeIteration(ctx, hc, 1); err != nil {
		t.Fatalf("OnBeforeIteration: %v", err)
	}
	if err := h.OnBeforeLLMCall(ctx, hc, nil); err != nil {
		t.Fatalf("OnBeforeLLMCall: %v", err)
	}
	if err := h.OnBeforeToolCall(ctx, hc, "tool", nil); err != nil {
		t.Fatalf("OnBeforeToolCall: %v", err)
	}
	if err := h.OnAfterToolCall(ctx, hc, "tool", nil, nil); err != nil {
		t.Fatalf("OnAfterToolCall: %v", err)
	}
	if err := h.OnAfterLLMCall(ctx, hc, nil); err != nil {
		t.Fatalf("OnAfterLLMCall: %v", err)
	}
	if err := h.OnAfterIteration(ctx, hc, 1, nil); err != nil {
		t.Fatalf("OnAfterIteration: %v", err)
	}
	if err := h.OnAfterEnd(ctx, hc, nil); err != nil {
		t.Fatalf("OnAfterEnd: %v", err)
	}
	if err := h.OnError(ctx, hc, errors.New("boom")); err != nil {
		t.Fatalf("OnError: %v", err)
	}
}

func TestNewHooksFuncWiresEveryCallback(t *testing.T) {
	t.Parallel()

	calls := map[string]int{}
	mark := func(name string) func() { return func() { calls[name]++ } }

	var (
		input    *types.AgentInput
		messages []types.Message
		response *types.Message
		result   *types.AgentResult
	)
	h := NewHooksFunc(
		func(_ context.Context, _ *HookContext, in *types.AgentInput) error {
			mark("beforeStart")()
			input = in
			return nil
		},
		func(_ context.Context, _ *HookContext, iteration int) error {
			mark("beforeIteration")()
			if iteration != 3 {
				t.Errorf("OnBeforeIteration got %d, want 3", iteration)
			}
			return nil
		},
		func(_ context.Context, _ *HookContext, msgs []types.Message) error {
			mark("beforeLLM")()
			messages = msgs
			return nil
		},
		func(_ context.Context, _ *HookContext, toolName string, in map[string]interface{}) error {
			mark("beforeTool")()
			if toolName != "echo" || in["x"] != 1 {
				t.Errorf("OnBeforeToolCall got %q/%v", toolName, in)
			}
			return nil
		},
		func(_ context.Context, _ *HookContext, toolName string, out interface{}, callErr error) error {
			mark("afterTool")()
			if toolName != "echo" || out != "ok" {
				t.Errorf("OnAfterToolCall got %q/%v", toolName, out)
			}
			if callErr == nil {
				t.Error("OnAfterToolCall lost the tool error")
			}
			return nil
		},
		func(_ context.Context, _ *HookContext, resp *types.Message) error {
			mark("afterLLM")()
			response = resp
			return nil
		},
		func(_ context.Context, _ *HookContext, iteration int, res *types.AgentResult) error {
			mark("afterIteration")()
			if iteration != 3 || res == nil {
				t.Errorf("OnAfterIteration got %d/%v", iteration, res)
			}
			return nil
		},
		func(_ context.Context, _ *HookContext, res *types.AgentResult) error {
			mark("afterEnd")()
			result = res
			return nil
		},
		func(_ context.Context, _ *HookContext, hookErr error) error {
			mark("error")()
			if hookErr == nil {
				t.Error("OnError lost the error")
			}
			return nil
		},
	)

	ctx := context.Background()
	hc := &HookContext{}
	in := &types.AgentInput{}
	msgs := []types.Message{{Content: "hi"}}
	resp := &types.Message{Content: "hello"}
	res := &types.AgentResult{}
	toolErr := errors.New("tool failed")
	sentinel := errors.New("sentinel")

	if err := h.OnBeforeStart(ctx, hc, in); err != nil {
		t.Fatal(err)
	}
	if err := h.OnBeforeIteration(ctx, hc, 3); err != nil {
		t.Fatal(err)
	}
	if err := h.OnBeforeLLMCall(ctx, hc, msgs); err != nil {
		t.Fatal(err)
	}
	if err := h.OnBeforeToolCall(ctx, hc, "echo", map[string]interface{}{"x": 1}); err != nil {
		t.Fatal(err)
	}
	if err := h.OnAfterToolCall(ctx, hc, "echo", "ok", toolErr); err != nil {
		t.Fatal(err)
	}
	if err := h.OnAfterLLMCall(ctx, hc, resp); err != nil {
		t.Fatal(err)
	}
	if err := h.OnAfterIteration(ctx, hc, 3, res); err != nil {
		t.Fatal(err)
	}
	if err := h.OnAfterEnd(ctx, hc, res); err != nil {
		t.Fatal(err)
	}
	if err := h.OnError(ctx, hc, sentinel); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{
		"beforeStart", "beforeIteration", "beforeLLM", "beforeTool", "afterTool",
		"afterLLM", "afterIteration", "afterEnd", "error",
	} {
		if calls[name] != 1 {
			t.Errorf("callback %q called %d times, want 1", name, calls[name])
		}
	}
	if input != in {
		t.Error("OnBeforeStart did not receive the input")
	}
	if len(messages) != len(msgs) {
		t.Error("OnBeforeLLMCall did not receive the messages")
	}
	if response != resp {
		t.Error("OnAfterLLMCall did not receive the response")
	}
	if result != res {
		t.Error("OnAfterEnd did not receive the result")
	}
}

func TestHooksFuncPropagatesErrors(t *testing.T) {
	t.Parallel()

	sentinel := errors.New("hook failed")
	alwaysErr := func() error { return sentinel }
	h := NewHooksFunc(
		func(context.Context, *HookContext, *types.AgentInput) error { return alwaysErr() },
		func(context.Context, *HookContext, int) error { return alwaysErr() },
		func(context.Context, *HookContext, []types.Message) error { return alwaysErr() },
		func(context.Context, *HookContext, string, map[string]interface{}) error { return alwaysErr() },
		func(context.Context, *HookContext, string, interface{}, error) error { return alwaysErr() },
		func(context.Context, *HookContext, *types.Message) error { return alwaysErr() },
		func(context.Context, *HookContext, int, *types.AgentResult) error { return alwaysErr() },
		func(context.Context, *HookContext, *types.AgentResult) error { return alwaysErr() },
		func(context.Context, *HookContext, error) error { return alwaysErr() },
	)

	ctx := context.Background()
	hc := &HookContext{}
	checks := []struct {
		name string
		err  error
	}{
		{"OnBeforeStart", h.OnBeforeStart(ctx, hc, nil)},
		{"OnBeforeIteration", h.OnBeforeIteration(ctx, hc, 1)},
		{"OnBeforeLLMCall", h.OnBeforeLLMCall(ctx, hc, nil)},
		{"OnBeforeToolCall", h.OnBeforeToolCall(ctx, hc, "t", nil)},
		{"OnAfterToolCall", h.OnAfterToolCall(ctx, hc, "t", nil, nil)},
		{"OnAfterLLMCall", h.OnAfterLLMCall(ctx, hc, nil)},
		{"OnAfterIteration", h.OnAfterIteration(ctx, hc, 1, nil)},
		{"OnAfterEnd", h.OnAfterEnd(ctx, hc, nil)},
		{"OnError", h.OnError(ctx, hc, nil)},
	}
	for _, check := range checks {
		if !errors.Is(check.err, sentinel) {
			t.Errorf("%s err = %v, want sentinel", check.name, check.err)
		}
	}
}

func TestNoOpHooks(t *testing.T) {
	t.Parallel()

	h := NoOpHooks{}
	ctx := context.Background()
	hc := &HookContext{}
	if err := h.OnBeforeStart(ctx, hc, nil); err != nil {
		t.Error(err)
	}
	if err := h.OnBeforeIteration(ctx, hc, 0); err != nil {
		t.Error(err)
	}
	if err := h.OnBeforeLLMCall(ctx, hc, nil); err != nil {
		t.Error(err)
	}
	if err := h.OnBeforeToolCall(ctx, hc, "", nil); err != nil {
		t.Error(err)
	}
	if err := h.OnAfterToolCall(ctx, hc, "", nil, nil); err != nil {
		t.Error(err)
	}
	if err := h.OnAfterLLMCall(ctx, hc, nil); err != nil {
		t.Error(err)
	}
	if err := h.OnAfterIteration(ctx, hc, 0, nil); err != nil {
		t.Error(err)
	}
	if err := h.OnAfterEnd(ctx, hc, nil); err != nil {
		t.Error(err)
	}
	if err := h.OnError(ctx, hc, nil); err != nil {
		t.Error(err)
	}
}

// recordingHooks appends the name of every hook it receives. NoOpHooks
// supplies the rest of the interface.
type recordingHooks struct {
	NoOpHooks
	calls *[]string
}

func (h *recordingHooks) record(name string) { *h.calls = append(*h.calls, name) }

func (h *recordingHooks) OnBeforeStart(context.Context, *HookContext, *types.AgentInput) error {
	h.record("beforeStart")
	return nil
}
func (h *recordingHooks) OnBeforeIteration(context.Context, *HookContext, int) error {
	h.record("beforeIteration")
	return nil
}
func (h *recordingHooks) OnBeforeLLMCall(context.Context, *HookContext, []types.Message) error {
	h.record("beforeLLM")
	return nil
}
func (h *recordingHooks) OnBeforeToolCall(context.Context, *HookContext, string, map[string]interface{}) error {
	h.record("beforeTool")
	return nil
}
func (h *recordingHooks) OnAfterToolCall(context.Context, *HookContext, string, interface{}, error) error {
	h.record("afterTool")
	return nil
}
func (h *recordingHooks) OnAfterLLMCall(context.Context, *HookContext, *types.Message) error {
	h.record("afterLLM")
	return nil
}
func (h *recordingHooks) OnAfterIteration(context.Context, *HookContext, int, *types.AgentResult) error {
	h.record("afterIteration")
	return nil
}
func (h *recordingHooks) OnAfterEnd(context.Context, *HookContext, *types.AgentResult) error {
	h.record("afterEnd")
	return nil
}
func (h *recordingHooks) OnError(context.Context, *HookContext, error) error {
	h.record("error")
	return nil
}

func TestChainHooksInvokesAllHooksInOrder(t *testing.T) {
	t.Parallel()

	var calls []string
	first := &recordingHooks{calls: &calls}
	second := &recordingHooks{calls: &calls}
	chain := NewChainHooks(first, second)

	ctx := context.Background()
	hc := &HookContext{}
	if err := chain.OnBeforeStart(ctx, hc, nil); err != nil {
		t.Fatal(err)
	}
	if err := chain.OnBeforeIteration(ctx, hc, 1); err != nil {
		t.Fatal(err)
	}
	if err := chain.OnBeforeLLMCall(ctx, hc, nil); err != nil {
		t.Fatal(err)
	}
	if err := chain.OnBeforeToolCall(ctx, hc, "t", nil); err != nil {
		t.Fatal(err)
	}
	if err := chain.OnAfterToolCall(ctx, hc, "t", nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := chain.OnAfterLLMCall(ctx, hc, nil); err != nil {
		t.Fatal(err)
	}
	if err := chain.OnAfterIteration(ctx, hc, 1, nil); err != nil {
		t.Fatal(err)
	}
	if err := chain.OnAfterEnd(ctx, hc, nil); err != nil {
		t.Fatal(err)
	}
	if err := chain.OnError(ctx, hc, nil); err != nil {
		t.Fatal(err)
	}

	want := []string{
		"beforeStart", "beforeStart",
		"beforeIteration", "beforeIteration",
		"beforeLLM", "beforeLLM",
		"beforeTool", "beforeTool",
		"afterTool", "afterTool",
		"afterLLM", "afterLLM",
		"afterIteration", "afterIteration",
		"afterEnd", "afterEnd",
		"error", "error",
	}
	if len(calls) != len(want) {
		t.Fatalf("calls = %v, want %v", calls, want)
	}
	for i := range want {
		if calls[i] != want[i] {
			t.Fatalf("call %d = %q, want %q", i, calls[i], want[i])
		}
	}
}

// failingHooks fails on the callback selected by failOn.
type failingHooks struct {
	NoOpHooks
	failOn string
	err    error
	calls  *[]string
}

func (h *failingHooks) maybe(name string) error {
	*h.calls = append(*h.calls, name)
	if name == h.failOn {
		return h.err
	}
	return nil
}

func (h *failingHooks) OnBeforeStart(context.Context, *HookContext, *types.AgentInput) error {
	return h.maybe("beforeStart")
}
func (h *failingHooks) OnBeforeIteration(context.Context, *HookContext, int) error {
	return h.maybe("beforeIteration")
}
func (h *failingHooks) OnBeforeLLMCall(context.Context, *HookContext, []types.Message) error {
	return h.maybe("beforeLLM")
}
func (h *failingHooks) OnBeforeToolCall(context.Context, *HookContext, string, map[string]interface{}) error {
	return h.maybe("beforeTool")
}
func (h *failingHooks) OnAfterToolCall(context.Context, *HookContext, string, interface{}, error) error {
	return h.maybe("afterTool")
}
func (h *failingHooks) OnAfterLLMCall(context.Context, *HookContext, *types.Message) error {
	return h.maybe("afterLLM")
}
func (h *failingHooks) OnAfterIteration(context.Context, *HookContext, int, *types.AgentResult) error {
	return h.maybe("afterIteration")
}
func (h *failingHooks) OnAfterEnd(context.Context, *HookContext, *types.AgentResult) error {
	return h.maybe("afterEnd")
}
func (h *failingHooks) OnError(context.Context, *HookContext, error) error {
	return h.maybe("error")
}

func TestChainHooksStopsAtFirstError(t *testing.T) {
	t.Parallel()

	sentinel := errors.New("stop")
	var calls []string
	first := &failingHooks{failOn: "beforeStart", err: sentinel, calls: &calls}
	second := &recordingHooks{calls: &calls}
	chain := NewChainHooks(first, second)

	if err := chain.OnBeforeStart(context.Background(), &HookContext{}, nil); !errors.Is(err, sentinel) {
		t.Fatalf("err = %v, want sentinel", err)
	}
	if len(calls) != 1 {
		t.Fatalf("calls = %v, want only the failing hook", calls)
	}
}

// TestChainHooksPropagatesErrorsFromEveryStage exercises the early return in
// each chain method.
func TestChainHooksPropagatesErrorsFromEveryStage(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	hc := &HookContext{}
	tests := []struct {
		failOn string
		call   func(*ChainHooks) error
	}{
		{"beforeStart", func(c *ChainHooks) error { return c.OnBeforeStart(ctx, hc, nil) }},
		{"beforeIteration", func(c *ChainHooks) error { return c.OnBeforeIteration(ctx, hc, 1) }},
		{"beforeLLM", func(c *ChainHooks) error { return c.OnBeforeLLMCall(ctx, hc, nil) }},
		{"beforeTool", func(c *ChainHooks) error { return c.OnBeforeToolCall(ctx, hc, "t", nil) }},
		{"afterTool", func(c *ChainHooks) error { return c.OnAfterToolCall(ctx, hc, "t", nil, nil) }},
		{"afterLLM", func(c *ChainHooks) error { return c.OnAfterLLMCall(ctx, hc, nil) }},
		{"afterIteration", func(c *ChainHooks) error { return c.OnAfterIteration(ctx, hc, 1, nil) }},
		{"afterEnd", func(c *ChainHooks) error { return c.OnAfterEnd(ctx, hc, nil) }},
		{"error", func(c *ChainHooks) error { return c.OnError(ctx, hc, nil) }},
	}
	for _, tc := range tests {
		t.Run(tc.failOn, func(t *testing.T) {
			var calls []string
			sentinel := errors.New(tc.failOn)
			chain := NewChainHooks(
				&failingHooks{failOn: tc.failOn, err: sentinel, calls: &calls},
				&recordingHooks{calls: &calls},
			)
			if err := tc.call(chain); !errors.Is(err, sentinel) {
				t.Fatalf("err = %v, want sentinel", err)
			}
			if len(calls) != 1 {
				t.Fatalf("later hooks ran after failure: %v", calls)
			}
		})
	}
}

func TestChainHooksAdd(t *testing.T) {
	t.Parallel()

	var calls []string
	chain := NewChainHooks(&recordingHooks{calls: &calls})
	chain.Add(&recordingHooks{calls: &calls})

	if err := chain.OnAfterEnd(context.Background(), &HookContext{}, nil); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 {
		t.Fatalf("calls = %v, want 2", calls)
	}
}

// errorHooks returns err from every callback.
type errorHooks struct {
	NoOpHooks
	err error
}

func (h *errorHooks) OnBeforeStart(context.Context, *HookContext, *types.AgentInput) error {
	return h.err
}
func (h *errorHooks) OnBeforeIteration(context.Context, *HookContext, int) error {
	return h.err
}
func (h *errorHooks) OnBeforeLLMCall(context.Context, *HookContext, []types.Message) error {
	return h.err
}
func (h *errorHooks) OnBeforeToolCall(context.Context, *HookContext, string, map[string]interface{}) error {
	return h.err
}
func (h *errorHooks) OnAfterToolCall(context.Context, *HookContext, string, interface{}, error) error {
	return h.err
}
func (h *errorHooks) OnAfterLLMCall(context.Context, *HookContext, *types.Message) error {
	return h.err
}
func (h *errorHooks) OnAfterIteration(context.Context, *HookContext, int, *types.AgentResult) error {
	return h.err
}
func (h *errorHooks) OnAfterEnd(context.Context, *HookContext, *types.AgentResult) error {
	return h.err
}
func (h *errorHooks) OnError(context.Context, *HookContext, error) error { return h.err }

func TestRunnerPropagatesErrorsFromEveryHook(t *testing.T) {
	t.Parallel()

	sentinel := errors.New("runner hook failed")
	r := NewRunnerWithContext(context.Background(), &errorHooks{err: sentinel}, "agent", "session")

	tests := []struct {
		name string
		call func() error
	}{
		{"BeforeStart", func() error { return r.BeforeStart(nil) }},
		{"BeforeIteration", func() error { return r.BeforeIteration(2) }},
		{"BeforeLLMCall", func() error { return r.BeforeLLMCall(nil) }},
		{"BeforeToolCall", func() error { return r.BeforeToolCall("t", nil) }},
		{"AfterToolCall", func() error { return r.AfterToolCall("t", nil, nil) }},
		{"AfterLLMCall", func() error { return r.AfterLLMCall(nil) }},
		{"AfterIteration", func() error { return r.AfterIteration(2, nil) }},
		{"AfterEnd", func() error { return r.AfterEnd(nil) }},
		{"OnError", func() error { return r.OnError(errors.New("original")) }},
	}
	for _, tc := range tests {
		if err := tc.call(); !errors.Is(err, sentinel) {
			t.Errorf("%s err = %v, want sentinel", tc.name, err)
		}
	}
}

func TestRunnerNilHooksAndDeprecatedConstructor(t *testing.T) {
	t.Parallel()

	r := NewRunnerWithContext(context.Background(), nil, "agent", "session")
	if err := r.BeforeToolCall("t", nil); err != nil {
		t.Fatalf("nil hooks must be a no-op, got %v", err)
	}

	deprecated := NewRunner(nil, "agent", "session")
	if deprecated.ctx != context.Background() {
		t.Fatal("NewRunner should use context.Background()")
	}
	if err := deprecated.BeforeStart(nil); err != nil {
		t.Fatalf("NewRunner with nil hooks must be a no-op, got %v", err)
	}
}

func TestRunnerAfterIterationUpdatesHookContext(t *testing.T) {
	t.Parallel()

	var seen *HookContext
	h := &runnerTestHooks{
		onBeforeIteration: func(_ context.Context, hc *HookContext, _ int) error {
			seen = hc
			return nil
		},
	}
	r := NewRunnerWithContext(context.Background(), h, "agent", "session")
	if err := r.AfterIteration(4, nil); err != nil {
		t.Fatal(err)
	}
	// AfterIteration records the iteration even though the callback above only
	// observes the next BeforeIteration snapshot.
	if err := r.BeforeIteration(5); err != nil {
		t.Fatal(err)
	}
	if seen == nil || seen.Iteration != 5 {
		t.Fatalf("hook context iteration = %v, want 5", seen)
	}
}

func TestRunnerSnapshotMetadataIsIsolated(t *testing.T) {
	t.Parallel()

	r := NewRunnerWithContext(context.Background(), NoOpHooks{}, "agent", "session")
	first := r.snapshot()
	first.Metadata["mutated"] = true

	second := r.snapshot()
	if _, ok := second.Metadata["mutated"]; ok {
		t.Fatal("snapshot metadata is shared with the runner")
	}
}
