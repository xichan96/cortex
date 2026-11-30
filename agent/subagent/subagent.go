// Package subagent 组合只读子代理的 manager、并行任务表与控制工具。
//
// 典型用法：
//
//	sa, err := subagent.New(subagent.Config{
//	    Factory:                    hostFactory, // 需额外实现 manager.Capabilities
//	    ReadonlyTools:              []string{"Read", "Grep"},
//	    MaxConcurrentPerSession:    3,
//	    SessionContext:             runtime.ContextForSession,
//	})
//	if err != nil { /* 降级：不注册子代理工具 */ }
//	tools = append(tools, sa.Tool(sessionID))
//
// 子代理只拿到「只读白名单 ∩ 父规则集」；控制工具不进子代理工具表，
// 因此子代理不能递归派发。spawn 的任务挂在会话级 ctx 上，父轮次结束
// 不取消任务，只有 CancelSession/CloseSession/CloseAll 才会统一取消。
package subagent

import (
	"context"
	"time"

	"github.com/xichan96/cortex/agent/subagent/manager"
	"github.com/xichan96/cortex/agent/subagent/tasks"
	"github.com/xichan96/cortex/agent/subagent/tool"
	"github.com/xichan96/cortex/agent/types"
	dinotools "github.com/xichan96/cortex/dino/tools"
)

// Config 组装只读子代理所需的宿主能力与策略。
type Config struct {
	// Factory 宿主工厂；必须额外实现 manager.Capabilities
	// （GetAgent + GetParentRuleset），否则 New 返回 ErrMissingCapabilities。
	Factory manager.Factory
	// ReadonlyTools 子代理可见的工具白名单；空值使用 manager.DefaultReadonlyTools。
	ReadonlyTools []string
	// MaxHistoryMessages 子代理历史窗口；0 使用 manager.DefaultMaxHistoryMessages。
	MaxHistoryMessages int
	// MaxConcurrentPerSession 每会话并行上限；0 使用 tasks.DefaultMaxConcurrentPerSession。
	MaxConcurrentPerSession int
	// TaskTimeout 单任务墙钟上限；0 使用 tasks.DefaultTaskTimeout。
	TaskTimeout time.Duration
	// SessionContext 返回会话级 ctx；nil 时使用 context.Background。
	SessionContext func(sessionID string) context.Context
	// ToolName 控制工具名；空值使用 tool.DefaultName。
	ToolName string
	// ExtraHint 追加到控制工具描述末尾的宿主提示。
	ExtraHint string
}

// Subagent 是只读子代理的 facade。
type Subagent struct {
	mgr           *manager.Manager
	tasks         *tasks.Manager
	readonlyTools []string
	toolName      string
	extraHint     string
}

// New 构造只读子代理 facade。构造失败时调用方应降级为「没有子代理工具」，
// 不影响父会话。
func New(cfg Config) (*Subagent, error) {
	mgr, err := manager.New(cfg.Factory, manager.Config{
		ReadonlyTools:      cfg.ReadonlyTools,
		MaxHistoryMessages: cfg.MaxHistoryMessages,
	})
	if err != nil {
		return nil, err
	}
	return &Subagent{
		mgr: mgr,
		tasks: tasks.New(tasks.Config{
			Executor:       mgr,
			MaxPerSession:  cfg.MaxConcurrentPerSession,
			TaskTimeout:    cfg.TaskTimeout,
			SessionContext: cfg.SessionContext,
		}),
		readonlyTools: mgr.ReadonlyTools(),
		toolName:      cfg.ToolName,
		extraHint:     cfg.ExtraHint,
	}, nil
}

// Manager 返回底层的只读 manager。
func (s *Subagent) Manager() *manager.Manager {
	if s == nil {
		return nil
	}
	return s.mgr
}

// Tasks 返回并行任务表。
func (s *Subagent) Tasks() *tasks.Manager {
	if s == nil {
		return nil
	}
	return s.tasks
}

// Tool 构造绑定会话的控制工具，并套上 result limiter / nonFatal：
// 子代理输出可能很大，超限要变成模型可恢复的观察，而不是让整轮失败。
func (s *Subagent) Tool(sessionID string) types.Tool {
	if s == nil || s.mgr == nil {
		return nil
	}
	raw := tool.New(tool.Config{
		ToolName:      s.toolName,
		SyncTool:      s.mgr.SyncTool(sessionID),
		Tasks:         s.tasks,
		SessionID:     sessionID,
		ReadonlyTools: s.readonlyTools,
		ExtraHint:     s.extraHint,
	})
	return dinotools.WrapNonFatalTool(dinotools.WrapToolResultLimiter(raw, 0, 0))
}

// CancelSession 父轮次停止：取消该会话所有在途子代理，保留任务记录。
func (s *Subagent) CancelSession(sessionID string) {
	if s == nil || s.tasks == nil {
		return
	}
	s.tasks.CancelSession(sessionID)
}

// CloseSession 会话关闭/删除：取消并丢弃该会话的子代理状态。
func (s *Subagent) CloseSession(sessionID string) {
	if s == nil {
		return
	}
	if s.tasks != nil {
		s.tasks.CloseSession(sessionID)
	}
	if s.mgr != nil {
		s.mgr.CloseSession(sessionID)
	}
}

// ListTasks 返回某会话的子代理任务快照。
func (s *Subagent) ListTasks(sessionID string) []tasks.TaskInfo {
	if s == nil || s.tasks == nil {
		return nil
	}
	return s.tasks.List(sessionID)
}

// TaskCount 返回当前保留的子代理任务数（诊断用）。
func (s *Subagent) TaskCount() int {
	if s == nil || s.tasks == nil {
		return 0
	}
	return s.tasks.Count()
}

// Close 运行时停止：取消全部任务并释放 manager。
func (s *Subagent) Close() {
	if s == nil {
		return
	}
	if s.tasks != nil {
		s.tasks.CloseAll()
	}
	if s.mgr != nil {
		s.mgr.Close()
	}
}
