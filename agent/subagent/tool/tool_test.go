package tool

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/subagent/manager"
	"github.com/xichan96/cortex/agent/subagent/tasks"
	"github.com/xichan96/cortex/agent/types"
)

type fakeSyncTool struct {
	calls  int
	input  map[string]interface{}
	result interface{}
	err    error
}

func (f *fakeSyncTool) Name() string                   { return "delegate_to_agent" }
func (f *fakeSyncTool) Description() string            { return "sync delegate" }
func (f *fakeSyncTool) Schema() map[string]interface{} { return nil }
func (f *fakeSyncTool) Metadata() types.ToolMetadata   { return types.ToolMetadata{} }

func (f *fakeSyncTool) Execute(_ context.Context, input map[string]interface{}) (interface{}, error) {
	f.calls++
	f.input = input
	return f.result, f.err
}

// fakeExecutor 供 tasks.Manager 使用的可控执行器。
type fakeExecutor struct {
	mu         sync.Mutex
	started    chan struct{}
	startedOne sync.Once
	release    chan struct{}
	result     *manager.Result
}

func (e *fakeExecutor) ExecuteWithSession(
	ctx context.Context, _, _, _ string,
) (*manager.Result, error) {
	if e.started != nil {
		e.startedOne.Do(func() { close(e.started) })
	}
	if e.release != nil {
		select {
		case <-e.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if e.result != nil {
		return e.result, nil
	}
	return &manager.Result{Status: manager.StatusCompleted, Output: "child done"}, nil
}

func completedTasks() *tasks.Manager {
	return tasks.New(tasks.Config{Executor: &fakeExecutor{}})
}

func waitStarted(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("executor never started")
	}
}

func TestDefaults(t *testing.T) {
	tool := New(Config{})
	if got := tool.Name(); got != DefaultName {
		t.Fatalf("name = %q, want %q", got, DefaultName)
	}
	desc := tool.Description()
	for _, want := range []string{
		"action", "run", "spawn", "wait", "list", "cancel",
		"每会话最多 3 个", "默认 30s", "最长 150s",
		"Read", "Glob", "Grep", "WebFetch", "WebSearch",
	} {
		if !strings.Contains(desc, want) {
			t.Fatalf("description missing %q:\n%s", want, desc)
		}
	}
	if got := tool.Metadata().Extra["no_cache"]; got != true {
		t.Fatalf("no_cache = %v, want true", got)
	}
	schema := tool.Schema()
	props := schema["properties"].(map[string]interface{})
	action := props["action"].(map[string]interface{})
	enum := action["enum"].([]string)
	if len(enum) != 5 {
		t.Fatalf("action enum = %v", enum)
	}
}

func TestCustomToolNameReadonlyAndHint(t *testing.T) {
	tool := New(Config{
		ToolName:      "delegate_readonly",
		ReadonlyTools: []string{"Read", "Grep"},
		ExtraHint:     "宿主业务 API 对子代理不可见。",
	})
	if got := tool.Name(); got != "delegate_readonly" {
		t.Fatalf("name = %q", got)
	}
	desc := tool.Description()
	for _, want := range []string{"Read、Grep", "宿主业务 API 对子代理不可见。"} {
		if !strings.Contains(desc, want) {
			t.Fatalf("description missing %q:\n%s", want, desc)
		}
	}
	if strings.Contains(desc, "Glob") {
		t.Fatalf("custom readonly list must not mention Glob:\n%s", desc)
	}
}

func TestActionRouting(t *testing.T) {
	sync := &fakeSyncTool{result: &manager.Envelope{Status: manager.StatusCompleted, Output: "sync done"}}
	tool := New(Config{
		SyncTool:  sync,
		Tasks:     completedTasks(),
		SessionID: "route",
	})
	ctx := context.Background()

	if _, err := tool.Execute(ctx, map[string]interface{}{"action": "bogus", "task": "x"}); err == nil ||
		!strings.Contains(err.Error(), "unknown action") ||
		!strings.Contains(err.Error(), ActionCancel) {
		t.Fatalf("unknown action error = %v", err)
	}

	for _, c := range []struct {
		action string
		want   string
	}{
		{ActionRun, "task is required"},
		{ActionSpawn, "task is required"},
		{ActionWait, "task_id is required"},
		{ActionCancel, "task_id is required"},
	} {
		if _, err := tool.Execute(ctx, map[string]interface{}{"action": c.action}); err == nil ||
			!strings.Contains(err.Error(), c.want) {
			t.Fatalf("action=%s error = %v, want %q", c.action, err, c.want)
		}
	}

	empty, err := tool.Execute(ctx, map[string]interface{}{"action": ActionList})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	infos, ok := empty.(map[string]interface{})["tasks"].([]tasks.TaskInfo)
	if !ok || len(infos) != 0 {
		t.Fatalf("empty list = %#v", empty)
	}

	// 显式 run：默认 agent general，task 去空白；原 map 不被修改。
	input := map[string]interface{}{"action": ActionRun, "task": "  say hi  "}
	out, err := tool.Execute(ctx, input)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if out != sync.result {
		t.Fatalf("run result = %#v, want sync tool result", out)
	}
	if sync.input["agent"] != "general" || sync.input["task"] != "say hi" {
		t.Fatalf("run input = %#v", sync.input)
	}
	if _, mutated := input["agent"]; mutated {
		t.Fatalf("caller input was mutated: %#v", input)
	}

	// 缺省 action 按 run（旧会话兼容）。
	if _, err := tool.Execute(ctx, map[string]interface{}{"task": "again"}); err != nil {
		t.Fatalf("default run: %v", err)
	}
	if sync.calls != 2 {
		t.Fatalf("sync calls = %d, want 2", sync.calls)
	}
}

func TestSpawnWaitCancelFlow(t *testing.T) {
	mgr := completedTasks()
	tool := New(Config{Tasks: mgr, SessionID: "flow"})
	ctx := context.Background()

	out, err := tool.Execute(ctx, map[string]interface{}{
		"action": ActionSpawn, "task": "background",
	})
	if err != nil {
		t.Fatalf("spawn: %v", err)
	}
	spawned := out.(map[string]interface{})
	if spawned["status"] != "spawned" {
		t.Fatalf("spawn = %#v", spawned)
	}
	taskID := spawned["task_id"].(string)

	out, err = tool.Execute(ctx, map[string]interface{}{"action": ActionList})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	infos := out.(map[string]interface{})["tasks"].([]tasks.TaskInfo)
	if len(infos) != 1 || infos[0].TaskID != taskID {
		t.Fatalf("list after spawn = %+v", infos)
	}

	out, err = tool.Execute(ctx, map[string]interface{}{
		"action": ActionWait, "task_id": taskID, "timeout_ms": 5000,
	})
	if err != nil {
		t.Fatalf("wait: %v", err)
	}
	waited := out.(map[string]interface{})
	if waited["task_id"] != taskID || waited["status"] != manager.StatusCompleted || waited["completed"] != true {
		t.Fatalf("wait = %+v", waited)
	}

	// 已完成任务 cancel：幂等返回终态（completed，而不是 cancel_requested）。
	out, err = tool.Execute(ctx, map[string]interface{}{"action": ActionCancel, "task_id": taskID})
	if err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if got := out.(map[string]interface{}); got["status"] != manager.StatusCompleted {
		t.Fatalf("cancel completed task = %+v", got)
	}

	// 未知 task_id。
	out, err = tool.Execute(ctx, map[string]interface{}{"action": ActionCancel, "task_id": "sub_missing"})
	if err != nil {
		t.Fatalf("cancel unknown: %v", err)
	}
	if got := out.(map[string]interface{}); got["status"] != "unknown" {
		t.Fatalf("cancel unknown = %+v", got)
	}
}

func TestCancelRunningTask(t *testing.T) {
	exec := &fakeExecutor{started: make(chan struct{}), release: make(chan struct{})}
	mgr := tasks.New(tasks.Config{Executor: exec})
	tool := New(Config{Tasks: mgr, SessionID: "cancel"})
	ctx := context.Background()

	out, err := tool.Execute(ctx, map[string]interface{}{"action": ActionSpawn, "task": "long"})
	if err != nil {
		t.Fatalf("spawn: %v", err)
	}
	taskID := out.(map[string]interface{})["task_id"].(string)
	waitStarted(t, exec.started)

	out, err = tool.Execute(ctx, map[string]interface{}{"action": ActionCancel, "task_id": taskID})
	if err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if got := out.(map[string]interface{}); got["status"] != "cancel_requested" {
		t.Fatalf("cancel = %+v", got)
	}

	out, err = tool.Execute(ctx, map[string]interface{}{
		"action": ActionWait, "task_id": taskID, "timeout_ms": 5000,
	})
	if err != nil {
		t.Fatalf("wait: %v", err)
	}
	waited := out.(map[string]interface{})
	if waited["status"] != manager.StatusCancelled || waited["completed"] != false {
		t.Fatalf("wait after cancel = %+v", waited)
	}
}

func TestWaitTimeoutBounds(t *testing.T) {
	cases := []struct {
		name string
		raw  interface{}
		def  time.Duration
		max  time.Duration
		want time.Duration
	}{
		{"nil uses default", nil, 0, 0, tasks.DefaultWaitTimeout},
		{"int64", int64(5000), 0, 0, 5 * time.Second},
		{"float64", float64(2500), 0, 0, 2500 * time.Millisecond},
		{"oversized clamps to max", 999999, 0, 0, tasks.MaxWaitTimeout},
		{"zero uses default", 0, 0, 0, tasks.DefaultWaitTimeout},
		{"custom default", nil, 10 * time.Second, 20 * time.Second, 10 * time.Second},
		{"custom between bounds", int64(15000), 10 * time.Second, 20 * time.Second, 15 * time.Second},
		{"custom oversized", int64(99999), 10 * time.Second, 20 * time.Second, 20 * time.Second},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := NormalizeWaitTimeout(c.raw, c.def, c.max); got != c.want {
				t.Fatalf("NormalizeWaitTimeout(%v) = %s, want %s", c.raw, got, c.want)
			}
		})
	}

	tool := New(Config{DefaultWaitTimeout: 10 * time.Second, MaxWaitTimeout: 20 * time.Second})
	if got := tool.WaitTimeout(nil); got != 10*time.Second {
		t.Fatalf("tool default = %s", got)
	}
	if got := tool.WaitTimeout(int64(99999)); got != 20*time.Second {
		t.Fatalf("tool max = %s", got)
	}
}

func TestUnavailableDependencies(t *testing.T) {
	tool := New(Config{})
	ctx := context.Background()

	if _, err := tool.Execute(ctx, map[string]interface{}{"task": "x"}); err == nil ||
		!strings.Contains(err.Error(), "子代理不可用") {
		t.Fatalf("run without sync tool = %v", err)
	}
	for _, action := range []string{ActionSpawn, ActionWait, ActionList, ActionCancel} {
		if _, err := tool.Execute(ctx, map[string]interface{}{
			"action": action, "task": "x", "task_id": "t",
		}); err == nil || !strings.Contains(err.Error(), "后台子代理任务表不可用") {
			t.Fatalf("action=%s without tasks = %v", action, err)
		}
	}
}
