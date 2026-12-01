package manager

import (
	"context"
	"errors"

	"github.com/xichan96/cortex/agent/types"
)

// DefaultMaxHistoryMessages 子代理历史窗口默认值（与 session 保持一致）。
const DefaultMaxHistoryMessages = 48

var (
	// ErrNilBackend 调用方没有提供子代理执行后端。
	ErrNilBackend = errors.New("subagent backend is nil")
	// ErrManagerDisabled 底层 manager 构造失败（例如未启用）。
	ErrManagerDisabled = errors.New("subagent manager disabled")
)

// Backend 是 L2 对子代理执行引擎的窄视图。
//
// L3（session/agent）负责用具体的 SubagentManager 实现它并把结果转换成
// 包内 Result；L2 只做只读白名单、同步工具与控制工具的组合，因此不再
// import session/agent。测试可以直接替换成内存实现。
type Backend interface {
	// ExecuteWithSession 执行一次子代理。sessionID 为空表示无会话上下文。
	ExecuteWithSession(ctx context.Context, sessionID, agentName, input string) (*Result, error)
	// SyncTool 返回绑定会话的同步 delegate 工具。
	SyncTool(sessionID string) types.Tool
	// Close 释放后端资源。
	Close()
	// CloseSession 释放某会话的子代理资源。
	CloseSession(sessionID string)
}

// Executor 是一次子代理执行的窄接口，tasks 包据此做并行调度与测试替换。
type Executor interface {
	ExecuteWithSession(ctx context.Context, sessionID, agentName, input string) (*Result, error)
}

// Config 控制只读子代理 manager 的构造。
type Config struct {
	// ReadonlyTools 子代理可见的工具白名单；空值使用 DefaultReadonlyTools。
	// 仅用于 L2 侧的展示/策略快照；执行后端应使用同一份白名单构造。
	ReadonlyTools []string
}

// Manager 是只读子代理的同步执行入口。
//
// 它把父规则集收窄成只读白名单，并通过 SyncTool 提供一个绑定会话的同步
// delegate 工具；具体执行由宿主注入的 Backend 完成。控制工具
// （spawn/wait/…）不在这里注册，因此子代理不能递归派发。
type Manager struct {
	backend       Backend
	readonlyTools []string
}

// New 用宿主注入的后端构造只读子代理 manager。
func New(backend Backend, cfg Config) (*Manager, error) {
	if backend == nil {
		return nil, ErrNilBackend
	}
	return &Manager{
		backend:       backend,
		readonlyTools: NormalizeReadonlyTools(cfg.ReadonlyTools),
	}, nil
}

// ReadonlyTools 返回当前白名单副本。
func (m *Manager) ReadonlyTools() []string {
	if m == nil {
		return nil
	}
	return append([]string(nil), m.readonlyTools...)
}

// Execute 无会话执行一次子代理（不注入 session tracer）。
func (m *Manager) Execute(ctx context.Context, agentName, input string) (*Result, error) {
	return m.ExecuteWithSession(ctx, "", agentName, input)
}

// ExecuteWithSession 执行一次子代理。
func (m *Manager) ExecuteWithSession(
	ctx context.Context, sessionID, agentName, input string,
) (*Result, error) {
	if m == nil || m.backend == nil {
		return nil, nil
	}
	return m.backend.ExecuteWithSession(ctx, sessionID, agentName, input)
}

// SyncTool 返回绑定会话的同步 delegate 工具（action=run 的底层实现）。
func (m *Manager) SyncTool(sessionID string) types.Tool {
	if m == nil || m.backend == nil {
		return nil
	}
	return m.backend.SyncTool(sessionID)
}

// Close 释放底层后端与子代理缓存。
func (m *Manager) Close() {
	if m == nil || m.backend == nil {
		return
	}
	m.backend.Close()
}

// CloseSession 释放某会话的子代理资源（tracer/取消注册）。
func (m *Manager) CloseSession(sessionID string) {
	if m == nil || m.backend == nil {
		return
	}
	m.backend.CloseSession(sessionID)
}
