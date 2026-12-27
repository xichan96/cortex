package session

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/xichan96/cortex/agent/engine"
	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/pkg/shell"
	"github.com/xichan96/cortex/session/chatstore"

	agentutils "github.com/xichan96/cortex/agent/utils"
	sessionQueue "github.com/xichan96/cortex/session/queue"
)

// Budget is the per-session execution budget consulted before each turn.
type Budget interface {
	CanExecute(sessionID string) bool
}

// Config holds per-session buffering, queueing, planning, and question
// options. Obtain a populated value from DefaultConfig or the factory.
type Config struct {
	InputBufferSize    int
	OutputBufferSize   int
	EnableQueue        bool
	QueueSize          int
	MaxPending         int
	PlannerEnabled     bool
	PlannerPrompt      string
	PlannerAutoApprove bool
	// UserID 显式归属的 user；空 = 未显式指定（回退配置 DefaultUserID，再回退 "default"）。
	// P3.2 user 全局合并：归属在 session 创建时固化（INSERT OR IGNORE），不动态变更。
	UserID string
	// ExtraSystemPrompt 会话级系统提示词，**追加**在工厂级 SystemPrompt 之后。
	// 空 = 只用工厂级。用于「同一个 agent 在不同会话里承担不同角色」。
	ExtraSystemPrompt string
	// QuestionBlocking 打开 question 工具的同轮阻塞模式：工具在 turn 内 emit
	// 一次 EventTypeQuestion（QuestionPending=true）并等待答案，答案作为 tool
	// result 返回，模型继续本轮。false（默认）保持旧行为：工具返回哨兵、
	// 本轮结束，答案通过 AnswerQuestion 作为新输入开启下一轮。
	QuestionBlocking bool
	// QuestionTimeout 是同轮阻塞的等待上限。<=0 表示只受 turn ctx（工具超时 /
	// 用户取消）约束。超时返回 question.ErrQuestionTimeout，不会永久卡住。
	QuestionTimeout time.Duration
}

// DefaultConfig returns the default session configuration.
func DefaultConfig() *Config {
	return &Config{
		InputBufferSize:    64,
		OutputBufferSize:   10,
		EnableQueue:        false,
		QueueSize:          100,
		MaxPending:         10,
		PlannerEnabled:     false,
		PlannerPrompt:      "Think silently about the steps needed. First explain your plan, then proceed.",
		PlannerAutoApprove: false,
	}
}

// Option mutates a Config during session construction.
type Option func(*Config)

// WithInputBufferSize sets the capacity of the session input channel.
func WithInputBufferSize(size int) Option {
	return func(c *Config) {
		c.InputBufferSize = size
	}
}

// WithOutputBufferSize sets the capacity of the session output channel.
func WithOutputBufferSize(size int) Option {
	return func(c *Config) {
		c.OutputBufferSize = size
	}
}

// WithExtraSystemPrompt 给本会话追加系统提示词（工厂级 SystemPrompt 之后）。
// 追加而非替换：工厂级提示词承载工具选择、行为准则等全局约束，替换掉会让
// 模型立刻偏离既定行为。
func WithExtraSystemPrompt(prompt string) Option {
	return func(c *Config) {
		c.ExtraSystemPrompt = prompt
	}
}

// WithQueueEnabled turns on the turn queue with the given size and pending
// limit.
func WithQueueEnabled(maxSize, maxPending int) Option {
	return func(c *Config) {
		c.EnableQueue = true
		c.QueueSize = maxSize
		c.MaxPending = maxPending
	}
}

// WithPlannerEnabled configures the planner prompt and whether plans run
// without explicit host approval.
func WithPlannerEnabled(enabled bool, prompt string, autoApprove bool) Option {
	return func(c *Config) {
		c.PlannerEnabled = enabled
		c.PlannerPrompt = prompt
		c.PlannerAutoApprove = autoApprove
	}
}

// WithUserID 显式归属一个 session 到 userID（多租户隔离用）。
// 未传时由 factory 回退配置 DefaultUserID / 常量 "default"。
func WithUserID(userID string) Option {
	return func(c *Config) {
		c.UserID = userID
	}
}

// WithQuestionBlocking enables same-turn blocking for the question tool: the
// tool waits for the user's answer and returns it as its tool result. timeout
// bounds the wait; <=0 relies on the turn/tool context.
func WithQuestionBlocking(enabled bool, timeout time.Duration) Option {
	return func(c *Config) {
		c.QuestionBlocking = enabled
		c.QuestionTimeout = timeout
	}
}

// Factory is the slice of factory state a session needs for loop and
// token accounting.
type Factory interface {
	RecordLoop(sessionID string, action agentutils.LoopDetectAction)
	RecordTokens(ctx context.Context, sessionID string, tokens int)
	Detect(ctx context.Context, sessionID string, action agentutils.LoopDetectAction) *agentutils.LoopDetectResult
}

// Session wires an agent engine to an input/output event loop. Create one
// through the factory or NewSession; call Close when finished.
type Session struct {
	id      string
	input   chan interface{}
	output  chan *Event
	ctx     context.Context
	cancel  context.CancelFunc
	agent   *engine.AgentEngine
	factory Factory
	mu      sync.RWMutex
	running bool
	queue   sessionQueue.Interface
	wg      sync.WaitGroup
	config  *Config
	planner *PlannerHelper
	budget  Budget
	// wake B2 唤醒源（S4，subagent-s3s4 §7）。nil = 无唤醒，行为同现状。
	wake WakeSource

	observers   map[string]Observer
	observersMu sync.RWMutex

	turnMu            sync.Mutex
	cancelCurrentTurn context.CancelFunc

	// 同轮阻塞提问的待答表（QuestionBlocking=true 时使用）。
	// questionMu 保护两张表：pendingQuestions 以请求 ID 为键，questionToolCalls
	// 把 tool_call_id 映射到请求 ID（兼容只拿到 tool call ID 的旧消费方）。
	// 每个请求独立 channel，答案按 ID 路由，并发提问互不串扰。
	questionMu        sync.Mutex
	pendingQuestions  map[string]*pendingQuestion
	questionToolCalls map[string]string

	// bgManager owns this session's background shells. It is installed on the
	// session context so the runtime tools resolve it per call, and that means
	// jobs started in one session are never visible to (or killed by) another.
	// Close terminates them.
	bgManager *shell.BackgroundShellManager
}

// SessionOptions is the construction input for NewSession. Every field is
// optional; zero values get a safe default:
//
//   - Ctx defaults to context.Background().
//   - Config defaults to DefaultConfig().
//   - Wake defaults to NoWakeSource() (no wake injection).
//   - Agent/Factory/Planner/Budget default to "absent": the session still runs
//     its loop and serves questions/queue, but turns report an error until an
//     agent is supplied by the host.
//
//nolint:revive // SessionOptions is explicit and avoids ambiguity with engine.Options.
type SessionOptions struct {
	ID      string
	Agent   *engine.AgentEngine
	Factory Factory
	Ctx     context.Context
	Config  *Config
	Planner *PlannerHelper
	Budget  Budget
	Wake    WakeSource
}

// NewSession builds a session from opts, applying safe defaults for nil/zero
// fields (see SessionOptions).
func NewSession(opts SessionOptions) *Session {
	ctx := opts.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	cfg := opts.Config
	if cfg == nil {
		cfg = DefaultConfig()
	}
	wake := opts.Wake
	if wake == nil {
		wake = NoWakeSource()
	}

	// Every session owns its background-shell manager. The factory may inject
	// one through ctx (so it can also clean up on Shutdown); otherwise create a
	// private manager here. Either way the session — not a process-wide global
	// — is the ownership boundary.
	bgManager, ok := shell.BackgroundShellManagerFromContext(ctx)
	if !ok || bgManager == nil {
		bgManager = shell.NewBackgroundShellManager()
	}
	ctx = shell.WithBackgroundShellManager(ctx, bgManager)

	sessionCtx, cancel := context.WithCancel(ctx)

	queue := sessionQueue.New(&sessionQueue.Config{
		MaxSize:    cfg.QueueSize,
		MaxPending: cfg.MaxPending,
		Timeout:    5 * time.Minute,
	})

	return &Session{
		id:        opts.ID,
		input:     make(chan interface{}, cfg.InputBufferSize),
		output:    make(chan *Event, cfg.OutputBufferSize),
		agent:     opts.Agent,
		factory:   opts.Factory,
		ctx:       sessionCtx,
		cancel:    cancel,
		running:   true,
		queue:     queue,
		config:    cfg,
		planner:   opts.Planner,
		budget:    opts.Budget,
		wake:      wake,
		observers: make(map[string]Observer),
		bgManager: bgManager,

		pendingQuestions:  make(map[string]*pendingQuestion),
		questionToolCalls: make(map[string]string),
	}
}

// ID returns the session identifier.
func (s *Session) ID() string {
	return s.id
}

// Input returns the channel for submitting user input.
func (s *Session) Input() chan<- interface{} {
	return s.input
}

// Output returns the channel of session events.
func (s *Session) Output() <-chan *Event {
	return s.output
}

// Context returns the session lifetime context.
func (s *Session) Context() context.Context {
	return s.ctx
}

// IsRunning reports whether a turn is currently executing.
func (s *Session) IsRunning() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.running
}

// GetAgent returns the agent engine used by this session.
func (s *Session) GetAgent() *engine.AgentEngine {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.agent
}

// GetMemory returns the session memory provider.
func (s *Session) GetMemory() types.MemoryProvider {
	if s.agent == nil {
		return nil
	}
	return s.agent.GetMemory()
}

// CompactResult is the engine's manual compaction report, re-exported so hosts
// that only import session/session can describe the outcome without also importing
// agent/engine.
type CompactResult = engine.CompactResult

// Compact manually compacts this session's memory (the manual /compact entry
// point). It blocks until compression finishes and shares the engine's
// memoryCompressMu with automatic compression, so the two never run
// concurrently; a call made while an automatic compression is in flight waits
// for it to finish.
//
// A session whose stored message count is at or below the provider's retention
// window is a no-op: it returns a result with Compacted == 0 and no error.
func (s *Session) Compact(ctx context.Context) (*CompactResult, error) {
	return s.CompactWithInstructions(ctx, "")
}

// CompactWithInstructions 手动压缩，并把用户关注点带进摘要提示词
// （/compact <focus>）。空 instructions 等价于 Compact。
func (s *Session) CompactWithInstructions(ctx context.Context, instructions string) (*CompactResult, error) {
	agent := s.GetAgent()
	if agent == nil {
		return nil, errors.New("session: agent is not available")
	}
	if strings.TrimSpace(instructions) != "" {
		ctx = chatstore.WithCompactionInstructions(ctx, instructions)
	}
	return agent.CompactMemory(ctx)
}

// Summary returns the compaction summary currently in effect ("" when none).
func (s *Session) Summary(ctx context.Context) (string, error) {
	agent := s.GetAgent()
	if agent == nil {
		return "", errors.New("session: agent is not available")
	}
	return agent.Summary(ctx)
}

// ClearSummary drops the compaction summary while keeping the stored messages,
// so a polluted or stale summary stops being injected on later turns.
func (s *Session) ClearSummary(ctx context.Context) error {
	agent := s.GetAgent()
	if agent == nil {
		return errors.New("session: agent is not available")
	}
	return agent.ClearSummary(ctx)
}

// ExecuteResponse is the aggregated result of a one-shot Execute call.
type ExecuteResponse struct {
	SessionID string
	Content   string
	ToolCalls []ToolCallInfo
	Usage     Usage
	Error     error
}

// ToolCallInfo describes one tool invocation inside ExecuteResponse.
type ToolCallInfo struct {
	ID    string
	Name  string
	Input map[string]interface{}
}

func generateUUID() string {
	return uuid.New().String()
}
