package agent

import (
	"context"

	"github.com/xichan96/cortex/agent/subagent/manager"
	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/session/permission"
)

// NewReadonlyBackend builds the L3 implementation of manager.Backend on top of
// SubagentManager. It narrows the parent ruleset to the read-only tool
// whitelist so a subagent can never be more privileged than its parent.
//
// agent/subagent stays protocol- and session-free: hosts inject the returned
// backend into subagent.Config.Backend.
func NewReadonlyBackend(
	factory SubagentManagerFactory, readonlyTools []string, maxHistoryMessages int,
) (manager.Backend, error) {
	if factory == nil {
		return nil, manager.ErrNilBackend
	}
	readonly := manager.NormalizeReadonlyTools(readonlyTools)
	inner := NewSubagentManager(&SubagentConfig{
		Enabled:            true,
		MaxHistoryMessages: maxHistoryMessages,
		// 同步 delegate 不经过 mailbox 与通知器。
		NotifyCompletion:   false,
		WakeOnCompletion:   false,
		DelegateReturnMode: DelegateReturnModeEnvelope,
	}, &readonlyFactory{
		factory:       factory,
		readonlyTools: readonly,
	})
	if inner == nil {
		return nil, manager.ErrManagerDisabled
	}
	return &readonlyBackend{inner: inner}, nil
}

// readonlyFactory 包装宿主工厂：LLM/工具/子代理定义原样转发，父规则集收窄成
// 只读交集。
type readonlyFactory struct {
	factory       SubagentManagerFactory
	readonlyTools []string
}

func (f *readonlyFactory) GetLLMProvider() types.LLMProvider { return f.factory.GetLLMProvider() }

func (f *readonlyFactory) GetTools() []types.Tool { return f.factory.GetTools() }

func (f *readonlyFactory) GetAgent(name string) (*Info, bool) { return f.factory.GetAgent(name) }

func (f *readonlyFactory) GetParentRuleset() permission.Ruleset {
	return manager.NarrowRuleset(f.factory.GetParentRuleset(), f.readonlyTools)
}

// readonlyBackend adapts *SubagentManager to manager.Backend, converting session
// results into the neutral manager.Result.
type readonlyBackend struct {
	inner *SubagentManager
}

func (b *readonlyBackend) ExecuteWithSession(
	ctx context.Context, sessionID, agentName, input string,
) (*manager.Result, error) {
	if b == nil || b.inner == nil {
		return nil, nil
	}
	res, err := b.inner.ExecuteWithSession(ctx, sessionID, agentName, input)
	if err != nil {
		return nil, err
	}
	return managerResultFromSession(res), nil
}

func (b *readonlyBackend) SyncTool(sessionID string) types.Tool {
	if b == nil || b.inner == nil {
		return nil
	}
	return NewSubagentTool(b.inner).WithSessionID(sessionID)
}

func (b *readonlyBackend) Close() {
	if b == nil || b.inner == nil {
		return
	}
	b.inner.Close()
}

func (b *readonlyBackend) CloseSession(sessionID string) {
	if b == nil || b.inner == nil {
		return
	}
	b.inner.CloseSession(sessionID)
}

// managerResultFromSession 把 session 结果折叠成中性 Result。
func managerResultFromSession(res *Result) *manager.Result {
	if res == nil {
		return nil
	}
	out := &manager.Result{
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
			out.Status = manager.StatusError
		}
	} else if out.Status == "" {
		out.Status = manager.StatusCompleted
	}
	return out
}

// compile-time checks.
var (
	_ SubagentManagerFactory = (*readonlyFactory)(nil)
	_ manager.Backend        = (*readonlyBackend)(nil)
)
