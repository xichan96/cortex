package tasks

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/xichan96/cortex/agent/subagent/manager"
)

// run 执行一次子代理并把结果写进任务记录。
//
// panic 兜底：子代理引擎是第三方代码，一个任务 panic 不能带走整个进程；
// 折成 error 结果并照常关闭 done，避免 Wait 一直阻塞到超时。
func (m *Manager) run(ctx context.Context, cancel context.CancelFunc, t *taskRecord) {
	defer cancel()
	var (
		result *manager.Result
		err    error
	)
	func() {
		defer func() {
			if r := recover(); r != nil {
				result = nil
				err = fmt.Errorf("子代理执行 panic: %v", r)
			}
		}()
		result, err = m.executor.ExecuteWithSession(ctx, t.SessionID, t.Agent, t.Task)
	}()

	env := manager.EnvelopeFromResult(t.Agent, result, err)
	env.TaskID = t.ID
	env.AgentPath = manager.AgentPath(t.Agent)
	env.ParentPath = manager.RootAgentPath
	// ctx 层面的取消/超时比引擎内部错误更可信：任务被 CancelSession 或
	// watchdog 掐掉时，统一折成 cancelled / timeout。
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		env.Status = manager.StatusTimeout
		if env.Error == "" {
			env.Error = fmt.Sprintf("子代理超过 %s 未完成", m.taskTimeout)
		}
	case errors.Is(ctx.Err(), context.Canceled):
		env.Status = manager.StatusCancelled
		if env.Error == "" {
			env.Error = "子代理被取消"
		}
	}

	m.mu.Lock()
	t.finishedAt = time.Now()
	t.status = env.Status
	t.result = env
	m.mu.Unlock()

	close(t.done)
	// 归还派发时占用的信号量。用它自己的引用：会话关闭并重建后
	// m.sessions[sessionID] 已是新的信号量，不能拿来还旧的。
	<-t.sem
}

// CancelSession 取消某会话的全部在途任务，但保留任务记录：
// 父轮次停止后，下一轮仍可 Wait 到 cancelled 信封。
func (m *Manager) CancelSession(sessionID string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	var cancels []context.CancelFunc
	if s := m.sessions[sessionID]; s != nil {
		for _, t := range s.tasks {
			select {
			case <-t.done:
			default:
				if t.cancel != nil {
					cancels = append(cancels, t.cancel)
				}
			}
		}
	}
	m.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
}

// CloseSession 会话关闭/删除：取消全部任务并丢弃任务表。
func (m *Manager) CloseSession(sessionID string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	s := m.sessions[sessionID]
	delete(m.sessions, sessionID)
	var cancels []context.CancelFunc
	if s != nil {
		s.closed = true
		for _, t := range s.tasks {
			if t.cancel != nil {
				cancels = append(cancels, t.cancel)
			}
		}
	}
	m.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
}

// CloseAll 运行时停止：取消并丢弃所有会话的任务。
func (m *Manager) CloseAll() {
	if m == nil {
		return
	}
	m.mu.Lock()
	sessions := m.sessions
	m.sessions = make(map[string]*sessionTasks)
	var cancels []context.CancelFunc
	for _, s := range sessions {
		s.closed = true
		for _, t := range s.tasks {
			if t.cancel != nil {
				cancels = append(cancels, t.cancel)
			}
		}
	}
	m.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
}
