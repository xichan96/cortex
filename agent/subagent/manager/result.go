package manager

import (
	"time"

	"github.com/xichan96/cortex/agent/types"
)

// RootAgentPath is the single-level subagent delegation path. It matches the
// shape used by session/agent while keeping this layer independent of session.
const RootAgentPath = "/root"

// RootAgent 返回根代理路径。
func RootAgent() string { return RootAgentPath }

// AgentPath 返回某个子代理在委派树中的路径（/root/<agent>）。
func AgentPath(agent string) string { return RootAgentPath + "/" + agent }

// 信封终态。与 session/agent.DelegateResult.Status 对齐。
const (
	StatusCompleted = "completed"
	StatusError     = "error"
	StatusTimeout   = "timeout"
	StatusCancelled = "cancelled"
)

// Result 是一次子代理执行的精简结果，屏蔽底层 manager 的具体类型。
//
// Error 已被归一化/截断（types.ToolErrorMaxLen），可以直接进入信封与日志。
type Result struct {
	Output       string
	Error        string
	Status       string
	DurationMS   int64
	Iterations   int
	FilesChanged []string
	Usage        types.Usage
}

// Envelope 是 delegate_to_agent 的结构化返回信封。
//
// 字段与 session/agent.DelegateResult 的 JSON 形态一致，便于宿主平滑替换。
type Envelope struct {
	Agent        string      `json:"agent"`
	TaskID       string      `json:"task_id"`
	Status       string      `json:"status"`
	Output       string      `json:"output,omitempty"`
	FilesChanged []string    `json:"files_changed,omitempty"`
	Error        string      `json:"error,omitempty"`
	DurationMS   int64       `json:"duration_ms"`
	Iterations   int         `json:"iterations"`
	Usage        types.Usage `json:"usage"`
	TimestampMS  int64       `json:"timestamp_ms"`
	AgentPath    string      `json:"agent_path,omitempty"`
	ParentPath   string      `json:"parent_path,omitempty"`
}

// EnvelopeFromResult 把执行结果折叠进信封。
//
// err 非 nil 时返回 Status=error 的错误态信封（错误折叠进信封，模型可见），
// 与 session 的 DelegateResultFromResult 语义一致。
func EnvelopeFromResult(agentName string, result *Result, err error) *Envelope {
	if err != nil {
		return &Envelope{
			Agent:       agentName,
			Status:      StatusError,
			Error:       types.NormalizeToolError(err, types.ToolErrorMaxLen),
			TimestampMS: time.Now().UnixMilli(),
		}
	}
	if result == nil {
		return &Envelope{
			Agent:       agentName,
			Status:      StatusCompleted,
			TimestampMS: time.Now().UnixMilli(),
		}
	}
	status := result.Status
	if status == "" {
		if result.Error != "" {
			status = StatusError
		} else {
			status = StatusCompleted
		}
	}
	return &Envelope{
		Agent:        agentName,
		Status:       status,
		Output:       result.Output,
		FilesChanged: append([]string(nil), result.FilesChanged...),
		Error:        result.Error,
		DurationMS:   result.DurationMS,
		Iterations:   result.Iterations,
		Usage:        result.Usage,
		TimestampMS:  time.Now().UnixMilli(),
	}
}
