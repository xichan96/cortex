// Package tool 提供模型可见的唯一子代理控制工具 delegate_to_agent。
//
// 一个 schema，五个 action：
//   - run（默认）：同步委派，直接返回底层 SyncTool 的结果；
//   - spawn/wait/list/cancel：走 tasks 包的并行任务表。
//
// 控制工具本身不再注册进子代理的工具表，因此子代理不能递归派发。
package tool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/xichan96/cortex/agent/subagent/manager"
	"github.com/xichan96/cortex/agent/subagent/tasks"
	"github.com/xichan96/cortex/agent/types"
)

// DefaultName 控制工具的默认名字。
const DefaultName = "delegate_to_agent"

// action 取值。run 是默认值，保证旧会话（调用里没有 action）与漏传 action
// 的模型调用都走同步委派。
const (
	ActionRun    = "run"
	ActionSpawn  = "spawn"
	ActionWait   = "wait"
	ActionList   = "list"
	ActionCancel = "cancel"
)

// Config 控制 delegate_to_agent 的组合方式。
type Config struct {
	// ToolName 工具名；空值使用 DefaultName。
	ToolName string
	// SyncTool 绑定会话的同步委派工具（通常来自 manager.Manager.SyncTool）。
	// 为 nil 时 action=run 返回可用性错误。
	SyncTool types.Tool
	// Tasks 并行任务表；为 nil 时 spawn/wait/list/cancel 返回可用性错误。
	Tasks *tasks.Manager
	// SessionID 当前父会话标识。
	SessionID string
	// ReadonlyTools 子代理白名单，用于生成工具描述；空值使用 manager 默认值。
	ReadonlyTools []string
	// ExtraHint 追加到工具描述末尾的宿主提示（例如额外不可见工具）。
	ExtraHint string
	// DefaultWaitTimeout / MaxWaitTimeout 控制 wait 的默认值与上限；
	// 空值继承 Tasks 的配置，再回退到 tasks 包默认值。
	DefaultWaitTimeout time.Duration
	MaxWaitTimeout     time.Duration
}

// Tool 是模型可见的唯一子代理控制工具。
type Tool struct {
	name      string
	delegate  types.Tool
	tasks     *tasks.Manager
	sessionID string

	readonlyTools []string
	extraHint     string

	defaultWaitTimeout time.Duration
	maxWaitTimeout     time.Duration
}

// New 构造控制工具。
func New(cfg Config) *Tool {
	name := strings.TrimSpace(cfg.ToolName)
	if name == "" {
		name = DefaultName
	}

	defaultWait := cfg.DefaultWaitTimeout
	if defaultWait <= 0 && cfg.Tasks != nil {
		defaultWait = cfg.Tasks.DefaultWaitTimeout()
	}
	if defaultWait <= 0 {
		defaultWait = tasks.DefaultWaitTimeout
	}
	maxWait := cfg.MaxWaitTimeout
	if maxWait <= 0 && cfg.Tasks != nil {
		maxWait = cfg.Tasks.MaxWaitTimeout()
	}
	if maxWait <= 0 {
		maxWait = tasks.MaxWaitTimeout
	}
	if defaultWait > maxWait {
		defaultWait = maxWait
	}

	return &Tool{
		name:               name,
		delegate:           cfg.SyncTool,
		tasks:              cfg.Tasks,
		sessionID:          cfg.SessionID,
		readonlyTools:      manager.NormalizeReadonlyTools(cfg.ReadonlyTools),
		extraHint:          strings.TrimSpace(cfg.ExtraHint),
		defaultWaitTimeout: defaultWait,
		maxWaitTimeout:     maxWait,
	}
}

func (t *Tool) Name() string { return t.name }

func (t *Tool) Description() string {
	maxConcurrent := tasks.DefaultMaxConcurrentPerSession
	if t.tasks != nil {
		maxConcurrent = t.tasks.MaxPerSession()
	}
	desc := fmt.Sprintf(
		"只读子代理。用 action 选择操作：\n"+
			"- run（默认）：同步执行一次只读探索，直接返回结果；\n"+
			"- spawn：后台派发，立即返回 task_id（每会话最多 %d 个）；\n"+
			"- wait：等待 spawn 的任务并取回结果（默认 %ds，最长 %ds；超时返回 timed_out=true）；\n"+
			"- list：列出本会话的子代理任务；\n"+
			"- cancel：取消仍在运行的任务；\n"+
			"子代理只能使用只读工具（%s），看不到写工具或 Bash。"+
			"多个相互独立的探索适合 spawn 后并行，不要用它委托写操作。",
		maxConcurrent,
		int(t.defaultWaitTimeout/time.Second),
		int(t.maxWaitTimeout/time.Second),
		strings.Join(t.readonlyTools, "、"),
	)
	if t.extraHint != "" {
		desc += "\n" + t.extraHint
	}
	return desc
}

func (t *Tool) Schema() map[string]interface{} {
	return map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"action": map[string]interface{}{
				"type": "string",
				"enum": []string{
					ActionRun, ActionSpawn, ActionWait, ActionList, ActionCancel,
				},
				"description": "操作类型，默认 run",
			},
			"agent": map[string]interface{}{
				"type":        "string",
				"description": "run/spawn 使用的子代理类型，默认 general",
				"enum":        []string{"general"},
			},
			"task": map[string]interface{}{
				"type":        "string",
				"description": "run/spawn 的任务描述：目标、范围与期望输出",
			},
			"task_name": map[string]interface{}{
				"type":        "string",
				"description": "可选，spawn 任务短名（用于展示）",
			},
			"task_id": map[string]interface{}{
				"type":        "string",
				"description": "wait/cancel 必填，spawn 返回的 task_id",
			},
			"timeout_ms": map[string]interface{}{
				"type":        "integer",
				"description": "可选，wait 最长等待毫秒数",
			},
		},
	}
}

func (t *Tool) Metadata() types.ToolMetadata {
	// task_id 每次不同，不能进引擎的结果缓存。
	return types.ToolMetadata{ToolType: "builtin", Extra: map[string]interface{}{"no_cache": true}}
}

func (t *Tool) Execute(ctx context.Context, input map[string]interface{}) (interface{}, error) {
	action := strings.ToLower(strings.TrimSpace(strAny(input["action"])))
	if action == "" {
		action = ActionRun
	}
	switch action {
	case ActionRun:
		return t.run(ctx, input)
	case ActionSpawn:
		return t.spawn(input)
	case ActionWait:
		return t.wait(ctx, input)
	case ActionList:
		return t.list()
	case ActionCancel:
		return t.cancel(input)
	default:
		return nil, fmt.Errorf(
			"unknown action %q: expected %s|%s|%s|%s|%s",
			action, ActionRun, ActionSpawn, ActionWait, ActionList, ActionCancel)
	}
}

// run 完全复用底层同步 delegate：返回形态与底层工具一致（通常是结果信封）。
func (t *Tool) run(ctx context.Context, input map[string]interface{}) (interface{}, error) {
	if t.delegate == nil {
		return nil, errors.New("子代理不可用")
	}
	agent := strings.TrimSpace(strAny(input["agent"]))
	task := strings.TrimSpace(strAny(input["task"]))
	if task == "" {
		return nil, errors.New("task is required for action=run")
	}
	if agent == "" {
		agent = "general"
	}
	// 复制一份补默认值，避免改动调用方传入的 map（引擎可能复用参数做缓存键）。
	runInput := make(map[string]interface{}, len(input)+2)
	for key, value := range input {
		runInput[key] = value
	}
	runInput["agent"] = agent
	runInput["task"] = task
	return t.delegate.Execute(ctx, runInput)
}

func (t *Tool) spawn(input map[string]interface{}) (interface{}, error) {
	if t.tasks == nil {
		return nil, errors.New("后台子代理任务表不可用")
	}
	agent := strings.TrimSpace(strAny(input["agent"]))
	task := strings.TrimSpace(strAny(input["task"]))
	taskName := strings.TrimSpace(strAny(input["task_name"]))
	return t.tasks.Spawn(t.sessionID, agent, task, taskName)
}

func (t *Tool) wait(ctx context.Context, input map[string]interface{}) (interface{}, error) {
	if t.tasks == nil {
		return nil, errors.New("后台子代理任务表不可用")
	}
	taskID := strings.TrimSpace(strAny(input["task_id"]))
	if taskID == "" {
		return nil, errors.New("task_id is required for action=wait")
	}
	return t.tasks.Wait(ctx, t.sessionID, taskID, t.WaitTimeout(input["timeout_ms"])), nil
}

func (t *Tool) list() (interface{}, error) {
	if t.tasks == nil {
		return nil, errors.New("后台子代理任务表不可用")
	}
	infos := t.tasks.List(t.sessionID)
	if infos == nil {
		infos = []tasks.TaskInfo{}
	}
	return map[string]interface{}{"tasks": infos}, nil
}

func (t *Tool) cancel(input map[string]interface{}) (interface{}, error) {
	if t.tasks == nil {
		return nil, errors.New("后台子代理任务表不可用")
	}
	taskID := strings.TrimSpace(strAny(input["task_id"]))
	if taskID == "" {
		return nil, errors.New("task_id is required for action=cancel")
	}
	return t.tasks.Cancel(t.sessionID, taskID), nil
}

// WaitTimeout 解析 timeout_ms：默认值/上限来自工具配置。
func (t *Tool) WaitTimeout(raw interface{}) time.Duration {
	return NormalizeWaitTimeout(raw, t.defaultWaitTimeout, t.maxWaitTimeout)
}

// NormalizeWaitTimeout 把模型给的毫秒值钳到 [默认值, 上限]。
func NormalizeWaitTimeout(raw interface{}, defaultTimeout, maxTimeout time.Duration) time.Duration {
	if defaultTimeout <= 0 {
		defaultTimeout = tasks.DefaultWaitTimeout
	}
	if maxTimeout <= 0 {
		maxTimeout = tasks.MaxWaitTimeout
	}
	if defaultTimeout > maxTimeout {
		defaultTimeout = maxTimeout
	}
	var timeout time.Duration
	switch v := raw.(type) {
	case int:
		timeout = time.Duration(v) * time.Millisecond
	case int64:
		timeout = time.Duration(v) * time.Millisecond
	case float64:
		timeout = time.Duration(v) * time.Millisecond
	case json.Number:
		if ms, err := v.Int64(); err == nil {
			timeout = time.Duration(ms) * time.Millisecond
		}
	}
	if timeout <= 0 {
		return defaultTimeout
	}
	if timeout > maxTimeout {
		return maxTimeout
	}
	return timeout
}

func strAny(v interface{}) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}
