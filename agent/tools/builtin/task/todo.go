// Package task provides todo/task-list tools for multi-step work.
package task

import (
	"context"
	_ "embed"
	stderrors "errors"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/pkg/errors"
)

type TaskState string

const (
	TaskStatePending    TaskState = "pending"
	TaskStateInProgress TaskState = "in_progress"
	TaskStateCompleted  TaskState = "completed"
	TaskStateCancelled  TaskState = "cancelled"
)

type todoTask struct {
	ID         string    `json:"id"`
	Content    string    `json:"content"`
	ActiveForm string    `json:"active_form"`
	State      TaskState `json:"state"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// todoBucket holds the tasks of one session. A TodoTool instance is shared by
// every session created from the same factory, so the state is keyed by the
// session id carried in the tool context instead of living on the tool.
type todoBucket struct {
	mu    sync.RWMutex
	tasks map[string]*todoTask
}

func newTodoBucket() *todoBucket {
	return &todoBucket{tasks: make(map[string]*todoTask)}
}

type TodoTool struct {
	mu       sync.RWMutex
	sessions map[string]*todoBucket
	seq      atomic.Int64
}

func NewTodoTool() types.Tool {
	return &TodoTool{sessions: make(map[string]*todoBucket)}
}

func (t *TodoTool) Name() string {
	return "todo"
}

//go:embed todo.txt
var todoDescription string

func (t *TodoTool) Description() string {
	return todoDescription
}

func (t *TodoTool) Schema() map[string]interface{} {
	return map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"operation": map[string]interface{}{
				"type":        "string",
				"description": "add | remove | update | list",
				"enum":        []string{"add", "remove", "update", "list"},
			},
			"task_id": map[string]interface{}{
				"type":        "string",
				"description": "Task id for remove or update.",
			},
			"content": map[string]interface{}{
				"type":        "string",
				"description": "Imperative description (e.g. Run tests). Required for add; optional for update.",
			},
			"active_form": map[string]interface{}{
				"type":        "string",
				"description": "Present-continuous form (e.g. Running tests). Optional on add (derived if omitted).",
			},
			"state": map[string]interface{}{
				"type":        "string",
				"description": "For update: pending | in_progress | completed | cancelled",
				"enum":        []string{"pending", "in_progress", "completed", "cancelled"},
			},
		},
		"required": []string{"operation"},
	}
}

// bucket returns the task bucket of the session carried by ctx. Without a
// session id (a bare tool call in a test, or a host that does not pass one)
// every call shares the "" bucket, which keeps the old single-list behavior.
func (t *TodoTool) bucket(ctx context.Context) *todoBucket {
	sid := types.SessionIDFromContext(ctx)
	t.mu.RLock()
	b := t.sessions[sid]
	t.mu.RUnlock()
	if b != nil {
		return b
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if b = t.sessions[sid]; b == nil {
		b = newTodoBucket()
		t.sessions[sid] = b
	}
	return b
}

func (t *TodoTool) Execute(ctx context.Context, input map[string]interface{}) (interface{}, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	op, _ := input["operation"].(string)
	b := t.bucket(ctx)
	switch op {
	case "add":
		return t.opAdd(b, input)
	case "remove":
		return t.opRemove(b, input)
	case "update":
		return t.opUpdate(b, input)
	case "list":
		return opList(b)
	default:
		return nil, errors.EC_PARAMETER_MISSING.Wrap(stderrors.New("operation must be add, remove, update, or list"))
	}
}

// snapshotLocked returns a sorted copy of the bucket's tasks. Callers must
// hold at least the read lock.
func snapshotLocked(b *todoBucket) []*todoTask {
	list := make([]*todoTask, 0, len(b.tasks))
	for _, v := range b.tasks {
		p := new(todoTask)
		*p = *v
		list = append(list, p)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].CreatedAt.Before(list[j].CreatedAt) })
	return list
}

// withSnapshotLocked adds the full task list to a mutating operation's result
// so a host can render the current list from any todo call (add/remove/update/
// list) without issuing a separate list. The original fields are preserved.
// Callers must hold the bucket's write lock.
func withSnapshotLocked(b *todoBucket, out map[string]interface{}) map[string]interface{} {
	tasks := snapshotLocked(b)
	out["tasks"] = tasks
	out["count"] = len(tasks)
	return out
}

func (t *TodoTool) opAdd(b *todoBucket, input map[string]interface{}) (interface{}, error) {
	content, _ := input["content"].(string)
	if content == "" {
		if v, ok := input["task"].(string); ok {
			content = v
		}
	}
	if content == "" {
		return nil, errors.EC_PARAMETER_MISSING.Wrap(stderrors.New("content is required for add"))
	}
	activeForm, _ := input["active_form"].(string)
	if activeForm == "" {
		activeForm = content
	}
	id := "t-" + strconv.FormatInt(t.seq.Add(1), 10)
	now := time.Now()
	nt := &todoTask{ID: id, Content: content, ActiveForm: activeForm, State: TaskStatePending, CreatedAt: now, UpdatedAt: now}
	b.mu.Lock()
	b.tasks[id] = nt
	out := withSnapshotLocked(b, map[string]interface{}{"task": nt})
	b.mu.Unlock()
	return out, nil
}

func (t *TodoTool) opRemove(b *todoBucket, input map[string]interface{}) (interface{}, error) {
	id, _ := input["task_id"].(string)
	if id == "" {
		return nil, errors.EC_PARAMETER_MISSING.Wrap(stderrors.New("task_id is required for remove"))
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.tasks[id]; !ok {
		return nil, errors.EC_TOOL_EXECUTION_FAILED.Wrap(stderrors.New("unknown task_id"))
	}
	delete(b.tasks, id)
	return withSnapshotLocked(b, map[string]interface{}{"removed": id}), nil
}

func parseState(s string) (TaskState, error) {
	switch TaskState(s) {
	case TaskStatePending, TaskStateInProgress, TaskStateCompleted, TaskStateCancelled:
		return TaskState(s), nil
	default:
		return "", stderrors.New("invalid state")
	}
}

func (t *TodoTool) opUpdate(b *todoBucket, input map[string]interface{}) (interface{}, error) {
	id, _ := input["task_id"].(string)
	if id == "" {
		return nil, errors.EC_PARAMETER_MISSING.Wrap(stderrors.New("task_id is required for update"))
	}
	// Validate the requested state before mutating anything so a rejected
	// update cannot leave the task partially modified.
	var nextState TaskState
	if v, ok := input["state"].(string); ok && v != "" {
		st, err := parseState(v)
		if err != nil {
			return nil, errors.EC_TOOL_PARAMETER_INVALID.Wrap(err)
		}
		nextState = st
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	task, ok := b.tasks[id]
	if !ok {
		return nil, errors.EC_TOOL_EXECUTION_FAILED.Wrap(stderrors.New("unknown task_id"))
	}
	if v, ok := input["content"].(string); ok && v != "" {
		task.Content = v
	} else if v, ok := input["task"].(string); ok && v != "" {
		task.Content = v
	}
	if v, ok := input["active_form"].(string); ok && v != "" {
		task.ActiveForm = v
	}
	if nextState != "" {
		if nextState == TaskStateInProgress {
			for tid, o := range b.tasks {
				if tid != id && o.State == TaskStateInProgress {
					o.State = TaskStatePending
					o.UpdatedAt = time.Now()
				}
			}
		}
		task.State = nextState
	}
	task.UpdatedAt = time.Now()
	out := *task
	return withSnapshotLocked(b, map[string]interface{}{"task": out}), nil
}

func opList(b *todoBucket) (interface{}, error) {
	b.mu.RLock()
	tasks := snapshotLocked(b)
	b.mu.RUnlock()
	return map[string]interface{}{"tasks": tasks, "count": len(tasks)}, nil
}

func (t *TodoTool) Metadata() types.ToolMetadata {
	return types.ToolMetadata{
		SourceNodeName: "todo",
		IsFromToolkit:  false,
		ToolType:       "task",
	}
}
