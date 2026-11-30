package manager

import (
	"context"
	"errors"

	"github.com/xichan96/cortex/agent/types"
	agentutils "github.com/xichan96/cortex/agent/utils"
	dinoagent "github.com/xichan96/cortex/dino/agent"
)

// DefaultMaxHistoryMessages 子代理历史窗口默认值（与 dino 保持一致）。
const DefaultMaxHistoryMessages = 48

var (
	// ErrNilFactory 宿主没有提供工厂。
	ErrNilFactory = errors.New("subagent factory is nil")
	// ErrMissingCapabilities 工厂没有暴露 GetAgent / GetParentRuleset。
	// 升级底层实现时如果方法改名，这里会显式降级为「子代理不可用」，
	// 而不是静默放宽权限。
	ErrMissingCapabilities = errors.New("subagent factory does not expose subagent capabilities")
	// ErrManagerDisabled 底层 manager 构造失败（例如未启用）。
	ErrManagerDisabled = errors.New("subagent manager disabled")
)

// Factory 是构造只读子代理所需的宿主能力。
//
// 刻意只包含 LLM 与工具注册表：宿主（如 dino factory）通常还实现了更多方法，
// 这里不要求，避免把产品接口带进机制层。
type Factory interface {
	GetLLMProvider() types.LLMProvider
	GetTools() []types.Tool
}

// Capabilities 是 Factory 的扩展能力，用于查询子代理定义与父规则集。
//
// 两步接口（Factory + 运行时断言）保留了 dino.DinoFactory 的现状：其接口
// 本身不声明这两个方法，具体实现才导出。缺失时 New 返回
// ErrMissingCapabilities，子代理整体降级为不可用。
type Capabilities interface {
	GetAgent(name string) (*dinoagent.Info, bool)
	GetParentRuleset() agentutils.PermRuleset
}

// Executor 是一次子代理执行的窄接口，tasks 包据此做并行调度与测试替换。
type Executor interface {
	ExecuteWithSession(ctx context.Context, sessionID, agentName, input string) (*Result, error)
}

// Config 控制只读子代理 manager 的构造。
type Config struct {
	// ReadonlyTools 子代理可见的工具白名单；空值使用 DefaultReadonlyTools。
	ReadonlyTools []string
	// MaxHistoryMessages 子代理历史消息上限；0 使用 DefaultMaxHistoryMessages。
	MaxHistoryMessages int
}

// Manager 是只读子代理的同步执行入口。
//
// 它内部复用 dino 的 SubagentManager，但把父规则集收窄成只读白名单，
// 并通过 SyncTool 提供一个绑定会话的同步 delegate 工具。控制工具
// （spawn/wait/…）不在这里注册，因此子代理不能递归派发。
type Manager struct {
	inner         *dinoagent.SubagentManager
	readonlyTools []string
}

// New 用宿主工厂构造只读子代理 manager。
func New(factory Factory, cfg Config) (*Manager, error) {
	if factory == nil {
		return nil, ErrNilFactory
	}
	caps, ok := factory.(Capabilities)
	if !ok {
		return nil, ErrMissingCapabilities
	}
	readonly := NormalizeReadonlyTools(cfg.ReadonlyTools)
	inner := dinoagent.NewSubagentManager(&dinoagent.SubagentConfig{
		Enabled:            true,
		MaxHistoryMessages: cfg.MaxHistoryMessages,
		// 同步 delegate 不经过 mailbox 与通知器。
		NotifyCompletion:   false,
		WakeOnCompletion:   false,
		DelegateReturnMode: dinoagent.DelegateReturnModeEnvelope,
	}, &readonlyFactory{
		factory:       factory,
		caps:          caps,
		readonlyTools: readonly,
	})
	if inner == nil {
		return nil, ErrManagerDisabled
	}
	return &Manager{inner: inner, readonlyTools: readonly}, nil
}

// readonlyFactory 包装宿主工厂：LLM/工具原样转发，父规则集收窄成只读交集。
type readonlyFactory struct {
	factory       Factory
	caps          Capabilities
	readonlyTools []string
}

func (f *readonlyFactory) GetLLMProvider() types.LLMProvider { return f.factory.GetLLMProvider() }

func (f *readonlyFactory) GetTools() []types.Tool { return f.factory.GetTools() }

func (f *readonlyFactory) GetAgent(name string) (*dinoagent.Info, bool) {
	return f.caps.GetAgent(name)
}

func (f *readonlyFactory) GetParentRuleset() agentutils.PermRuleset {
	return NarrowRuleset(f.caps.GetParentRuleset(), f.readonlyTools)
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

// ExecuteWithSession 执行一次子代理，并把结果转换成包内 Result。
func (m *Manager) ExecuteWithSession(
	ctx context.Context, sessionID, agentName, input string,
) (*Result, error) {
	if m == nil || m.inner == nil {
		return nil, nil
	}
	res, err := m.inner.ExecuteWithSession(ctx, sessionID, agentName, input)
	if err != nil {
		return nil, err
	}
	return fromDinoResult(res), nil
}

// SyncTool 返回绑定会话的同步 delegate 工具（action=run 的底层实现）。
func (m *Manager) SyncTool(sessionID string) types.Tool {
	if m == nil || m.inner == nil {
		return nil
	}
	return dinoagent.NewSubagentTool(m.inner).WithSessionID(sessionID)
}

// Close 释放底层 manager 与子代理缓存。
func (m *Manager) Close() {
	if m == nil || m.inner == nil {
		return
	}
	m.inner.Close()
}

// CloseSession 释放某会话的子代理资源（tracer/取消注册）。
func (m *Manager) CloseSession(sessionID string) {
	if m == nil || m.inner == nil {
		return
	}
	m.inner.CloseSession(sessionID)
}

// fromDinoResult 把 dino 结果折叠成包内 Result。
func fromDinoResult(res *dinoagent.Result) *Result {
	if res == nil {
		return nil
	}
	out := &Result{
		Output:       res.Output,
		Status:       res.Status,
		DurationMS:   res.Duration.Milliseconds(),
		Iterations:   res.Iterations,
		FilesChanged: append([]string(nil), res.FilesChanged...),
		Usage:        res.Usage,
	}
	if res.Error != nil {
		out.Error = types.NormalizeToolError(res.Error, types.ToolErrorMaxLen)
		if out.Status == "" {
			out.Status = StatusError
		}
	} else if out.Status == "" {
		out.Status = StatusCompleted
	}
	return out
}

// compile-time check：readonlyFactory 满足 dino 的 manager 工厂契约。
var _ dinoagent.SubagentManagerFactory = (*readonlyFactory)(nil)
