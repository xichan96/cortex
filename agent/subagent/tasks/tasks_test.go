package tasks

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/subagent/manager"
	"github.com/xichan96/cortex/agent/types"
)

// fakeExecutor 可控的子代理执行器：立即返回、阻塞到放行/ctx 取消，或 panic。
type fakeExecutor struct {
	mu         sync.Mutex
	calls      int
	started    chan struct{}
	startedOne sync.Once
	release    chan struct{}
	result     *manager.Result
	err        error
	panicValue interface{}
}

func (e *fakeExecutor) ExecuteWithSession(
	ctx context.Context, _, _, _ string,
) (*manager.Result, error) {
	e.mu.Lock()
	e.calls++
	e.mu.Unlock()
	if e.started != nil {
		e.startedOne.Do(func() { close(e.started) })
	}
	if e.panicValue != nil {
		panic(e.panicValue)
	}
	if e.release != nil {
		select {
		case <-e.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return e.result, e.err
}

func (e *fakeExecutor) callCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.calls
}

func blockingExecutor() *fakeExecutor {
	return &fakeExecutor{
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
}

func completedExecutor(output string) *fakeExecutor {
	return &fakeExecutor{result: &manager.Result{
		Output:       output,
		Status:       manager.StatusCompleted,
		DurationMS:   12,
		Iterations:   2,
		FilesChanged: []string{"a.go"},
		Usage:        types.Usage{PromptTokens: 3, CompletionTokens: 4, TotalTokens: 7},
	}}
}

func mustSpawn(t *testing.T, m *Manager, sessionID, prompt string) string {
	t.Helper()
	resp, err := m.Spawn(sessionID, "general", prompt, "")
	if err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	id, _ := resp["task_id"].(string)
	if id == "" {
		t.Fatalf("Spawn returned no task_id: %+v", resp)
	}
	return id
}

func waitStarted(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("executor never started")
	}
}

func TestSpawnWaitListSuccess(t *testing.T) {
	m := New(Config{Executor: completedExecutor("child done")})

	resp, err := m.Spawn("s1", "", "inspect repo", "scan")
	if err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	if resp["status"] != "spawned" {
		t.Fatalf("spawn status = %v", resp["status"])
	}
	if resp["agent"] != "general" {
		t.Fatalf("default agent = %v, want general", resp["agent"])
	}
	if resp["max_concurrent_spawns"] != DefaultMaxConcurrentPerSession {
		t.Fatalf("max_concurrent_spawns = %v", resp["max_concurrent_spawns"])
	}
	taskID := resp["task_id"].(string)

	out := m.Wait(context.Background(), "s1", taskID, time.Second)
	if out["task_id"] != taskID || out["completed"] != true || out["status"] != manager.StatusCompleted {
		t.Fatalf("wait result = %+v", out)
	}
	if out["output"] != "child done" || out["duration_ms"] != int64(12) || out["iterations"] != 2 {
		t.Fatalf("wait fields = %+v", out)
	}
	if files, ok := out["files_changed"].([]string); !ok || len(files) != 1 || files[0] != "a.go" {
		t.Fatalf("files_changed = %#v", out["files_changed"])
	}
	if _, ok := out["usage"].(types.Usage); !ok {
		t.Fatalf("usage = %#v", out["usage"])
	}

	// wait 幂等：已完成任务可重复取回结果。
	again := m.Wait(context.Background(), "s1", taskID, time.Second)
	if again["status"] != manager.StatusCompleted || again["completed"] != true {
		t.Fatalf("second wait = %+v", again)
	}

	list := m.List("s1")
	if len(list) != 1 {
		t.Fatalf("List = %+v", list)
	}
	if list[0].TaskID != taskID || list[0].Status != StatusCompleted ||
		list[0].StartedAt == 0 || list[0].FinishedAt == 0 {
		t.Fatalf("List info = %+v", list[0])
	}
	if list[0].DurationMS != 12 || len(list[0].Files) != 1 {
		t.Fatalf("List result fields = %+v", list[0])
	}
}

func TestSpawnValidation(t *testing.T) {
	if _, err := New(Config{}).Spawn("s", "general", "task", ""); err == nil ||
		!strings.Contains(err.Error(), "子代理不可用") {
		t.Fatalf("nil executor error = %v", err)
	}

	m := New(Config{Executor: completedExecutor("ok")})
	if _, err := m.Spawn("", "general", "task", ""); err == nil ||
		!strings.Contains(err.Error(), "缺少会话标识") {
		t.Fatalf("missing session error = %v", err)
	}
	if _, err := m.Spawn("s", "general", "", ""); err == nil ||
		!strings.Contains(err.Error(), "task is required") {
		t.Fatalf("missing task error = %v", err)
	}
}

func TestSpawnPerSessionLimit(t *testing.T) {
	exec := blockingExecutor()
	m := New(Config{Executor: exec, MaxPerSession: 2})

	var ids []string
	for i := 0; i < 2; i++ {
		ids = append(ids, mustSpawn(t, m, "limit", "task"))
	}
	_, err := m.Spawn("limit", "general", "one too many", "")
	if err == nil || !strings.Contains(err.Error(), "2") {
		t.Fatalf("over-limit error = %v, want it to mention the cap", err)
	}

	m.CancelSession("limit")
	for _, id := range ids {
		out := m.Wait(context.Background(), "limit", id, 5*time.Second)
		if out["status"] != manager.StatusCancelled || out["completed"] != false {
			t.Fatalf("task %s after cancel = %+v", id, out)
		}
	}
}

func TestCancelRunningAndIdempotent(t *testing.T) {
	exec := blockingExecutor()
	m := New(Config{Executor: exec})
	taskID := mustSpawn(t, m, "cancel", "long task")
	waitStarted(t, exec.started)

	out := m.Cancel("cancel", taskID)
	if out["status"] != "cancel_requested" {
		t.Fatalf("cancel = %+v", out)
	}

	waited := m.Wait(context.Background(), "cancel", taskID, 5*time.Second)
	if waited["status"] != manager.StatusCancelled || waited["completed"] != false {
		t.Fatalf("wait after cancel = %+v", waited)
	}

	// 已结束任务再 cancel：幂等返回终态。
	again := m.Cancel("cancel", taskID)
	if again["status"] != manager.StatusCancelled {
		t.Fatalf("second cancel = %+v", again)
	}
	// 未知 task_id：不暴露其它会话的存在性。
	if got := m.Cancel("cancel", "sub_missing"); got["status"] != "unknown" {
		t.Fatalf("cancel unknown = %+v", got)
	}
	if got := m.Cancel("cancel", ""); got["status"] != "unknown" {
		t.Fatalf("cancel empty = %+v", got)
	}
}

func TestWaitTimeoutAndCancellation(t *testing.T) {
	exec := blockingExecutor()
	m := New(Config{Executor: exec})
	taskID := mustSpawn(t, m, "wait", "long task")
	waitStarted(t, exec.started)

	out := m.Wait(context.Background(), "wait", taskID, 20*time.Millisecond)
	if out["timed_out"] != true || out["status"] != StatusRunning || out["completed"] != false {
		t.Fatalf("short wait = %+v", out)
	}
	if msg, _ := out["message"].(string); !strings.Contains(msg, "仍在后台运行") {
		t.Fatalf("timeout message = %q", msg)
	}

	// 父轮次停止：wait 随轮次 ctx 取消。
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	out = m.Wait(ctx, "wait", taskID, time.Second)
	if out["timed_out"] != true || out["status"] != "cancelled" {
		t.Fatalf("cancelled wait = %+v", out)
	}

	// 未知/空 task_id。
	if got := m.Wait(context.Background(), "wait", "missing", time.Second); got["status"] != "unknown" {
		t.Fatalf("unknown wait = %+v", got)
	}
	if got := m.Wait(context.Background(), "wait", "", time.Second); got["status"] != "unknown" {
		t.Fatalf("empty wait = %+v", got)
	}

	m.CancelSession("wait")
	m.Wait(context.Background(), "wait", taskID, 5*time.Second)
}

func TestTaskTimeout(t *testing.T) {
	exec := blockingExecutor()
	m := New(Config{Executor: exec, TaskTimeout: 25 * time.Millisecond})
	taskID := mustSpawn(t, m, "timeout", "too slow")

	out := m.Wait(context.Background(), "timeout", taskID, 5*time.Second)
	if out["status"] != manager.StatusTimeout || out["completed"] != false {
		t.Fatalf("timeout result = %+v", out)
	}
	// 执行器把 ctx 错误带回来时，信封保留原始错误文案；至少不能为空。
	if msg, _ := out["error"].(string); msg == "" {
		t.Fatalf("timeout result has no error: %+v", out)
	}
}

func TestTaskUsesSessionContext(t *testing.T) {
	base, cancelBase := context.WithCancel(context.Background())
	exec := blockingExecutor()
	m := New(Config{
		Executor:       exec,
		SessionContext: func(string) context.Context { return base },
	})
	taskID := mustSpawn(t, m, "session-ctx", "long task")
	waitStarted(t, exec.started)

	// 会话级 ctx 取消（不是工具/轮次 ctx）→ 任务收到 cancelled。
	cancelBase()
	out := m.Wait(context.Background(), "session-ctx", taskID, 5*time.Second)
	if out["status"] != manager.StatusCancelled {
		t.Fatalf("session-context cancellation = %+v", out)
	}
}

func TestPanicIsFoldedIntoError(t *testing.T) {
	m := New(Config{Executor: &fakeExecutor{panicValue: "kaboom"}})
	taskID := mustSpawn(t, m, "panic", "boom")

	out := m.Wait(context.Background(), "panic", taskID, 5*time.Second)
	if out["status"] != manager.StatusError || out["completed"] != false {
		t.Fatalf("panic result = %+v", out)
	}
	if msg, _ := out["error"].(string); !strings.Contains(msg, "panic") || !strings.Contains(msg, "kaboom") {
		t.Fatalf("panic error = %q", msg)
	}
}

func TestCloseSessionDropsTasks(t *testing.T) {
	exec := blockingExecutor()
	m := New(Config{Executor: exec})
	taskID := mustSpawn(t, m, "close", "long task")
	waitStarted(t, exec.started)

	m.CloseSession("close")
	if list := m.List("close"); len(list) != 0 {
		t.Fatalf("List after CloseSession = %+v", list)
	}
	if got := m.Wait(context.Background(), "close", taskID, time.Second); got["status"] != "unknown" {
		t.Fatalf("wait after CloseSession = %+v", got)
	}
	// 关闭后新任务表可以重新建立。
	if id := mustSpawn(t, m, "close", "new task"); id == "" {
		t.Fatal("spawn after CloseSession failed")
	}
	close(exec.release)
	m.CloseAll()
}

func TestCloseAllCancelsEverything(t *testing.T) {
	exec := blockingExecutor()
	m := New(Config{Executor: exec})
	mustSpawn(t, m, "a", "task a")
	mustSpawn(t, m, "b", "task b")
	waitStarted(t, exec.started)

	m.CloseAll()
	for _, sessionID := range []string{"a", "b"} {
		if list := m.List(sessionID); len(list) != 0 {
			t.Fatalf("List(%s) after CloseAll = %+v", sessionID, list)
		}
	}
}
