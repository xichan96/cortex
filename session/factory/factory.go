package factory

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/xichan96/cortex/agent/approval"
	"github.com/xichan96/cortex/agent/extensions"
	"github.com/xichan96/cortex/agent/hooks"
	"github.com/xichan96/cortex/agent/pipeline"
	agentskills "github.com/xichan96/cortex/agent/skills"
	"github.com/xichan96/cortex/agent/types"
	agentutils "github.com/xichan96/cortex/agent/utils"
	"github.com/xichan96/cortex/pkg/logger"
	"github.com/xichan96/cortex/pkg/shell"
	"github.com/xichan96/cortex/session"
	sessionAgent "github.com/xichan96/cortex/session/agent"
	"github.com/xichan96/cortex/session/chatstore"
	"github.com/xichan96/cortex/session/factory/internal/homecfg"
	"github.com/xichan96/cortex/session/factory/internal/transcript"
	sessionMem "github.com/xichan96/cortex/session/mem"
	"github.com/xichan96/cortex/session/permission"
	"github.com/xichan96/cortex/session/statedir"
	sessionTools "github.com/xichan96/cortex/session/tools"
)

// compactionSummaryTimeout bounds the synchronous LLM summary used by the
// prefix-preserving trim (Memory.CompactionPrefix + EnableLLMCompress). The
// engine runs it inside prepareMessages, so a slow model must not stall the
// turn indefinitely; on timeout the engine falls back to the deterministic
// summary. The turn context may impose a shorter deadline.
const compactionSummaryTimeout = 60 * time.Second

func parseShellCommand(cmd string) []string {
	var args []string
	var current strings.Builder
	inQuote := false
	var quoteChar rune

	for i := 0; i < len(cmd); i++ {
		c := rune(cmd[i])

		switch {
		case !inQuote && (c == '"' || c == '\''):
			inQuote = true
			quoteChar = c
		case inQuote && c == quoteChar:
			inQuote = false
		case !inQuote && c == ' ':
			if current.Len() > 0 {
				args = append(args, current.String())
				current.Reset()
			}
		default:
			current.WriteRune(c)
		}
	}

	if current.Len() > 0 {
		args = append(args, current.String())
	}

	return args
}

// Budget accounting aliases re-exported from agent/utils.
type (
	// Budget is an alias for agentutils.Budget.
	Budget = agentutils.Budget
	// Cost is the token-cost view exposed to hosts.
	Cost = agentutils.Cost
	// BudgetRequest is an alias for agentutils.BudgetRequest.
	BudgetRequest = agentutils.BudgetRequest
	// BudgetResult is an alias for agentutils.BudgetResult.
	BudgetResult = agentutils.BudgetResult
	// BudgetState is an alias for agentutils.BudgetState.
	BudgetState = agentutils.BudgetState
)

// NewBudget builds a budget from cfg. A nil cfg yields a disabled budget.
func NewBudget(cfg *BudgetConfig) Budget {
	if cfg == nil {
		return agentutils.NewBudget(nil)
	}
	return agentutils.NewBudget(&agentutils.BudgetConfig{
		Enabled:      cfg.Enabled,
		MaxTokens:    cfg.MaxTokens,
		MaxToolCalls: cfg.MaxToolCalls,
		MaxTimeMs:    cfg.MaxTimeMs,
	})
}

type delegateParentMemoryTool struct {
	inner  types.Tool
	sid    string
	getMem func() types.MemoryProvider
}

func newDelegateParentMemoryTool(inner types.Tool, sessionID string, getMem func() types.MemoryProvider) types.Tool {
	return &delegateParentMemoryTool{inner: inner, sid: sessionID, getMem: getMem}
}

func (t *delegateParentMemoryTool) Name() string                   { return t.inner.Name() }
func (t *delegateParentMemoryTool) Description() string            { return t.inner.Description() }
func (t *delegateParentMemoryTool) Schema() map[string]interface{} { return t.inner.Schema() }
func (t *delegateParentMemoryTool) Metadata() types.ToolMetadata   { return t.inner.Metadata() }
func (t *delegateParentMemoryTool) Execute(ctx context.Context, input map[string]interface{}) (interface{}, error) {
	if t.getMem != nil {
		if m := t.getMem(); m != nil {
			ctx = sessionAgent.WithParentMemory(ctx, &sessionAgent.ParentMemoryContext{
				SessionID: t.sid,
				Memory:    m,
			})
		}
	}
	return t.inner.Execute(ctx, input)
}

// sessionWakeSource 订阅 mailbox 完成通知，转成 session.WakeSource（S4/B2，subagent-s3s4 §7.2）。
//
// 评审 BLOCKER-2 修正：SubscribeAll 回调**只发信号、不 DrainAll**（回调里 select+drop
// 非阻塞投递 dirty，不阻塞 notifier / 子代理 goroutine——评审 RECOMMENDED-2）。session
// 在 onSubagentCompletion（idle）里调 Collect() 才 DrainAll + Truncated，与 wait_agent
// 的 Drain(taskID) 结构互斥（turn 内 session 不在 select 循环）。
//
// 无后台 goroutine（信号在回调里同步投递，payload 由 session 拉取）→ 无需 Close 停 goroutine；
// Close 只反注册 SubscribeAll（评审 RECOMMENDED-7：生命周期跟随 session）。
type sessionWakeSource struct {
	mb       *sessionAgent.Mailbox
	maxRunes int
	dirty    chan struct{}
	subID    string
}

func newSessionWakeSource(mb *sessionAgent.Mailbox, maxRunes int) *sessionWakeSource {
	if mb == nil {
		return nil
	}
	s := &sessionWakeSource{
		mb:       mb,
		maxRunes: maxRunes,
		dirty:    make(chan struct{}, 1),
	}
	s.subID = mb.SubscribeAll(func() {
		// 非阻塞信号：buffer 1，完成密集时只留一个信号（payload 不丢，仍在 mailbox）。
		select {
		case s.dirty <- struct{}{}:
		default:
		}
	})
	return s
}

func (s *sessionWakeSource) Wake() <-chan struct{} { return s.dirty }

// Collect 取走全部未读完成并截断（session idle 时调用）。
func (s *sessionWakeSource) Collect() []session.WakePayload {
	if s == nil || s.mb == nil {
		return nil
	}
	envs := s.mb.DrainAll()
	if len(envs) == 0 {
		return nil
	}
	payloads := make([]session.WakePayload, 0, len(envs))
	for _, env := range envs {
		payloads = append(payloads, session.WakePayload{
			TaskID: env.TaskID,
			Text:   env.Truncated(s.maxRunes),
		})
	}
	return payloads
}

// Close 反注册订阅（session 关闭时由 factory CloseSession 调用）。
func (s *sessionWakeSource) Close() {
	if s == nil || s.mb == nil || s.subID == "" {
		return
	}
	s.mb.UnsubscribeAll(s.subID)
}

type toolEventSenderAdapter struct {
	sender StreamEventSender
}

func (a *toolEventSenderAdapter) SendToolCall(sessionID, toolCallID, toolName string, input map[string]interface{}) {
	if a.sender != nil {
		a.sender.SendStreamEvent(sessionID, session.Event{
			Type:       session.EventTypeToolCall,
			ToolCallID: toolCallID,
			ToolName:   toolName,
			ToolInput:  input,
			SessionID:  sessionID,
		})
	}
}

func (a *toolEventSenderAdapter) SendToolResult(sessionID, toolCallID, toolName string, result string) {
	if a.sender != nil {
		a.sender.SendStreamEvent(sessionID, session.Event{
			Type:       session.EventTypeToolResult,
			ToolCallID: toolCallID,
			ToolName:   toolName,
			ToolOutput: result,
			SessionID:  sessionID,
		})
	}
}

func (a *toolEventSenderAdapter) SendToolError(sessionID, toolCallID, toolName string, err string) {
	if a.sender != nil {
		a.sender.SendStreamEvent(sessionID, session.Event{
			Type:       session.EventTypeError,
			ToolCallID: toolCallID,
			ToolName:   toolName,
			Error:      err,
			SessionID:  sessionID,
		})
	}
}

type sessionFactory struct {
	config       *Config
	llmProvider  types.LLMProvider
	tools        *sessionTools.Registry
	loopDetector agentutils.LoopDetector
	budget       Budget
	// skillIndex is the metadata-only skill view built by New.
	// Bodies are read on demand through LoadBody (see session/factory/skills.go).
	skillIndex *agentskills.Index
	// skillTool is retained so WithSkillObserver can install an observer after
	// factory options are applied (options run after tool construction).
	skillTool *sessionTools.LazySkillTool
	// skillGrants holds allowed-tools pre-approvals when enabled.
	skillGrants   *skillGrantStore
	skillObserver sessionTools.SkillObserver
	// cortexSkills is retained for compatibility with the legacy hook in
	// session.go composeSystemPrompt. New leaves it empty: the
	// index is injected by AgentConfig.SystemPromptProvider on every request
	// so skill bodies stay lazy and reloads reach active sessions.
	cortexSkills  []*agentskills.Skill
	approvalStore *ApprovalStore
	sessions      map[string]*session.Session
	// sessionBgManagers holds the per-session background-shell manager. The
	// session closes it on Close; the factory keeps a handle so Shutdown also
	// reclaims managers for sessions that are torn down directly.
	sessionBgManagers    map[string]*shell.BackgroundShellManager
	mu                   sync.RWMutex
	streamSender         StreamEventSender
	subagentManager      *sessionAgent.SubagentManager
	mcpManager           *sessionTools.MCPManager
	longTermMem          *sessionMem.LongTermMem // 长期记忆子系统句柄（nil = 未启用）
	sessionToolsProvider func(sessionID string) []types.Tool
	hooks                hooks.Hooks
	// sessionToolPolicy is the host-injected per-session tool policy
	// (WithSessionToolPolicy). nil keeps Config.Tools / Config.Permission for
	// every session. The provider is host code: call it without f.mu.
	sessionToolPolicy SessionToolPolicyProvider
	// sessionSystemPrompt is the host-injected per-session base system prompt
	// (WithSessionSystemPrompt). nil keeps Config.SystemPrompt for every
	// session. The provider is host code: call it without f.mu.
	sessionSystemPrompt SessionSystemPromptProvider
	// sessionSkillFilter is the host-injected per-session skill visibility
	// filter (WithSessionSkillFilter). It narrows the factory-level index on
	// every request instead of at construction. nil keeps v1.27 behavior.
	sessionSkillFilter SessionSkillFilter
	// sessionToolSchema is the host-injected per-session tool schema provider
	// (WithSessionToolSchema). It augments the model-visible schema without
	// replacing the tool implementation. nil keeps the inner schema.
	sessionToolSchema SessionToolSchemaProvider
	// memoryProvider 调用方注入的 chatstore.Provider（WithMemoryProvider）。
	// 非 nil 时 CreateSession 跳过 Memory.Type / PersistEnabled 的 provider 构造；
	// Hybrid（EnableLLMCompress）仍包裹在它外面。
	memoryProvider chatstore.Provider

	// home is the resolved ~/.cortex + <cwd>/.cortex layout (HomeConfig).
	// nil means the home layout is disabled.
	home *homecfg.Env

	// toolPipeline is shared by every session (the pipeline is stateless and
	// safe for concurrent use). nil means ToolPipeline.Enabled is false.
	toolPipeline *pipeline.Pipeline
	// commandPolicy is the host-injected Bash command classifier
	// (Config.CommandPolicy or WithCommandPolicy). nil disables it.
	commandPolicy CommandPolicy

	// progressJudge is the host-injected semantic progress monitor
	// (WithProgressJudge). nil disables the whole feature: no wrapper, no
	// judge calls, no behaviour change.
	progressJudge agentutils.ProgressJudge
	// progressMonitors holds the per-session progress monitor, key = sessionID.
	// Created in CreateSession, dropped in CloseSession/CloseAll.
	progressMonitors map[string]*agentutils.ProgressMonitor

	// —— P6-A approval UI bridge ——
	// uiBridge is the host-injected UI bridge (WithUIBridge). Non-nil routes
	// pipeline ask decisions through it; nil keeps the ApprovalStore sender
	// path unchanged.
	uiBridge approval.Bridge
	// approvalAuthorizer is the pipeline authorizer built when
	// ToolPipeline.Authorizer == "approval". It is retained so WithUIBridge can
	// swap its broker: FactoryOptions are applied after the pipeline is built,
	// and no calls can be in flight until New returns.
	approvalAuthorizer *permissionAuthorizer
	// storeBroker is the ApprovalStore-backed broker installed at construction
	// time. WithUIBridge(nil) restores it.
	storeBroker approval.Broker

	// extensionRegistry is the host-owned in-process extension registry, when
	// installed with WithExtensionRegistry.
	extensionRegistry *extensions.Registry
	// extensionEventSinks holds the per-session event bridge (P6-C), key =
	// sessionID. Populated by attachExtensionEvents in CreateSession and
	// released by detachExtensionEvents in CloseSession/CloseAll.
	extensionEventSinks map[string]*extensionEventSink

	// —— S3/S4 mailbox（subagent-s3s4 §4/§7.2）——
	// bus 实例级事件总线（notifier 旁路事件用，评审 BLOCKER-1：factory 层注入回调，
	// session/agent 不引根包）。每个 factory 一个实例，避免 GetGlobalBus 多会话串扰。
	bus *Bus
	// notifier 完成通知（mailbox.Put + bus 旁路事件），跨 session 共享一份。
	notifier *sessionAgent.CompletionNotifier
	// sessionMailboxes 每 session 一个 mailbox，key = sessionID。CloseSession Drop + 删除。
	sessionMailboxes map[string]*sessionAgent.Mailbox
	// sessionWakes 每 session 一个唤醒适配器（S4a，WakeOnCompletion 时构造）。
	sessionWakes map[string]*sessionWakeSource

	// —— E1/E2 延迟发现（tools-codex-eval §2.4/§3.3）——
	// sessionDeferredTools：每 session 预包装的 Deferred 工具缓存（key=工具名，
	// value=已 wrap 的工具）。tool_search 命中时取出 AddTools 注入 engine。
	// discoverMu 保护两个 map 的并发读写（B2：tool_search 可在工具执行 goroutine
	// 内并行，CloseSession 持 f.mu —— 不能用 f.mu 做此锁，否则死锁）。
	discoverMu             sync.Mutex
	sessionDeferredTools   map[string]map[string]types.Tool
	sessionDiscoveredTools map[string][]string

	// sessionTracers 每 session 一个 trace recorder（context-trace），
	// Trace.Enabled 时构造。CloseSession/Shutdown 时 Close（drain + fsync）。
	//
	// traceMu 是叶子锁：只保护 sessionTracers，持有时绝不获取 f.mu。
	// 加锁顺序固定为 f.mu → traceMu（CreateSession/CloseSession/CloseAll/
	// Shutdown 都先持 f.mu）；绝不能反向加锁。CreateSession 全程持有 f.mu，
	// 因此写 map 只能用 traceMu —— 此前在这里再次 Lock(f.mu) 造成同 goroutine
	// 对 sync.RWMutex 二次加锁的自死锁（Trace.Enabled=true 时 CreateSession 永久阻塞）。
	// Close（drain + fsync）在 traceMu 之外执行，避免拖住其它 trace 读写路径。
	traceMu        sync.Mutex
	sessionTracers map[string]hooks.Tracer

	// —— Transcript 实时双写（P5-A）/ source-of-truth（P7-A）——
	// transcripts owns the per-session JSONL writers and providers behind its
	// own leaf lock: CreateSession/CloseSession may call it while holding f.mu,
	// and it never calls back into the factory.
	transcripts *transcript.Manager

	// shutdownStarted records that Shutdown claimed the cleanup. Because the
	// cleanup runs outside f.mu, a concurrent (or post-timeout) Shutdown must
	// not start a second teardown of the same managers.
	shutdownStarted bool
}

// cloneToolTimeouts 深拷贝 ToolTimeouts map，避免 CreateSession 注入 wait_agent
// 超时污染共享的 cfg.ToolTimeouts（评审 BLOCKER-3 改的是 per-session agentConfig）。
func cloneToolTimeouts(src map[string]time.Duration) map[string]time.Duration {
	if src == nil {
		return nil
	}
	dst := make(map[string]time.Duration, len(src)+1)
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func (f *sessionFactory) LoopDetector() agentutils.LoopDetector {
	return f.loopDetector
}

func (f *sessionFactory) Budget() Budget {
	return f.budget
}

func (f *sessionFactory) GetLLMProvider() types.LLMProvider {
	return f.llmProvider
}

// LongTermMemory exposes the LTM subsystem (nil when disabled) for host-side
// memory management. The pointer is set once at construction and immutable.
func (f *sessionFactory) LongTermMemory() *sessionMem.LongTermMem {
	return f.longTermMem
}

func (f *sessionFactory) GetPlannerConfig() *PlannerModeConfig {
	c := f.config.PlannerMode
	return &c
}

func (f *sessionFactory) GetSubagentManager() *sessionAgent.SubagentManager {
	return f.subagentManager
}

func (f *sessionFactory) GetMCPManager() *sessionTools.MCPManager {
	return f.mcpManager
}

func (f *sessionFactory) GetAgent(name string) (*sessionAgent.Info, bool) {
	info, exists := sessionAgent.DefaultAgents()[name]
	return info, exists
}

// permissionRuleset is the factory-wide construction point for the session
// permission ruleset. CreateSession (tool exposure filter), the pipeline
// approval authorizer, and GetParentRuleset all share it so the gates cannot
// drift. WithSessionToolPolicy can replace it per session (see
// newSessionEvaluator); GetParentRuleset keeps the factory-wide value because
// subagent tools are not session-scoped.
func (f *sessionFactory) permissionRuleset() permission.Ruleset {
	if len(f.config.Permission) > 0 {
		return permission.Merge(permission.FromConfig(f.config.Permission), permission.SessionRuleset())
	}
	return permission.Merge(
		permission.FromAllowDenyAsk(f.config.Tools.Denied, f.config.Tools.ApprovalRequired, f.config.Tools.Allowed),
		permission.SessionRuleset(),
	)
}

// defaultPipelineTruncationBytes 与 Tools.ResultLimiterMaxBytes 的默认值一致。
const defaultPipelineTruncationBytes = 120_000

// pipelineTruncationBudget 决定 pipeline sanitize 阶段的单工具结果预算。
//
// pipeline.New 自己的兜底是 types.MaxTruncationLength（2048 字节）——那是
// 为文本片段设计的，不是为工具结果。开启 pipeline 后若不覆盖，所有 API /
// JSON / 文件输出都会被砍到 2KB，模型读不完全、反复重试，最终任务超时。
func pipelineTruncationBudget(cfg *Config) int {
	if cfg == nil {
		return defaultPipelineTruncationBytes
	}
	if n := cfg.ToolPipeline.TruncationMaxBytes; n > 0 {
		return n
	}
	if n := cfg.Tools.ResultLimiterMaxBytes; n > 0 {
		return n
	}
	return defaultPipelineTruncationBytes
}

// spillThresholdFactor resolves the configured spill multiplier. It is only
// meaningful when a SpillWriter is installed; a host that sets a threshold
// without a writer keeps in-context truncation (sanitize checks Spill first).
func spillThresholdFactor(cfg *Config) int {
	if cfg == nil {
		return 0
	}
	return cfg.ToolPipeline.SpillThresholdFactor
}

// spillRetainHeadTail reports whether spilled output keeps a head/tail preview.
func spillRetainHeadTail(cfg *Config) bool {
	if cfg == nil {
		return false
	}
	return cfg.ToolPipeline.SpillRetainHeadTail
}

// spillSkipTools returns the tool names whose output is never spilled.
func spillSkipTools(cfg *Config) []string {
	if cfg == nil {
		return nil
	}
	return cfg.ToolPipeline.SpillSkipTools
}

// GetParentRuleset 返回父代理权限约束（restrict-only，P2.4）。
// 子代理 filterTools 时与自身权限取交集：仅同时被两边 allow 的工具可用。
func (f *sessionFactory) GetParentRuleset() permission.Ruleset {
	return f.permissionRuleset()
}

func (f *sessionFactory) RecordLoop(sessionID string, action agentutils.LoopDetectAction) {
	f.loopDetector.Record(sessionID, action)
}

func (f *sessionFactory) RecordTokens(ctx context.Context, sessionID string, tokens int) {
	f.budget.RecordTokens(ctx, sessionID, tokens)
}

func (f *sessionFactory) Detect(ctx context.Context, sessionID string, action agentutils.LoopDetectAction) *agentutils.LoopDetectResult {
	return f.loopDetector.Detect(ctx, sessionID, action)
}

// Option mutates the factory during New construction.
type Option func(*sessionFactory)

// WithStreamEventSender installs the host sender used for streaming events.
func WithStreamEventSender(sender StreamEventSender) Option {
	return func(f *sessionFactory) {
		f.streamSender = sender
	}
}

// WithApprovalSender installs the sender used to deliver tool approval
// requests and responses. A nil sender leaves the store unchanged.
func WithApprovalSender(sender ApprovalSender) Option {
	return func(f *sessionFactory) {
		if sender != nil && f.approvalStore != nil {
			f.approvalStore.SetSender(sender)
		}
	}
}

// WithUIBridge installs a host-provided approval UI bridge (design §5.4). When
// the tool pipeline runs in approval mode, ask decisions are routed to the
// bridge instead of the ApprovalStore sender; the two channels never prompt in
// parallel. Passing nil (or not using the option) keeps the ApprovalStore path
// unchanged, and the option has no effect when ToolPipeline.Enabled is false or
// the authorizer is not "approval".
func WithUIBridge(b approval.Bridge) Option {
	return func(f *sessionFactory) {
		f.uiBridge = b
		if f.approvalAuthorizer == nil {
			return
		}
		if b == nil {
			f.approvalAuthorizer.broker = f.storeBroker
			return
		}
		f.approvalAuthorizer.broker = &bridgeBroker{bridge: b}
	}
}

// WithSessionTools installs a provider that returns host-defined tools for a
// newly created session.
func WithSessionTools(fn func(sessionID string) []types.Tool) Option {
	return func(f *sessionFactory) {
		f.sessionToolsProvider = fn
	}
}

// WithCommandPolicy installs a host-provided Bash command classifier
// (Config.CommandPolicy does the same at construction time). It complements
// the tool-name permission ruleset with parameter-level decisions and never
// replaces the existing permission/approval gates: deny blocks execution,
// ask defers to the normal approval flow, allow does not skip either gate.
// Passing nil (or not using the option) keeps behavior unchanged.
func WithCommandPolicy(policy CommandPolicy) Option {
	return func(f *sessionFactory) {
		f.commandPolicy = policy
		// The pipeline approval authorizer is built during construction, before
		// options run; keep its copy in sync so approval mode sees the policy.
		if f.approvalAuthorizer != nil {
			f.approvalAuthorizer.commandPolicy = policy
		}
	}
}

// WithProgressJudge installs a semantic progress monitor. When non-nil, every
// session tool call is recorded and the judge is consulted periodically; a
// "warn" verdict injects a corrective reminder into the running turn and a
// second "stop" verdict cancels it. nil (the default) disables the feature
// entirely. Judge errors are ignored: the monitor never stops a turn on its
// own failure.
func WithProgressJudge(judge agentutils.ProgressJudge) Option {
	return func(f *sessionFactory) {
		f.progressJudge = judge
	}
}

// WithSkillObserver installs a callback for every skill body load (model tool
// call). Explicit /skill:name expansion is host-driven and emits its own
// event. The callback runs inline after the load; keep it non-blocking.
func WithSkillObserver(obs sessionTools.SkillObserver) Option {
	return func(f *sessionFactory) {
		f.skillObserver = obs
		if f.skillTool != nil {
			f.skillTool.SetObserver(obs)
		}
	}
}

// WithHooks sets lifecycle hooks that will be applied to every session
// created by this factory. Hooks are installed through the engine's
// construction Options; there is no post-construction setter.
func WithHooks(h hooks.Hooks) Option {
	return func(f *sessionFactory) {
		f.hooks = h
	}
}

// WithMemoryProvider injects a caller-supplied chatstore.Provider into every
// session created by this factory, replacing session's built-in
// NewSQLite/NewInMemory construction. While injected, Memory.Type and
// Memory.PersistEnabled are ignored for this factory (they no longer select a
// provider); the Memory.* tuning fields still apply. Memory.EnableLLMCompress
// keeps working: session wraps the injected provider in chatstore.Hybrid, so the
// caller does not need to implement compression itself. The same provider
// instance is shared by all sessions of this factory — callers that need
// per-session isolation must route internally by sessionID.
func WithMemoryProvider(p chatstore.Provider) Option {
	return func(f *sessionFactory) {
		if p != nil {
			f.memoryProvider = p
		}
	}
}

// New validates cfg, resolves providers and skills, and returns a
// ready-to-use factory. A nil cfg falls back to DefaultConfig.
func New(cfg *Config, opts ...Option) (Factory, error) {
	// One-time disk migration for hosts upgrading from v1.74: ./dino_sessions
	// becomes .cortex/sessions. A failure is not fatal — construction continues
	// and the host keeps using whatever directories exist.
	if _, err := statedir.MigrateDefault(); err != nil {
		logger.Warn("[session] legacy session state migration failed", slog.String("error", err.Error()))
	}

	if cfg == nil {
		cfg = DefaultConfig()
	}

	// Resolve the agent-home layout before provider/skill construction so its
	// settings and skill roots participate in the factory's normal resolution.
	homeEnv, err := homecfg.Load(cfg.Home)
	if err != nil {
		return nil, err
	}
	// Home settings are folded in before validation/provider construction so
	// settings-provided defaults participate like any other config value. The
	// overlay is opt-in and never overrides values the host set explicitly.
	if cfg.Home.ApplySettings {
		for _, d := range homecfg.ApplySettings(cfg, homeEnv) {
			logger.Warn("[session] agent home settings", slog.String("diagnostic", d.Error()))
		}
	}

	// 配置早校验：provider 类型/model 在构造前暴露清晰错误。
	if err := ValidateConfig(cfg); err != nil {
		return nil, err
	}

	llmProvider, err := createLLMProvider(cfg)
	if err != nil {
		return nil, fmt.Errorf("failed to create LLM provider: %w", err)
	}

	// Apply prompt caching at the shared provider level so every engine
	// (session + subagents) inherits it. The engine also re-applies it at
	// NewAgentEngine via types.AgentConfig.PromptCaching.
	ConfigurePromptCache(llmProvider, cfg.PromptCacheOptions())

	toolRegistry, skillIndex, skillTool, skillGrants, err := buildSessionResources(cfg, homeEnv)
	if err != nil {
		return nil, err
	}

	// 审批等待上限：0 = 永不超时（手动模式），负值 = 默认 5 分钟。
	approvalTimeout := time.Duration(-1)
	if cfg.ApprovalTimeout != 0 {
		approvalTimeout = cfg.ApprovalTimeout
	}
	approvalStore := NewApprovalStore(approvalTimeout)

	f := &sessionFactory{
		config:        cfg,
		llmProvider:   llmProvider,
		tools:         toolRegistry,
		skillTool:     skillTool,
		commandPolicy: cfg.CommandPolicy,
		skillGrants:   skillGrants,
		home:          homeEnv,
		loopDetector: agentutils.NewLoopDetector(&agentutils.LoopDetectConfig{
			Enabled:             cfg.LoopDetection.Enabled,
			MaxRepeats:          cfg.LoopDetection.MaxRepeats,
			SimilarityThreshold: cfg.LoopDetection.SimilarityThreshold,
		}),
		budget:                 NewBudget(&cfg.Budget),
		skillIndex:             skillIndex,
		approvalStore:          approvalStore,
		sessions:               make(map[string]*session.Session),
		sessionBgManagers:      make(map[string]*shell.BackgroundShellManager),
		bus:                    NewBus(),
		sessionMailboxes:       make(map[string]*sessionAgent.Mailbox),
		sessionWakes:           make(map[string]*sessionWakeSource),
		sessionDeferredTools:   make(map[string]map[string]types.Tool),
		sessionDiscoveredTools: make(map[string][]string),
		sessionTracers:         make(map[string]hooks.Tracer),
		extensionEventSinks:    make(map[string]*extensionEventSink),
		progressMonitors:       make(map[string]*agentutils.ProgressMonitor),
		transcripts: transcript.NewManager(transcript.Options{
			Enabled:       cfg.Transcript.Enabled,
			SourceOfTruth: cfg.Transcript.SourceOfTruth,
			Dir:           cfg.Transcript.Dir,
			SessionsDir:   homeEnv.SessionsDir(),
			PersistDir:    cfg.Memory.PersistDirectory,
			WorkspaceRoot: cfg.WorkspaceRoot,
			MaxHistory:    cfg.Memory.MaxHistoryMessages,
		}),
	}

	f.setupToolPipeline(cfg, approvalTimeout, approvalStore)
	f.setupSubagents(cfg)
	f.setupMCP(cfg)
	f.setupLongTermMemory(cfg)

	for _, opt := range opts {
		opt(f)
	}
	if _, stats := f.renderSkillCatalog(); stats.Degraded {
		logger.Warn("[session] skill catalog degraded to fit the prompt budget",
			slog.String("stats", stats.String()))
	}
	f.registerExtensionTools()
	return f, nil
}

// buildSessionResources loads the builtin tool registry and the lazy skill
// index. Skill bodies are read on demand; only metadata is indexed here.
func buildSessionResources(cfg *Config, homeEnv *homecfg.Env) (*sessionTools.Registry, *agentskills.Index, *sessionTools.LazySkillTool, *skillGrantStore, error) {
	toolRegistry := sessionTools.NewRegistry()
	if err := loadBuiltinTools(toolRegistry, cfg.WorkspaceRoot, cfg.Tools.FsObservationPolicy); err != nil {
		return nil, nil, nil, nil, fmt.Errorf("load builtin tools: %w", err)
	}

	var skillIndex *agentskills.Index
	var skillTool *sessionTools.LazySkillTool
	var skillGrants *skillGrantStore
	if cfg.Skills.PreApproveAllowedTools {
		skillGrants = newSkillGrantStore()
	}
	skillRoots := cfg.Skills.SkillPaths()
	if homeEnv != nil {
		// Home roots come after explicitly configured roots: config wins on a
		// name collision because discovery scans roots in order and keeps the
		// first occurrence.
		skillRoots = homecfg.AppendUniqueStrings(skillRoots, homeEnv.SkillRoots()...)
	}
	if len(skillRoots) > 0 && cfg.Skills.AutoLoad {
		// 只读元数据：正文由 "skill" 工具按需通过 Index.LoadBody 读取，
		// 启动时不再把全部 SKILL.md 正文放进内存 / 系统提示。
		ix, diags, err := agentskills.LoadIndex(context.Background(), skillRoots, agentskills.DiscoverOptions{
			Filter: cfg.Skills.Filter,
		})
		logSkillDiagnostics(diags)
		if err != nil {
			logger.Warn("failed to load skill index", slog.Any("paths", skillRoots), slog.String("error", err.Error()))
		} else {
			skillIndex = ix
			entries := ix.All()
			logger.Info("indexed skills (bodies lazy)", slog.Int("count", len(entries)), slog.Any("paths", skillRoots))
			for _, entry := range entries {
				logger.Info("skill indexed", slog.String("name", entry.Name), slog.String("path", entry.Path))
			}
			if len(entries) > 0 {
				skillTool = sessionTools.NewLazySkillToolWithOptions(ix, sessionTools.LazySkillOptions{
					MaxBodyBytes: cfg.Skills.EffectiveMaxBodyBytes(),
					Grant: func(sessionID string, allowedTools []string) {
						skillGrants.Grant(sessionID, allowedTools)
					},
				})
				if err := toolRegistry.Register(skillTool); err != nil {
					logger.Warn("failed to register skill tool", slog.String("error", err.Error()))
				}
				warnUnknownSkillTools(toolRegistry, entries)
			}
		}
	}
	return toolRegistry, skillIndex, skillTool, skillGrants, nil
}

// setupToolPipeline builds the shared tool pipeline, including the approval
// authorizer when configured.
func (f *sessionFactory) setupToolPipeline(cfg *Config, approvalTimeout time.Duration, approvalStore *ApprovalStore) {
	if !cfg.ToolPipeline.Enabled {
		return
	}
	// Authorizer modes:
	//   allow_all (default) — the session wrapper stack remains the gate; the
	//     pipeline adds validation, lifecycle hooks, normalization, and
	//     sanitization.
	//   approval — the pipeline's authorize stage evaluates the shared
	//     permission ruleset and routes ask decisions to the approval
	//     broker; CreateSession then stops adding the legacy ApprovalTool
	//     wrapper (see pipelineHandlesApproval).
	authorizer := pipeline.Authorizer(pipeline.AllowAllAuthorizer{})
	switch cfg.ToolPipeline.Authorizer {
	case "", ToolPipelineAuthorizerAllowAll:
	case ToolPipelineAuthorizerApproval:
		brokerTimeout := approvalTimeout
		if brokerTimeout < 0 {
			// ApprovalStore already applies its 5-minute default; do not add
			// a second, different bound here.
			brokerTimeout = 0
		}
		scope := cfg.ToolPipeline.EffectiveApprovalScope()
		if raw := strings.TrimSpace(cfg.ToolPipeline.ApprovalScope); raw != "" && !approval.ApprovalScope(raw).IsValid() {
			logger.Warn("[session] Unknown tool_pipeline.approval_scope, falling back to once",
				slog.String("approval_scope", raw))
		}
		// The store-backed broker is the default approval channel. A host
		// UI bridge replaced it later through WithUIBridge (options are
		// applied after construction); storeBroker is retained so nil can
		// restore it.
		f.storeBroker = &approvalStoreBroker{store: approvalStore, scope: scope}
		permissionAuth := &permissionAuthorizer{
			evaluator:     permission.NewEvaluator(f.permissionRuleset()),
			broker:        f.storeBroker,
			timeout:       brokerTimeout,
			store:         newApprovalScopeStore(f.home),
			grants:        f.skillGrants,
			scopes:        []approval.ApprovalScope{scope},
			rule:          approvalRule,
			commandPolicy: cfg.CommandPolicy,
		}
		f.approvalAuthorizer = permissionAuth
		authorizer = permissionAuth
		logger.Info("[session] Tool pipeline approval authorizer enabled",
			slog.String("approval_scope", string(scope)))
	default:
		logger.Warn("[session] Unknown tool_pipeline.authorizer, falling back to allow_all",
			slog.String("authorizer", cfg.ToolPipeline.Authorizer))
	}
	f.toolPipeline = pipeline.New(pipeline.Config{
		Authorizer: authorizer,
		// Host-injected runtime hooks: nil keeps pipeline.New's defaults
		// (ToolExecutor, in-context truncation, no events).
		Executor:  cfg.ToolPipeline.Executor,
		EventSink: cfg.ToolPipeline.EventSink,
		Limits: pipeline.Limits{
			MaxConcurrent:  cfg.ToolPipeline.MaxConcurrent,
			DefaultTimeout: cfg.ToolPipeline.DefaultTimeout,
			Retries:        cfg.ToolPipeline.Retries,
		},
		Truncation: pipeline.Truncation{
			DefaultMaxBytes:      pipelineTruncationBudget(cfg),
			Spill:                cfg.ToolPipeline.SpillWriter,
			SpillThresholdFactor: spillThresholdFactor(cfg),
			RetainHeadTail:       spillRetainHeadTail(cfg),
			SkipTools:            spillSkipTools(cfg),
		},
	})
}

// setupSubagents creates the subagent manager and completion notifier.
func (f *sessionFactory) setupSubagents(cfg *Config) {
	f.subagentManager = sessionAgent.NewSubagentManager(&cfg.Subagent, f)
	if f.subagentManager == nil {
		return
	}
	// S3/S4 接线（评审 BLOCKER-1：notifier 拆成纯数据 + factory 注入回调，
	// session/agent 不引根 session 包）。
	subCfg := cfg.Subagent
	f.subagentManager.SetMaxConcurrentSpawns(subCfg.MaxConcurrentSpawns)
	f.notifier = sessionAgent.NewCompletionNotifier(
		// getMailbox：按父 session 取 mailbox。
		func(sessionID string) *sessionAgent.Mailbox {
			f.mu.RLock()
			defer f.mu.RUnlock()
			return f.sessionMailboxes[sessionID]
		},
		// publish：实例级 Bus 旁路事件（subagent.completed），UI/审计用，不进 LLM 上下文。
		func(eventType string, sessionID string, data interface{}) {
			f.bus.Publish(eventType, sessionID, data)
		},
		subCfg.NotifyCompletion,
	)
	f.subagentManager.SetNotifier(f.notifier)
}

// setupMCP connects configured MCP servers and registers their tools.
func (f *sessionFactory) setupMCP(cfg *Config) {
	if !cfg.MCP.Enabled {
		return
	}
	f.mcpManager = sessionTools.NewMCPManager()
	for name, serverCfg := range cfg.MCP.Servers {
		if serverCfg.Enabled {
			logger.Info("[session] Initializing MCP server", slog.String("name", name), slog.String("type", serverCfg.Type))
			serverConfig := &sessionTools.ServerConfig{
				Name:      name,
				URL:       serverCfg.URL,
				Transport: serverCfg.Type,
				Headers:   serverCfg.Headers,
				Type:      serverCfg.Type,
				Command:   parseShellCommand(serverCfg.Command),
				Env:       serverCfg.Env,
			}
			if err := f.mcpManager.AddServer(context.Background(), name, serverConfig); err != nil {
				logger.Warn("[session] Failed to add MCP server", slog.String("name", name), slog.String("error", err.Error()))
			}
		}
	}
	// Register tools discovered from all connected MCP servers so the agent
	// can call them directly without going through the generic mcp_client tool.
	// E1：MCPDeferred=true 时给所有 MCP 工具打 ExposureDeferred（不进初始
	// 工具列表，靠 tool_search 发现）。MCPTool 是 *agent/mcp.MCPTool，支持
	// 改名包装（deferredMCPTool）。
	for _, t := range f.mcpManager.GetAllMCPTools() {
		if cfg.Tools.MCPDeferred {
			t = sessionTools.NewDeferredMCPTool(t)
		}
		if err := f.tools.Register(t); err != nil {
			logger.Warn("[session] Failed to register MCP tool", slog.String("tool", t.Name()), slog.String("error", err.Error()))
		} else {
			logger.Info("[session] Registered MCP tool", slog.String("tool", t.Name()), slog.Bool("deferred", cfg.Tools.MCPDeferred))
		}
	}
}

// setupLongTermMemory starts the long-term memory subsystem when enabled.
func (f *sessionFactory) setupLongTermMemory(cfg *Config) {
	if !cfg.LongTermMemory.Enabled {
		return
	}
	ltm, err := sessionMem.NewLongTermMem(context.Background(), &cfg.LongTermMemory, f.llmProvider, logger.GetLogger().Slog(),
		cfg.Memory.PersistDirectory, cfg.Memory.PersistFileName)
	if err != nil {
		logger.Warn("[session] long-term memory disabled", slog.String("error", err.Error()))
		return
	}
	f.longTermMem = ltm
	f.longTermMem.Start()
	logger.Info("[session] long-term memory enabled",
		slog.String("persist_dir", cfg.Memory.PersistDirectory),
		slog.String("persist_file", cfg.Memory.PersistFileName))
}
