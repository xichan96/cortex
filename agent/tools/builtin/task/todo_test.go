package task

import (
	"context"
	stderrors "errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/pkg/errors"
)

func newTool(t *testing.T) *TodoTool {
	t.Helper()
	tool, ok := NewTodoTool().(*TodoTool)
	if !ok {
		t.Fatalf("NewTodoTool returned %T", NewTodoTool())
	}
	return tool
}

func mustExecute(t *testing.T, tool types.Tool, input map[string]interface{}) map[string]interface{} {
	t.Helper()
	raw, err := tool.Execute(context.Background(), input)
	if err != nil {
		t.Fatalf("Execute(%v): %v", input, err)
	}
	out, ok := raw.(map[string]interface{})
	if !ok {
		t.Fatalf("Execute(%v) = %T, want map[string]interface{}", input, raw)
	}
	return out
}

func TestTodoToolIdentity(t *testing.T) {
	t.Parallel()

	tool := NewTodoTool()
	var _ types.Tool = tool

	if tool.Name() != "todo" {
		t.Fatalf("Name = %q, want todo", tool.Name())
	}
	if strings.TrimSpace(tool.Description()) == "" {
		t.Fatal("Description is empty")
	}

	schema := tool.Schema()
	if schema["type"] != "object" {
		t.Fatalf("schema type = %v, want object", schema["type"])
	}
	required, ok := schema["required"].([]string)
	if !ok || len(required) != 1 || required[0] != "operation" {
		t.Fatalf("required = %v, want [operation]", schema["required"])
	}
	props := schema["properties"].(map[string]interface{})
	op := props["operation"].(map[string]interface{})
	enum, ok := op["enum"].([]string)
	if !ok || strings.Join(enum, ",") != "add,remove,update,list" {
		t.Fatalf("operation enum = %v", op["enum"])
	}

	meta := tool.Metadata()
	if meta.SourceNodeName != "todo" || meta.ToolType != "task" || meta.IsFromToolkit {
		t.Fatalf("metadata = %+v", meta)
	}
}

func TestTodoAdd(t *testing.T) {
	t.Parallel()

	tool := newTool(t)

	out := mustExecute(t, tool, map[string]interface{}{"operation": "add", "content": "Run tests"})
	task, ok := out["task"].(*todoTask)
	if !ok {
		t.Fatalf("task = %T, want *todoTask", out["task"])
	}
	if task.ID != "t-1" {
		t.Fatalf("ID = %q, want t-1", task.ID)
	}
	if task.Content != "Run tests" || task.ActiveForm != "Run tests" {
		t.Fatalf("task = %+v, want active form to default to content", task)
	}
	if task.State != TaskStatePending {
		t.Fatalf("State = %q, want pending", task.State)
	}
	if task.CreatedAt.IsZero() || task.UpdatedAt.IsZero() {
		t.Fatalf("timestamps not set: %+v", task)
	}

	out = mustExecute(t, tool, map[string]interface{}{"operation": "add", "content": "Write docs", "active_form": "Writing docs"})
	task = out["task"].(*todoTask)
	if task.ID != "t-2" || task.ActiveForm != "Writing docs" {
		t.Fatalf("task = %+v", task)
	}
}

func TestTodoAddLegacyContentKey(t *testing.T) {
	t.Parallel()

	tool := newTool(t)
	out := mustExecute(t, tool, map[string]interface{}{"operation": "add", "task": "Legacy content"})
	task := out["task"].(*todoTask)
	if task.Content != "Legacy content" {
		t.Fatalf("Content = %q, want legacy fallback", task.Content)
	}
}

func TestTodoAddRequiresContent(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		input map[string]interface{}
	}{
		{name: "missing", input: map[string]interface{}{"operation": "add"}},
		{name: "empty", input: map[string]interface{}{"operation": "add", "content": ""}},
		{name: "wrong type", input: map[string]interface{}{"operation": "add", "content": 42}},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := newTool(t).Execute(context.Background(), tt.input)
			if !stderrors.Is(err, errors.EC_PARAMETER_MISSING) {
				t.Fatalf("error = %v, want EC_PARAMETER_MISSING", err)
			}
			if !strings.Contains(err.Error(), "content is required for add") {
				t.Fatalf("error = %q", err)
			}
		})
	}
}

func TestTodoRemove(t *testing.T) {
	t.Parallel()

	tool := newTool(t)
	add := mustExecute(t, tool, map[string]interface{}{"operation": "add", "content": "Temporary"})
	id := add["task"].(*todoTask).ID

	out := mustExecute(t, tool, map[string]interface{}{"operation": "remove", "task_id": id})
	if out["removed"] != id {
		t.Fatalf("removed = %v, want %q", out["removed"], id)
	}

	list := mustExecute(t, tool, map[string]interface{}{"operation": "list"})
	if list["count"] != 0 {
		t.Fatalf("count = %v, want 0 after remove", list["count"])
	}

	_, err := tool.Execute(context.Background(), map[string]interface{}{"operation": "remove", "task_id": id})
	if !stderrors.Is(err, errors.EC_TOOL_EXECUTION_FAILED) {
		t.Fatalf("remove unknown = %v, want EC_TOOL_EXECUTION_FAILED", err)
	}

	_, err = tool.Execute(context.Background(), map[string]interface{}{"operation": "remove"})
	if !stderrors.Is(err, errors.EC_PARAMETER_MISSING) {
		t.Fatalf("remove without id = %v, want EC_PARAMETER_MISSING", err)
	}
}

func TestTodoUpdate(t *testing.T) {
	t.Parallel()

	tool := newTool(t)
	add := mustExecute(t, tool, map[string]interface{}{"operation": "add", "content": "Old content"})
	id := add["task"].(*todoTask).ID

	out := mustExecute(t, tool, map[string]interface{}{
		"operation":   "update",
		"task_id":     id,
		"content":     "New content",
		"active_form": "Doing new content",
		"state":       "in_progress",
	})
	task := out["task"].(todoTask)
	if task.Content != "New content" || task.ActiveForm != "Doing new content" || task.State != TaskStateInProgress {
		t.Fatalf("task = %+v", task)
	}

	// The legacy "task" key also updates content.
	out = mustExecute(t, tool, map[string]interface{}{"operation": "update", "task_id": id, "task": "Legacy update"})
	if out["task"].(todoTask).Content != "Legacy update" {
		t.Fatalf("task = %+v, want legacy content update", out["task"])
	}

	// Empty optional fields are ignored.
	out = mustExecute(t, tool, map[string]interface{}{
		"operation": "update",
		"task_id":   id,
		"content":   "",
		"state":     "",
	})
	if got := out["task"].(todoTask); got.Content != "Legacy update" || got.State != TaskStateInProgress {
		t.Fatalf("task = %+v, want unchanged content and state", got)
	}
}

func TestTodoUpdateErrors(t *testing.T) {
	t.Parallel()

	tool := newTool(t)
	id := mustExecute(t, tool, map[string]interface{}{"operation": "add", "content": "T"})["task"].(*todoTask).ID

	tests := []struct {
		name  string
		input map[string]interface{}
		want  error
	}{
		{name: "missing id", input: map[string]interface{}{"operation": "update"}, want: errors.EC_PARAMETER_MISSING},
		{name: "unknown id", input: map[string]interface{}{"operation": "update", "task_id": "t-999"}, want: errors.EC_TOOL_EXECUTION_FAILED},
		{name: "invalid state", input: map[string]interface{}{"operation": "update", "task_id": id, "state": "bogus"}, want: errors.EC_TOOL_PARAMETER_INVALID},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := tool.Execute(context.Background(), tt.input)
			if !stderrors.Is(err, tt.want) {
				t.Fatalf("error = %v, want %v", err, tt.want)
			}
		})
	}
}

// A failed update must not leave the task partially mutated.
func TestTodoUpdateIsAtomicOnInvalidState(t *testing.T) {
	t.Parallel()

	tool := newTool(t)
	id := mustExecute(t, tool, map[string]interface{}{"operation": "add", "content": "Original"})["task"].(*todoTask).ID

	_, err := tool.Execute(context.Background(), map[string]interface{}{
		"operation": "update",
		"task_id":   id,
		"content":   "Should not stick",
		"state":     "bogus",
	})
	if !stderrors.Is(err, errors.EC_TOOL_PARAMETER_INVALID) {
		t.Fatalf("error = %v, want EC_TOOL_PARAMETER_INVALID", err)
	}

	out := mustExecute(t, tool, map[string]interface{}{"operation": "list"})
	tasks := out["tasks"].([]*todoTask)
	if len(tasks) != 1 {
		t.Fatalf("tasks = %d, want 1", len(tasks))
	}
	if tasks[0].Content != "Original" {
		t.Fatalf("Content = %q, invalid update partially applied", tasks[0].Content)
	}
	if tasks[0].State != TaskStatePending {
		t.Fatalf("State = %q, want pending", tasks[0].State)
	}
}

func TestTodoUpdateEnforcesSingleInProgress(t *testing.T) {
	t.Parallel()

	tool := newTool(t)
	a := mustExecute(t, tool, map[string]interface{}{"operation": "add", "content": "A"})["task"].(*todoTask).ID
	b := mustExecute(t, tool, map[string]interface{}{"operation": "add", "content": "B"})["task"].(*todoTask).ID

	mustExecute(t, tool, map[string]interface{}{"operation": "update", "task_id": a, "state": "in_progress"})
	mustExecute(t, tool, map[string]interface{}{"operation": "update", "task_id": b, "state": "in_progress"})

	out := mustExecute(t, tool, map[string]interface{}{"operation": "list"})
	inProgress := 0
	var stateA, stateB TaskState
	for _, task := range out["tasks"].([]*todoTask) {
		switch task.ID {
		case a:
			stateA = task.State
		case b:
			stateB = task.State
		}
		if task.State == TaskStateInProgress {
			inProgress++
		}
	}
	if inProgress != 1 {
		t.Fatalf("in_progress tasks = %d, want exactly 1", inProgress)
	}
	if stateA != TaskStatePending || stateB != TaskStateInProgress {
		t.Fatalf("states = %q/%q, want pending/in_progress", stateA, stateB)
	}
}

func TestTodoList(t *testing.T) {
	t.Parallel()

	tool := newTool(t)

	out := mustExecute(t, tool, map[string]interface{}{"operation": "list"})
	if out["count"] != 0 {
		t.Fatalf("count = %v, want 0", out["count"])
	}
	if tasks, ok := out["tasks"].([]*todoTask); !ok || len(tasks) != 0 {
		t.Fatalf("tasks = %v, want empty", out["tasks"])
	}

	first := mustExecute(t, tool, map[string]interface{}{"operation": "add", "content": "First"})["task"].(*todoTask).ID
	time.Sleep(2 * time.Millisecond)
	second := mustExecute(t, tool, map[string]interface{}{"operation": "add", "content": "Second"})["task"].(*todoTask).ID

	out = mustExecute(t, tool, map[string]interface{}{"operation": "list"})
	tasks := out["tasks"].([]*todoTask)
	if out["count"] != 2 || len(tasks) != 2 {
		t.Fatalf("count/tasks = %v/%d, want 2/2", out["count"], len(tasks))
	}
	if tasks[0].ID != first || tasks[1].ID != second {
		t.Fatalf("order = %s,%s; want %s,%s (created ascending)", tasks[0].ID, tasks[1].ID, first, second)
	}

	// The returned tasks are copies; mutating them must not corrupt the store.
	tasks[0].Content = "mutated"
	tasks[0].State = TaskStateCompleted
	out = mustExecute(t, tool, map[string]interface{}{"operation": "list"})
	if got := out["tasks"].([]*todoTask)[0]; got.Content != "First" || got.State != TaskStatePending {
		t.Fatalf("store was mutated through the list result: %+v", got)
	}
}

func TestTodoExecuteErrors(t *testing.T) {
	t.Parallel()

	tool := newTool(t)

	for _, input := range []map[string]interface{}{
		nil,
		{},
		{"operation": "unknown"},
		{"operation": 42},
	} {
		_, err := tool.Execute(context.Background(), input)
		if !stderrors.Is(err, errors.EC_PARAMETER_MISSING) {
			t.Fatalf("Execute(%v) error = %v, want EC_PARAMETER_MISSING", input, err)
		}
	}
}

func TestTodoExecuteHonoursContext(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	raw, err := newTool(t).Execute(ctx, map[string]interface{}{"operation": "list"})
	if raw != nil {
		t.Fatalf("result = %v, want nil", raw)
	}
	if !stderrors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
}

func TestTodoConcurrentAccess(t *testing.T) {
	t.Parallel()

	tool := newTool(t)
	const workers = 8

	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				raw, err := tool.Execute(context.Background(), map[string]interface{}{"operation": "add", "content": "task"})
				if err != nil {
					t.Errorf("add: %v", err)
					return
				}
				id := raw.(map[string]interface{})["task"].(*todoTask).ID
				if _, err := tool.Execute(context.Background(), map[string]interface{}{"operation": "update", "task_id": id, "state": "in_progress"}); err != nil {
					t.Errorf("update: %v", err)
					return
				}
				if _, err := tool.Execute(context.Background(), map[string]interface{}{"operation": "list"}); err != nil {
					t.Errorf("list: %v", err)
					return
				}
			}
		}()
	}
	wg.Wait()

	out := mustExecute(t, tool, map[string]interface{}{"operation": "list"})
	if out["count"] != workers*20 {
		t.Fatalf("count = %v, want %d", out["count"], workers*20)
	}
}

// A shared TodoTool instance must keep one task list per session: the factory
// registry is shared by every session it creates, so the state cannot live on
// the tool itself.
func TestTodoSessionsAreIsolated(t *testing.T) {
	t.Parallel()

	tool := newTool(t)
	ctxA := types.WithSessionID(context.Background(), "session-a")
	ctxB := types.WithSessionID(context.Background(), "session-b")

	mustSessionExecute := func(ctx context.Context, input map[string]interface{}) map[string]interface{} {
		t.Helper()
		raw, err := tool.Execute(ctx, input)
		if err != nil {
			t.Fatalf("Execute(%v): %v", input, err)
		}
		return raw.(map[string]interface{})
	}

	mustSessionExecute(ctxA, map[string]interface{}{"operation": "add", "content": "A task"})
	mustSessionExecute(ctxB, map[string]interface{}{"operation": "add", "content": "B task"})

	if got := mustSessionExecute(ctxA, map[string]interface{}{"operation": "list"})["count"]; got != 1 {
		t.Fatalf("session A count = %v, want 1", got)
	}
	if got := mustSessionExecute(ctxB, map[string]interface{}{"operation": "list"})["count"]; got != 1 {
		t.Fatalf("session B count = %v, want 1", got)
	}

	// Removing from A must not touch B.
	idA := mustSessionExecute(ctxA, map[string]interface{}{"operation": "list"})["tasks"].([]*todoTask)[0].ID
	mustSessionExecute(ctxA, map[string]interface{}{"operation": "remove", "task_id": idA})
	if got := mustSessionExecute(ctxB, map[string]interface{}{"operation": "list"})["count"]; got != 1 {
		t.Fatalf("session B count after A remove = %v, want 1", got)
	}
	// Without a session id the "" bucket stays independent too.
	ctx := context.Background()
	if got := mustSessionExecute(ctx, map[string]interface{}{"operation": "list"})["count"]; got != 0 {
		t.Fatalf("default bucket count = %v, want 0", got)
	}
}

// Every mutating operation returns the full task snapshot so a host can render
// the list from any todo call without issuing a separate list.
func TestTodoMutationsReturnSnapshot(t *testing.T) {
	t.Parallel()

	tool := newTool(t)
	ctx := types.WithSessionID(context.Background(), "snapshot-session")
	exec := func(input map[string]interface{}) map[string]interface{} {
		t.Helper()
		raw, err := tool.Execute(ctx, input)
		if err != nil {
			t.Fatalf("Execute(%v): %v", input, err)
		}
		return raw.(map[string]interface{})
	}

	add := exec(map[string]interface{}{"operation": "add", "content": "First"})
	tasks, ok := add["tasks"].([]*todoTask)
	if !ok || len(tasks) != 1 || add["count"] != 1 {
		t.Fatalf("add snapshot = %v / count %v, want 1 task", add["tasks"], add["count"])
	}
	if _, ok := add["task"].(*todoTask); !ok {
		t.Fatalf("add must keep the original task field, got %v", add["task"])
	}

	id := add["task"].(*todoTask).ID
	update := exec(map[string]interface{}{"operation": "update", "task_id": id, "state": "completed"})
	tasks = update["tasks"].([]*todoTask)
	if len(tasks) != 1 || tasks[0].State != TaskStateCompleted || update["count"] != 1 {
		t.Fatalf("update snapshot = %+v, want one completed task", tasks)
	}

	remove := exec(map[string]interface{}{"operation": "remove", "task_id": id})
	if got := remove["tasks"].([]*todoTask); len(got) != 0 || remove["count"] != 0 {
		t.Fatalf("remove snapshot = %v / count %v, want empty", remove["tasks"], remove["count"])
	}
	if remove["removed"] != id {
		t.Fatalf("remove must keep the original removed field, got %v", remove["removed"])
	}
}
