package tools

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	agentutils "github.com/xichan96/cortex/agent/utils"
)

// progressStubTool is a minimal types.Tool whose result and error are fixed.
type progressStubTool struct {
	MockTool
	result interface{}
	err    error
}

func (s *progressStubTool) Execute(ctx context.Context, input map[string]interface{}) (interface{}, error) {
	return s.result, s.err
}

func TestWrapProgressJudge_NilDisables(t *testing.T) {
	inner := &progressStubTool{MockTool: MockTool{name: "Bash"}}
	mon := agentutils.NewProgressMonitor(time.Time{})
	judge := agentutils.ProgressJudgeFunc(func(context.Context, agentutils.ProgressJudgeSnapshot) (string, string, error) {
		t.Fatal("judge must not be called")
		return "", "", nil
	})
	hook := func(string, ProgressJudgeEvent) { t.Fatal("hook must not be called") }
	if got := WrapProgressJudge(nil, "s", mon, judge, hook); got != nil {
		t.Fatal("nil inner must stay nil")
	}
	if got := WrapProgressJudge(inner, "", mon, judge, hook); got != inner {
		t.Fatal("empty sessionID must return inner unchanged")
	}
	if got := WrapProgressJudge(inner, "s", nil, judge, hook); got != inner {
		t.Fatal("nil monitor must return inner unchanged")
	}
	if got := WrapProgressJudge(inner, "s", mon, nil, hook); got != inner {
		t.Fatal("nil judge must return inner unchanged")
	}
	if got := WrapProgressJudge(inner, "s", mon, judge, nil); got != inner {
		t.Fatal("nil hook must return inner unchanged")
	}
}

func TestWrapProgressJudge_JudgesAfterThreshold(t *testing.T) {
	inner := &progressStubTool{MockTool: MockTool{name: "Bash"}, result: "same failure"}
	mon := agentutils.NewProgressMonitor(time.Time{})
	var mu sync.Mutex
	var calls int
	judge := agentutils.ProgressJudgeFunc(func(ctx context.Context, snap agentutils.ProgressJudgeSnapshot) (string, string, error) {
		mu.Lock()
		calls++
		mu.Unlock()
		if snap.ToolCalls < agentutils.ProgressJudgeMinCalls {
			t.Errorf("judge called too early at %d calls", snap.ToolCalls)
		}
		return "continue", "still working", nil
	})
	var events []ProgressJudgeEvent
	hook := func(_ string, ev ProgressJudgeEvent) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	}
	wrapped := WrapProgressJudge(inner, "sess-1", mon, judge, hook)
	for i := 0; i < agentutils.ProgressJudgeMinCalls; i++ {
		if _, err := wrapped.Execute(context.Background(), map[string]interface{}{"command": "make"}); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if calls != 1 {
		t.Fatalf("judge calls = %d, want 1", calls)
	}
	if len(events) != 0 {
		t.Fatalf("continue verdict must not emit events, got %+v", events)
	}
}

func TestWrapProgressJudge_WarnThenStop(t *testing.T) {
	inner := &progressStubTool{MockTool: MockTool{name: "Bash"}, result: "same failure"}
	mon := agentutils.NewProgressMonitor(time.Time{})
	verdict := "stop"
	judge := agentutils.ProgressJudgeFunc(func(context.Context, agentutils.ProgressJudgeSnapshot) (string, string, error) {
		return verdict, "stuck", nil
	})
	var events []ProgressJudgeEvent
	hook := func(_ string, ev ProgressJudgeEvent) { events = append(events, ev) }
	wrapped := WrapProgressJudge(inner, "sess-1", mon, judge, hook)

	run := func(n int) {
		for i := 0; i < n; i++ {
			if _, err := wrapped.Execute(context.Background(), map[string]interface{}{"command": "make"}); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		}
	}
	run(agentutils.ProgressJudgeMinCalls)
	if len(events) != 1 || events[0].Action != "warn" {
		t.Fatalf("first stop must downgrade to warn, got %+v", events)
	}
	if events[0].Message == "" {
		t.Fatal("warn event must carry a corrective message")
	}
	run(agentutils.ProgressJudgeEvery)
	if len(events) != 2 || events[1].Action != "stop" {
		t.Fatalf("second stop must stop the turn, got %+v", events)
	}
	if events[1].Message == "" {
		t.Fatal("stop event must carry a reason")
	}
}

func TestWrapProgressJudge_JudgeErrorIsIgnored(t *testing.T) {
	inner := &progressStubTool{MockTool: MockTool{name: "Bash"}, result: "out"}
	mon := agentutils.NewProgressMonitor(time.Time{})
	judge := agentutils.ProgressJudgeFunc(func(context.Context, agentutils.ProgressJudgeSnapshot) (string, string, error) {
		return "", "", errors.New("judge down")
	})
	hook := func(string, ProgressJudgeEvent) { t.Fatal("hook must not fire on judge error") }
	wrapped := WrapProgressJudge(inner, "sess-1", mon, judge, hook)
	for i := 0; i < agentutils.ProgressJudgeMinCalls+agentutils.ProgressJudgeEvery; i++ {
		if _, err := wrapped.Execute(context.Background(), map[string]interface{}{"command": "ls"}); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	}
}

func TestWrapProgressJudge_ToolErrorRecorded(t *testing.T) {
	inner := &progressStubTool{MockTool: MockTool{name: "Bash"}, err: errors.New("command failed")}
	mon := agentutils.NewProgressMonitor(time.Time{})
	judge := agentutils.ProgressJudgeFunc(func(_ context.Context, snap agentutils.ProgressJudgeSnapshot) (string, string, error) {
		if len(snap.RecentCalls) == 0 {
			t.Error("expected recorded calls")
			return "continue", "", nil
		}
		last := snap.RecentCalls[len(snap.RecentCalls)-1]
		if !last.IsError {
			t.Error("tool error must be recorded as an error call")
		}
		if last.Result == "" {
			t.Error("tool error must record the error text as the result")
		}
		return "continue", "", nil
	})
	wrapped := WrapProgressJudge(inner, "sess-1", mon, judge, func(string, ProgressJudgeEvent) {})
	for i := 0; i < agentutils.ProgressJudgeMinCalls; i++ {
		if _, err := wrapped.Execute(context.Background(), map[string]interface{}{"command": "false"}); err == nil {
			t.Fatal("expected tool error to pass through")
		}
	}
}

func TestWrapProgressJudge_StructuredErrorResult(t *testing.T) {
	inner := &progressStubTool{MockTool: MockTool{name: "Bash"}, result: map[string]interface{}{"ok": false, "error": "nope"}}
	mon := agentutils.NewProgressMonitor(time.Time{})
	judge := agentutils.ProgressJudgeFunc(func(_ context.Context, snap agentutils.ProgressJudgeSnapshot) (string, string, error) {
		last := snap.RecentCalls[len(snap.RecentCalls)-1]
		if !last.IsError {
			t.Error("ok:false result must be recorded as an error call")
		}
		return "continue", "", nil
	})
	wrapped := WrapProgressJudge(inner, "sess-1", mon, judge, func(string, ProgressJudgeEvent) {})
	for i := 0; i < agentutils.ProgressJudgeMinCalls; i++ {
		if _, err := wrapped.Execute(context.Background(), map[string]interface{}{"command": "make"}); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	}
}

func TestWrapProgressJudge_DelegatesMetadata(t *testing.T) {
	inner := &progressStubTool{MockTool: MockTool{name: "Bash"}}
	mon := agentutils.NewProgressMonitor(time.Time{})
	judge := agentutils.ProgressJudgeFunc(func(context.Context, agentutils.ProgressJudgeSnapshot) (string, string, error) {
		return "continue", "", nil
	})
	wrapped := WrapProgressJudge(inner, "sess-1", mon, judge, func(string, ProgressJudgeEvent) {})
	if wrapped.Name() != "Bash" {
		t.Fatalf("Name = %q", wrapped.Name())
	}
	if wrapped.Description() != inner.Description() {
		t.Fatal("Description must delegate")
	}
	if len(wrapped.Schema()) != len(inner.Schema()) {
		t.Fatal("Schema must delegate")
	}
	_ = wrapped.Metadata()
}

func TestProgressResultText(t *testing.T) {
	if got := progressResultText(nil, nil); got != "" {
		t.Fatalf("nil result = %q", got)
	}
	if got := progressResultText("plain", nil); got != "plain" {
		t.Fatalf("string result = %q", got)
	}
	if got := progressResultText(map[string]interface{}{"ok": true}, nil); got != `{"ok":true}` {
		t.Fatalf("map result = %q", got)
	}
	if got := progressResultText(nil, errors.New("boom")); got != "boom" {
		t.Fatalf("error result = %q", got)
	}
}

func TestProgressResultIsError(t *testing.T) {
	tests := []struct {
		name string
		out  interface{}
		want bool
	}{
		{"non-map", "text", false},
		{"ok true", map[string]interface{}{"ok": true}, false},
		{"ok false", map[string]interface{}{"ok": false}, true},
		{"exit zero", map[string]interface{}{"exit_code": 0}, false},
		{"exit int", map[string]interface{}{"exit_code": 2}, true},
		{"exit int64", map[string]interface{}{"exit_code": int64(1)}, true},
		{"exit float", map[string]interface{}{"exit_code": float64(1)}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := progressResultIsError(tc.out); got != tc.want {
				t.Fatalf("progressResultIsError(%v) = %v, want %v", tc.out, got, tc.want)
			}
		})
	}
}
