// Package tasks 维护并行只读子代理的任务表（spawn/wait/list/cancel）。
//
// 与底层同步委派不同，后台任务使用**会话级 ctx**（由 SessionContext 提供），
// 而不是单次工具调用的 ctx：引擎在工具返回时就会取消工具 ctx，若任务绑定
// 它，子代理会在工具返回的那一刻被取消。任务本身由 CancelSession /
// CloseSession / CloseAll 统一取消。
package tasks

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/xichan96/cortex/agent/subagent/manager"
)

const (
	// DefaultMaxConcurrentPerSession 每会话同时运行的子代理上限。
	DefaultMaxConcurrentPerSession = 3
	// DefaultTaskTimeout 单个子代理任务的墙钟上限（对齐 session spawn watchdog）。
	DefaultTaskTimeout = 3 * time.Minute
	// DefaultWaitTimeout action=wait 默认阻塞时长。
	DefaultWaitTimeout = 30 * time.Second
	// MaxWaitTimeout 模型通过 timeout_ms 请求的上限。
	MaxWaitTimeout = 150 * time.Second
)

// 任务状态。与信封状态对齐，另加 running（任务记录用）。
const (
	StatusRunning   = "running"
	StatusCompleted = manager.StatusCompleted
	StatusFailed    = manager.StatusError
	StatusTimeout   = manager.StatusTimeout
	StatusCancelled = manager.StatusCancelled
)

// Config 控制任务表行为。
type Config struct {
	// Executor 执行一次子代理；必填。
	Executor manager.Executor
	// MaxPerSession 每会话并发上限；<=0 使用 DefaultMaxConcurrentPerSession。
	MaxPerSession int
	// TaskTimeout 单任务墙钟上限；<=0 使用 DefaultTaskTimeout。
	TaskTimeout time.Duration
	// DefaultWaitTimeout / MaxWaitTimeout 控制 Wait 的默认值与上限。
	DefaultWaitTimeout time.Duration
	MaxWaitTimeout     time.Duration
	// SessionContext 返回会话级 baseCtx（生命周期 = 运行时/会话）。
	// 返回 nil 时退化为 context.Background。
	SessionContext func(sessionID string) context.Context
}

// Count 返回当前保留的任务记录总数（诊断用）。
func (m *Manager) Count() int {
	if m == nil {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	total := 0
	for _, s := range m.sessions {
		total += len(s.tasks)
	}
	return total
}

// Manager 每会话一个信号量 + task_id 索引。
type Manager struct {
	executor           manager.Executor
	maxPerSession      int
	taskTimeout        time.Duration
	defaultWaitTimeout time.Duration
	maxWaitTimeout     time.Duration
	sessionCtx         func(sessionID string) context.Context

	mu       sync.Mutex
	sessions map[string]*sessionTasks
}

// sessionTasks 单会话的任务表与并发信号量。
type sessionTasks struct {
	sem    chan struct{}
	tasks  map[string]*taskRecord
	closed bool
}

// task 是一条后台子代理任务记录。
type taskRecord struct {
	ID        string
	SessionID string
	Agent     string
	TaskName  string
	Task      string

	startedAt time.Time
	// done 在结果写入后关闭；Wait / 查询都以它为完成信号。
	done chan struct{}
	// sem 派发时占用的会话信号量，任务结束时归还。
	sem chan struct{}

	// 以下字段只在 done 关闭后读取，或持 Manager.mu 写状态时读。
	finishedAt time.Time
	status     string
	result     *manager.Envelope

	cancel context.CancelFunc
}

// TaskInfo 查询接口用的任务视图（不含任务正文与完整输出）。
type TaskInfo struct {
	TaskID     string   `json:"task_id"`
	Agent      string   `json:"agent"`
	TaskName   string   `json:"task_name,omitempty"`
	Status     string   `json:"status"`
	StartedAt  int64    `json:"started_at"`
	FinishedAt int64    `json:"finished_at,omitempty"`
	DurationMS int64    `json:"duration_ms,omitempty"`
	Error      string   `json:"error,omitempty"`
	Files      []string `json:"files_changed,omitempty"`
}

// New 构造任务表；缺省值按包内常量补齐。
func New(cfg Config) *Manager {
	maxPerSession := cfg.MaxPerSession
	if maxPerSession <= 0 {
		maxPerSession = DefaultMaxConcurrentPerSession
	}
	taskTimeout := cfg.TaskTimeout
	if taskTimeout <= 0 {
		taskTimeout = DefaultTaskTimeout
	}
	defaultWait := cfg.DefaultWaitTimeout
	if defaultWait <= 0 {
		defaultWait = DefaultWaitTimeout
	}
	maxWait := cfg.MaxWaitTimeout
	if maxWait <= 0 {
		maxWait = MaxWaitTimeout
	}
	if defaultWait > maxWait {
		defaultWait = maxWait
	}
	return &Manager{
		executor:           cfg.Executor,
		maxPerSession:      maxPerSession,
		taskTimeout:        taskTimeout,
		defaultWaitTimeout: defaultWait,
		maxWaitTimeout:     maxWait,
		sessionCtx:         cfg.SessionContext,
		sessions:           make(map[string]*sessionTasks),
	}
}

// MaxPerSession 返回每会话并发上限。
func (m *Manager) MaxPerSession() int {
	if m == nil {
		return DefaultMaxConcurrentPerSession
	}
	return m.maxPerSession
}

// DefaultWaitTimeout 返回 Wait 的默认阻塞时长。
func (m *Manager) DefaultWaitTimeout() time.Duration {
	if m == nil {
		return DefaultWaitTimeout
	}
	return m.defaultWaitTimeout
}

// MaxWaitTimeout 返回 Wait 允许的最长阻塞时长。
func (m *Manager) MaxWaitTimeout() time.Duration {
	if m == nil {
		return MaxWaitTimeout
	}
	return m.maxWaitTimeout
}

// sessionLocked 取或建会话任务表。调用方必须持 m.mu。
func (m *Manager) sessionLocked(sessionID string) *sessionTasks {
	s := m.sessions[sessionID]
	if s == nil {
		s = &sessionTasks{
			sem:   make(chan struct{}, m.maxPerSession),
			tasks: make(map[string]*taskRecord),
		}
		m.sessions[sessionID] = s
	}
	return s
}

// Spawn 后台启动一个只读子代理，立即返回 task_id。
func (m *Manager) Spawn(sessionID, agent, task, taskName string) (map[string]interface{}, error) {
	if m == nil || m.executor == nil {
		return nil, errors.New("子代理不可用")
	}
	if sessionID == "" {
		return nil, errors.New("缺少会话标识，无法派发子代理")
	}
	if task == "" {
		return nil, errors.New("task is required")
	}
	if agent == "" {
		agent = "general"
	}

	m.mu.Lock()
	s := m.sessionLocked(sessionID)
	if s.closed {
		m.mu.Unlock()
		return nil, errors.New("会话已关闭，无法派发子代理")
	}
	select {
	case s.sem <- struct{}{}:
	default:
		m.mu.Unlock()
		return nil, fmt.Errorf(
			"本会话已有 %d 个并行子代理在运行；先用 delegate_to_agent(action=wait) 取回一个结果再派发",
			m.maxPerSession)
	}

	taskID, err := newTaskID()
	if err != nil {
		<-s.sem
		m.mu.Unlock()
		return nil, err
	}

	base := context.Background()
	if m.sessionCtx != nil {
		if ctx := m.sessionCtx(sessionID); ctx != nil {
			base = ctx
		}
	}
	taskCtx, cancel := context.WithTimeout(base, m.taskTimeout)
	t := &taskRecord{
		ID:        taskID,
		SessionID: sessionID,
		Agent:     agent,
		TaskName:  taskName,
		Task:      task,
		startedAt: time.Now(),
		status:    StatusRunning,
		done:      make(chan struct{}),
		sem:       s.sem,
		cancel:    cancel,
	}
	s.tasks[taskID] = t
	m.mu.Unlock()

	go m.run(taskCtx, cancel, t)

	return map[string]interface{}{
		"task_id":               taskID,
		"agent":                 agent,
		"task_name":             taskName,
		"status":                "spawned",
		"max_concurrent_spawns": m.maxPerSession,
	}, nil
}

// Wait 阻塞等待任务完成，返回结构化结果。
func (m *Manager) Wait(
	ctx context.Context, sessionID, taskID string, timeout time.Duration,
) map[string]interface{} {
	if m == nil {
		return unknownTaskResult(taskID)
	}
	if taskID == "" {
		return map[string]interface{}{
			"task_id": "", "completed": false, "timed_out": false,
			"status": "unknown", "message": "task_id is required",
		}
	}
	if timeout <= 0 {
		timeout = m.defaultWaitTimeout
	}
	if timeout > m.maxWaitTimeout {
		timeout = m.maxWaitTimeout
	}

	m.mu.Lock()
	var t *taskRecord
	if s := m.sessions[sessionID]; s != nil {
		t = s.tasks[taskID]
	}
	m.mu.Unlock()
	if t == nil {
		return unknownTaskResult(taskID)
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-t.done:
		return taskResult(t)
	case <-ctx.Done():
		// 父轮次被停止：wait 随轮次取消；任务由 CancelSession 统一取消。
		return map[string]interface{}{
			"task_id": taskID, "completed": false, "timed_out": true,
			"status": "cancelled", "message": "wait 随父轮次取消",
		}
	case <-timer.C:
		return map[string]interface{}{
			"task_id": taskID, "completed": false, "timed_out": true,
			"status": "running",
			"message": fmt.Sprintf(
				"等待 %dms 未完成；子代理仍在后台运行，稍后再调用 delegate_to_agent(action=wait)",
				timeout.Milliseconds()),
		}
	}
}

// Cancel 请求取消某会话的一个任务。
//
//   - 不存在的 task_id 返回 unknown（不暴露其它会话的存在性）；
//   - 已完成的任务直接返回终态结果（取消幂等）；
//   - 仍在运行的任务调用 task.cancel()，返回 cancel_requested；run goroutine
//     收尾时按 ctx.Err() 折成 cancelled，之后的 Wait 能取到终态。
func (m *Manager) Cancel(sessionID, taskID string) map[string]interface{} {
	if m == nil {
		return unknownTaskResult(taskID)
	}
	if taskID == "" {
		return map[string]interface{}{
			"task_id": "", "completed": false, "timed_out": false,
			"status": "unknown", "message": "task_id is required",
		}
	}

	m.mu.Lock()
	var t *taskRecord
	if s := m.sessions[sessionID]; s != nil {
		t = s.tasks[taskID]
	}
	m.mu.Unlock()
	if t == nil {
		return unknownTaskResult(taskID)
	}

	select {
	case <-t.done:
		return taskResult(t)
	default:
	}
	if t.cancel != nil {
		t.cancel()
	}
	// 任务可能在检查与 cancel() 之间刚好收尾：再查一次，拿到真实终态。
	select {
	case <-t.done:
		return taskResult(t)
	default:
	}
	return map[string]interface{}{
		"task_id": taskID, "completed": false, "timed_out": false,
		"status":  "cancel_requested",
		"message": "已请求取消；任务收尾后会变成 cancelled，可用 delegate_to_agent(action=wait) 取回终态",
	}
}

// List 返回某会话的全部子代理任务（按开始时间升序）。
func (m *Manager) List(sessionID string) []TaskInfo {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.sessions[sessionID]
	if s == nil {
		return nil
	}
	out := make([]TaskInfo, 0, len(s.tasks))
	for _, t := range s.tasks {
		info := TaskInfo{
			TaskID:    t.ID,
			Agent:     t.Agent,
			TaskName:  t.TaskName,
			Status:    t.status,
			StartedAt: t.startedAt.UnixMilli(),
		}
		select {
		case <-t.done:
			info.FinishedAt = t.finishedAt.UnixMilli()
			if t.result != nil {
				info.DurationMS = t.result.DurationMS
				info.Error = t.result.Error
				info.Files = append([]string(nil), t.result.FilesChanged...)
			}
			if info.Status == "" {
				info.Status = t.status
			}
		default:
		}
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].StartedAt < out[j].StartedAt })
	return out
}

func newTaskID() (string, error) {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", fmt.Errorf("生成 task_id 失败: %w", err)
	}
	return "sub_" + hex.EncodeToString(buf[:]), nil
}

func unknownTaskResult(taskID string) map[string]interface{} {
	return map[string]interface{}{
		"task_id": taskID, "completed": false, "timed_out": false,
		"status":  "unknown",
		"message": "未知的 task_id：它属于其它会话、已随会话关闭被清理，或从未派发",
	}
}

// taskResult 把完成的任务折成模型/前端都可直接消费的结构化 JSON。
func taskResult(t *taskRecord) map[string]interface{} {
	env := t.result
	if env == nil {
		return map[string]interface{}{
			"task_id": t.ID, "completed": true, "timed_out": false,
			"status": t.status, "error": "子代理没有返回结果",
		}
	}
	out := map[string]interface{}{
		"task_id":     t.ID,
		"agent":       env.Agent,
		"completed":   env.Status == manager.StatusCompleted,
		"timed_out":   false,
		"status":      env.Status,
		"output":      env.Output,
		"duration_ms": env.DurationMS,
		"iterations":  env.Iterations,
	}
	if env.Error != "" {
		out["error"] = env.Error
	}
	if len(env.FilesChanged) > 0 {
		out["files_changed"] = env.FilesChanged
	}
	if env.Usage.TotalTokens > 0 || env.Usage.PromptTokens > 0 || env.Usage.CompletionTokens > 0 {
		out["usage"] = env.Usage
	}
	return out
}
