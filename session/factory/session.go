package factory

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/xichan96/cortex/agent/engine"
	"github.com/xichan96/cortex/agent/hooks"
	agentskills "github.com/xichan96/cortex/agent/skills"
	runtimeTools "github.com/xichan96/cortex/agent/tools/builtin/runtime"
	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/pkg/logger"
	"github.com/xichan96/cortex/pkg/shell"
	"github.com/xichan96/cortex/session"
	sessionAgent "github.com/xichan96/cortex/session/agent"
	"github.com/xichan96/cortex/session/chatstore"
	"github.com/xichan96/cortex/session/factory/internal/homecfg"
	"github.com/xichan96/cortex/session/factory/internal/memadapter"
	"github.com/xichan96/cortex/session/factory/internal/transcript"
	sessionMem "github.com/xichan96/cortex/session/mem"
	"github.com/xichan96/cortex/session/permission"
	sessionTools "github.com/xichan96/cortex/session/tools"
	sessionTrace "github.com/xichan96/cortex/session/trace"
)

func (f *sessionFactory) CreateSession(ctx context.Context, sessionID string, opts ...session.Option) (*session.Session, error) {
	// Resolve per-session host providers before taking f.mu: they are host code
	// and may re-enter the factory. nil keeps the factory-wide behavior.
	toolPolicy := f.resolveSessionToolPolicy(sessionID)
	basePrompt, hasBasePrompt := f.resolveSessionSystemPrompt(sessionID)

	f.mu.Lock()
	defer f.mu.Unlock()

	if s, exists := f.sessions[sessionID]; exists {
		return s, nil
	}

	if f.config.MaxSessions > 0 && len(f.sessions) >= f.config.MaxSessions {
		return nil, fmt.Errorf("max sessions limit reached: %d", f.config.MaxSessions)
	}

	cfg := session.DefaultConfig()
	for _, opt := range opts {
		opt(cfg)
	}

	agentConfig := types.NewAgentConfig()
	systemPrompt, userID := f.buildSessionSystemPrompt(ctx, cfg, basePrompt, hasBasePrompt, sessionID)
	compressTh := f.configureSessionAgent(agentConfig, systemPrompt, sessionID)

	compactionOpts := f.buildCompactionOptions(agentConfig)

	memory, err := f.buildSessionMemory(ctx, sessionID, compressTh)
	if err != nil {
		return nil, err
	}

	// context-trace（S3 接线）：Trace.Enabled 时构造 session recorder + 注入引擎
	// + 订阅 session 编排事件。recorder 生命周期绑定 CloseSession/Shutdown。
	// 失败降级为 Disabled（不阻断会话），详见 newTraceRecorder。
	traceRec := f.newTraceRecorder(sessionID)

	// Tool wrapping needs two engine capabilities that are only used during
	// Execute (tool_search discovery injection and the delegate tool's parent
	// memory lookup). They are captured as closures over the engine variable
	// below, which is assigned before the session can start a turn.
	var agent *engine.AgentEngine
	wrappedTools := f.wrapSessionTools(ctx, sessionID, userID, toolPolicy,
		func(tools []types.Tool) { agent.AddTools(tools) },
		func() types.MemoryProvider { return agent.GetMemory() },
	)

	// The compaction observer needs the session, which is created after the
	// engine. Capture a late-bound pointer: the observer only fires while a
	// turn runs, which can only happen after Session.Start below.
	var sess *session.Session
	agent, err = engine.NewAgentEngine(f.llmProvider, engine.Options{
		Config:       agentConfig,
		Tools:        wrappedTools,
		Memory:       memory,
		Hooks:        f.hooks,
		ToolPipeline: f.toolPipeline,
		SessionID:    sessionID,
		Compaction:   compactionOpts,
		Callbacks: engine.Callbacks{
			Tracer: traceRec,
			// 自动压缩（threshold/compact_after_turns）完成后把结果转成 session
			// 事件，宿主可以据此展示“上下文已压缩”提示；手动 CompactMemory 不走这里。
			CompactionObserver: func(reason string, result engine.CompactResult) {
				if sess != nil {
					sess.NotifyCompaction(reason, result)
				}
			},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("create agent engine: %w", err)
	}

	var toolSchemas []map[string]interface{}
	for _, t := range wrappedTools {
		toolSchemas = append(toolSchemas, t.Schema())
	}

	plannerHelper := session.NewPlannerHelper(
		f.config.PlannerMode.Enabled,
		f.config.PlannerMode.PromptPlan,
		f.config.PlannerMode.AutoApprove,
		f.llmProvider,
		toolSchemas,
	)

	// S4/B2（评审 RECOMMENDED-1 灰度开关）：WakeOnCompletion=true 才构造唤醒适配器。
	// 默认 false → NoWakeSource（nil 行为，不动调度）。唯一动 Session.run 的一刀。
	var wake session.WakeSource = session.NoWakeSource()
	if f.config.Subagent.WakeOnCompletion {
		if mb := f.sessionMailboxes[sessionID]; mb != nil {
			wake = newSessionWakeSource(mb, f.config.Subagent.CompletionMaxRunes)
			f.sessionWakes[sessionID] = wake.(*sessionWakeSource)
		}
	}

	// Per-session background-shell manager: jobs started by this session's
	// command tool belong to this session and must die with it. The manager is
	// installed on the session context so the process-wide runtime tools
	// resolve it per call instead of sharing one global manager.
	bgManager := shell.NewBackgroundShellManager()
	f.sessionBgManagers[sessionID] = bgManager

	sess = session.NewSession(session.SessionOptions{
		ID:      sessionID,
		Agent:   agent,
		Factory: f,
		Ctx:     shell.WithBackgroundShellManager(ctx, bgManager),
		Config:  cfg,
		Planner: plannerHelper,
		Budget:  f.budget,
		Wake:    wake,
	})

	// context-trace: orchestration events (planner/approval/question/subagent)
	// flow to the recorder via the session observer (design §3.3).
	// Uses the locally captured recorder: the map is guarded by traceMu (leaf),
	// not by f.mu, so it must not be read directly under f.mu.
	if traceRec != nil {
		sess.Subscribe(session.ObserverFunc(func(ev *session.Event) {
			if ev == nil {
				return
			}
			traceRec.Record(hooks.TraceEvent{Type: sessionTrace.EventOrchestration, Payload: ev})
		}))
	}

	f.registerSession(sess, sessionID)

	sess.Start()

	return sess, nil
}

// composeSystemPrompt is the single place that assembles the system prompt for
// a new session. Keeping it separate from CreateSession makes the ordering
// testable without constructing a full engine.
//
// Order: base (or SYSTEM.md) → APPEND_SYSTEM.md → context files → session
// extra. The skill index is appended later by AgentConfig.SystemPromptProvider
// on every request, so reloads stay visible to active sessions. Context files
// already present verbatim in the base are skipped, so a host that also
// injected AGENTS.md via hostconfig does not get duplicates.
func (f *sessionFactory) composeSystemPrompt(extra string) string {
	return f.composeSystemPromptWithBase(extra, "", false)
}

// composeSystemPromptWithBase is composeSystemPrompt with an optional
// per-session base override (WithSessionSystemPrompt). When hasBase is true the
// override replaces the normal base (Config.SystemPrompt or the home SYSTEM.md
// prompt); APPEND_SYSTEM.md, context files, and extra are still appended.
func (f *sessionFactory) composeSystemPromptWithBase(extra, baseOverride string, hasBase bool) string {
	base := f.config.SystemPrompt
	appendPrompt := ""
	if f.home != nil {
		if p := f.home.SystemPrompt(); p != "" {
			base = p
		}
		appendPrompt = f.home.AppendSystemPrompt()
	}
	if hasBase {
		base = baseOverride
	}

	var b strings.Builder
	b.WriteString(base)
	if appendPrompt != "" {
		b.WriteString("\n\n")
		b.WriteString(appendPrompt)
	}
	if f.home != nil {
		b.WriteString(homecfg.RenderContext(f.home.ContextFiles(), b.String()))
	}
	if extra = strings.TrimSpace(extra); extra != "" {
		b.WriteString("\n\n# 本次会话的额外要求\n")
		b.WriteString(extra)
	}
	if len(f.cortexSkills) > 0 {
		b.WriteString(agentskills.BuildSystemPromptInjectionWithTriggers(f.cortexSkills))
	}
	return b.String()
}

// buildSessionSystemPrompt composes the session system prompt and resolves the
// user id used by long-term memory tools and the L1 prompt layer.
func (f *sessionFactory) buildSessionSystemPrompt(ctx context.Context, cfg *session.Config, basePrompt string, hasBasePrompt bool, sessionID string) (string, string) {
	// 会话级追加提示词（WithExtraSystemPrompt）在 composeSystemPrompt 中处理：
	// 顺序为 SYSTEM/APPEND → context 文件 → 会话额外要求。技能索引只含元数据，
	// 由 SystemPromptProvider 在每次 LLM 请求时追加在末尾（见
	// session/factory/skills.go），因此 ReloadSkills 后活跃会话下一轮就能看到新目录。
	systemPrompt := f.composeSystemPromptWithBase(cfg.ExtraSystemPrompt, basePrompt, hasBasePrompt)
	// 长期记忆 user 全局合并（P3.2）：
	//   - UserMergeEnabled=true 时，把 session 归属到 user（WithUserID > DefaultUserID
	//     > "default"），写 metadata 'user_id'（INSERT OR IGNORE 固化）；失败仅记日志，
	//     不影响会话（评审 R8：不吞错，记日志便于排查双源漂移）。
	//   - 工具/L1 的 uid 一律读 metadata.user_id（SessionUserID / UserIDForSession
	//     单一事实源，评审 B3 修法），未开启或读不到时回退 sessionID（per-session
	//     语义不变）。
	userID := ""
	if f.longTermMem != nil && f.config.LongTermMemory.UserMergeEnabled {
		resolved := sessionMem.ResolveUserID(cfg.UserID, f.config.LongTermMemory.DefaultUserID)
		if err := f.longTermMem.SetSessionUser(ctx, sessionID, resolved); err != nil {
			logger.Warn("[session] set session user",
				slog.String("session_id", sessionID),
				slog.String("user_id", resolved),
				slog.String("error", err.Error()))
		}
		userID = f.longTermMem.SessionUserID(ctx, sessionID)
	}

	// 长期记忆 L1 分层披露：session 级快照，CreateSession 时计算一次，
	// 不随 turn 刷新（评审 R7）。uid = userID（user 全局合并）或 sessionID
	// （per-session，UserMergeEnabled=false 时 userID 为空）。
	if f.longTermMem != nil {
		l1UID := userID
		if l1UID == "" {
			l1UID = sessionID
		}
		if l1 := f.longTermMem.BuildLayeredPrompt(ctx, l1UID); l1 != "" {
			systemPrompt += "\n\n" + l1
		}
	}
	return systemPrompt, userID
}

// configureSessionAgent copies factory settings onto the agent config and
// returns the memory compression threshold derived from config.
func (f *sessionFactory) configureSessionAgent(agentConfig *types.AgentConfig, systemPrompt, sessionID string) int {
	// 技能索引：仅 name/description/location + 约束元数据；正文由 "skill" 工具
	// 按需读取。Provider 在每次请求时重新渲染，目录变更不需要重建会话。
	agentConfig.SystemMessage = systemPrompt
	// The legacy no-arg provider stays installed for callers without a session
	// id (token estimation); the session-aware provider, when a filter is
	// configured, takes precedence in the engine and renders the filtered view.
	agentConfig.SystemPromptProvider = f.skillIndexPrompt
	if f.sessionSkillFilter != nil {
		agentConfig.SystemPromptProviderWithSession = f.skillIndexPromptForSession
	}
	agentConfig.MaxIterations = f.config.MaxIterations
	agentConfig.MaxToolCallsPerRound = f.config.MaxToolCallsPerRound
	agentConfig.Timeout = f.config.Timeout
	agentConfig.ToolExecutionTimeout = f.config.ToolExecutionTimeout
	// 工具结果喂给模型前的默认长度：engine 的兜底是
	// types.MaxTruncationLength(2048)，对 API/JSON/文件输出远远不够。
	// 与 pipeline sanitize 共用同一预算（默认 120KB）。
	agentConfig.DefaultToolResultMaxLen = pipelineTruncationBudget(f.config)
	agentConfig.ToolTimeouts = cloneToolTimeouts(f.config.ToolTimeouts)
	// 评审 BLOCKER-3：wait_agent 内部默认 30s，engine 外壳必须配得更高，否则
	// engine ToolExecutionTimeout(60s)/ToolTimeouts 先 cancel → 父代理拿 tool error
	// 而非 {timed_out:true} 信封。这里抬高外壳到 200s（wait 内部 30s 先返回）。
	if agentConfig.ToolTimeouts == nil {
		agentConfig.ToolTimeouts = make(map[string]time.Duration)
	}
	if _, ok := agentConfig.ToolTimeouts["wait_agent"]; !ok {
		agentConfig.ToolTimeouts["wait_agent"] = sessionAgent.WaitAgentToolShellTimeout
	}
	agentConfig.ToolTimeoutCalculator = f.config.ToolTimeoutCalculator
	agentConfig.DoomLoopThreshold = f.config.LoopDetection.MaxRepeats
	agentConfig.Temperature = f.config.Temperature
	agentConfig.MaxCompletionTokens = f.config.MaxTokens
	agentConfig.TopP = f.config.TopP
	agentConfig.MaxBudgetTokens = f.config.Memory.MaxBudgetTokens
	agentConfig.AutoCompact = f.config.Memory.AutoCompact
	agentConfig.AutoCompactTriggerTokens = f.config.Memory.CompactTriggerTokens
	agentConfig.CompactAfterTurns = f.config.Memory.CompactAfterTurns
	agentConfig.CompactionPrefix = f.config.Memory.CompactionPrefix
	agentConfig.CacheAnchorTokens = f.config.Memory.CacheAnchorTokens
	agentConfig.PromptCaching = f.config.PromptCaching.Enabled
	agentConfig.ToolParallelismLimit = f.config.Tools.MaxToolParallelism
	if agentConfig.ToolParallelismLimit <= 0 && f.config.MaxToolCallsPerRound > 0 {
		// MaxToolCallsPerRound is documented as a concurrency bound. Use it as
		// the execute-parallelism limit when no explicit tool parallelism is set.
		agentConfig.ToolParallelismLimit = f.config.MaxToolCallsPerRound
	}
	agentConfig.StreamBufferSize = f.config.Tools.StreamBufferSize
	sid := sessionID
	agentConfig.RemainPromptTokens = func() int {
		if !f.config.Budget.Enabled || f.config.Budget.MaxTokens <= 0 {
			return -1
		}
		st := f.budget.GetState(sid)
		r := st.MaxTokens - st.UsedTokens
		if r < 0 {
			return 0
		}
		return r
	}
	compressTh := f.config.Memory.CompressThreshold
	if compressTh <= 0 && f.config.Budget.MaxToolCalls > 0 {
		compressTh = f.config.Budget.MaxToolCalls / 2
	}
	if compressTh <= 0 {
		compressTh = types.NewAgentConfig().MemoryCompressThreshold
	}
	agentConfig.EnableMemoryCompress = f.config.Memory.EnableCompress
	agentConfig.MemoryCompressThreshold = compressTh
	return compressTh
}

// buildCompactionOptions wires prefix-preserving compaction (P3.1) for the
// engine under construction. The summary generator is injected here, by the
// constructor, so agent/engine never imports session/chatstore (review
// BLOCKER B1). P3.4 swaps in LLM summaries by replacing the closure; the
// engine-side interface (func(existingSummary, mid)) is unchanged (R3).
//
// EnableLLMCompress additionally installs LLMSummaryGenerator: the middle
// segment is summarized by the model, cached and reused by the engine (one
// call per unchanged prefix), and falls back to the deterministic generator on
// failure/timeout. The summary call reuses the session's llmProvider with its
// own 60s cap so it cannot stall the turn (the turn ctx wins when shorter).
func (f *sessionFactory) buildCompactionOptions(agentConfig *types.AgentConfig) *engine.CompactionOptions {
	if agentConfig == nil || !agentConfig.CompactionPrefix {
		return nil
	}
	opts := &engine.CompactionOptions{
		SummaryGenerator: func(existingSummary string, mid []types.Message) string {
			return chatstore.DeterministicCompact(existingSummary, mid, chatstore.DefaultCompactConfig())
		},
	}
	if f.config.Memory.EnableLLMCompress && f.llmProvider != nil {
		adapter := chatstore.NewLLMSummaryAdapter(f.llmProvider)
		opts.LLMSummaryGenerator = func(ctx context.Context, existingSummary string, mid []types.Message) (string, error) {
			msgs := make([]chatstore.Message, 0, len(mid)+1)
			if strings.TrimSpace(existingSummary) != "" {
				msgs = append(msgs, chatstore.Message{
					Role:    "system",
					Content: "Previous Summary:\n" + existingSummary,
				})
			}
			msgs = append(msgs, mid...)
			sumCtx, cancel := context.WithTimeout(ctx, compactionSummaryTimeout)
			defer cancel()
			return adapter.GenerateSummary(sumCtx, msgs)
		}
	}
	return opts
}

// newTraceRecorder builds and registers the session trace recorder when
// tracing is enabled, returning it for orchestration-event subscription and
// for injection into the engine's Options. A recorder failure (unwritable
// disk) is logged and tracing is disabled instead of blocking session
// creation.
//
// Lock boundary: the caller holds f.mu, so this must not touch it; session
// tracers are guarded by the leaf traceMu.
func (f *sessionFactory) newTraceRecorder(sessionID string) hooks.Tracer {
	if !f.config.Trace.Enabled {
		return nil
	}
	traceCfg := sessionTrace.DefaultConfig()
	traceCfg.Dir = f.config.Trace.Dir
	if traceCfg.Dir == "" {
		traceCfg.Dir = defaultTraceDir(f.config)
	}
	traceCfg.QueueSize = f.config.Trace.QueueSize
	if f.config.Trace.FlushIntervalMs > 0 {
		traceCfg.FlushInterval = time.Duration(f.config.Trace.FlushIntervalMs) * time.Millisecond
	}
	traceCfg.CaptureFullMessages = f.config.Trace.CaptureFullMessages
	traceCfg.CaptureFullToolOutput = f.config.Trace.CaptureFullToolOutput
	traceCfg.CaptureChunks = f.config.Trace.CaptureChunks

	rec, err := sessionTrace.NewRecorder(traceCfg.Dir, sessionID, traceCfg)
	if err != nil {
		logger.Warn("[session] Trace enabled but recorder failed; disabling", slog.String("error", err.Error()))
		return nil
	}

	f.traceMu.Lock()
	f.sessionTracers[sessionID] = rec
	f.traceMu.Unlock()
	// context-trace（评审 B3）：同步给 subagent manager，子代理事件落父 session trace。
	if f.subagentManager != nil {
		f.subagentManager.SetSessionTracer(sessionID, rec)
	}
	logger.Info("[session] Trace recorder enabled", slog.String("session_id", sessionID), slog.String("dir", traceCfg.Dir))
	return rec
}

// buildSessionMemory builds the transcript source-of-truth or chatstore memory
// provider handed to the engine through Options.Memory. It returns an error
// only for the source-of-truth path: silently falling back to chatstore there
// would violate the single-writer contract.
//
// Lock boundary: the caller holds f.mu.
func (f *sessionFactory) buildSessionMemory(ctx context.Context, sessionID string, compressTh int) (types.MemoryProvider, error) {
	// P7-A：transcript source-of-truth（灰度）。开启时 JSONL 是会话唯一的记忆
	// 真相源：写入直接 append，读取用 BuildContext 重建；不构造 chatstore，也
	// 不启动 live mirror（同一文件只允许一个写者）。WithMemoryProvider 注入的
	// provider 在该模式下不参与（单源优先）。打开失败显式返回错误而不是静默
	// 回退，避免“声称 SoT 却在读 chatstore”。
	if f.config.Transcript.SourceOfTruth {
		src, srcErr := transcript.OpenProvider(
			f.transcripts.Dir(), sessionID, f.config.WorkspaceRoot,
			f.config.Memory.MaxHistoryMessages,
		)
		if srcErr != nil {
			return nil, fmt.Errorf("transcript source of truth: %w", srcErr)
		}
		if regErr := f.transcripts.RegisterSource(sessionID, src); regErr != nil {
			_ = src.Close()
			return nil, regErr
		}
		logger.Info("[session] Transcript source of truth enabled",
			slog.String("session_id", sessionID),
			slog.String("path", src.Path()))
		return memadapter.NewDirect(src), nil
	}
	if f.memoryProvider == nil && f.config.Memory.MaxHistoryMessages <= 0 && !f.config.Memory.EnableCompress {
		return nil, nil
	}

	memConfig := &chatstore.Config{
		MaxHistoryMessages:      f.config.Memory.MaxHistoryMessages,
		EnableMemoryCompress:    f.config.Memory.EnableCompress,
		MemoryCompressThreshold: compressTh,
		KeepRecentCount:         f.config.Memory.KeepRecentCount,
		PersistDirectory:        f.config.Memory.PersistDirectory,
		SQLiteFile:              f.config.Memory.PersistFileName,
	}

	// 评审 B2/§5.3：EnableLLMCompress 时压缩统一由 Hybrid/engine 驱动，关底层
	// provider 的自触发（InMemory.compressAsync / SQLite.compressAsync），避免
	// DeterministicCompact 与 Hybrid.Compress 竞争写 metadata/删行。
	// 注意 memConfig 是共享指针：Hybrid.AddMessage 的自触发同样被关闭 → 压缩只走
	// engine 路径（A5 选项二，评审 R4）。
	if f.config.Memory.EnableLLMCompress {
		memConfig.EnableMemoryCompress = false
	}

	var memProvider chatstore.Provider
	var err error

	if f.memoryProvider != nil {
		// WithMemoryProvider 注入：跳过 NewSQLite/NewInMemory 构造，
		// Memory.Type / Memory.PersistEnabled 对该 factory 失效。
		memProvider = f.memoryProvider
		logger.Info("[session] Using injected memory provider", slog.String("session_id", sessionID))
	} else if f.config.Memory.Type == "sqlite" || f.config.Memory.PersistEnabled {
		memProvider, err = chatstore.NewSQLite(sessionID, memConfig)
		if err != nil {
			logger.Warn("[session] Failed to create SQLite memory, falling back to in-memory", slog.String("error", err.Error()))
			memProvider = chatstore.NewInMemory(sessionID, memConfig)
		} else {
			logger.Info("[session] SQLite memory enabled", slog.String("session_id", sessionID))
		}
	} else {
		memProvider = chatstore.NewInMemory(sessionID, memConfig)
	}

	if f.config.Memory.EnableLLMCompress {
		var lsm chatstore.LLMProvider
		if f.llmProvider != nil {
			lsm = chatstore.NewLLMSummaryAdapter(f.llmProvider)
		}
		memProvider = chatstore.NewHybrid(sessionID, memProvider, lsm, memConfig)
		logger.Info("[session] Hybrid memory wrapper enabled",
			slog.String("session_id", sessionID),
			slog.Bool("llm_summary", lsm != nil))
	}

	logger.Info("[session] Memory enabled",
		slog.String("session_id", sessionID),
		slog.Int("max_history", f.config.Memory.MaxHistoryMessages),
		slog.String("type", f.config.Memory.Type))
	return memadapter.New(memProvider), nil
}

// ExportSessionTranscript writes the session's current chat history as a new
// JSONL transcript and returns its path. The export is a point-in-time copy:
// it reads through the session's MemoryProvider, not the live engine.
func (f *sessionFactory) ExportSessionTranscript(ctx context.Context, sessionID string) (string, error) {
	if strings.TrimSpace(sessionID) == "" {
		return "", errors.New("export transcript: empty session id")
	}
	s := f.GetSession(sessionID)
	if s == nil {
		return "", fmt.Errorf("export transcript: session %q not found", sessionID)
	}
	mem := s.GetMemory()
	if mem == nil {
		return "", fmt.Errorf("export transcript: session %q has no memory provider", sessionID)
	}
	return f.transcripts.Export(ctx, sessionID, mem)
}

// ImportSessionTranscript rebuilds the model-visible messages from a JSONL
// transcript. It is read-only and does not attach the transcript to a session.
func (f *sessionFactory) ImportSessionTranscript(ctx context.Context, path string) ([]types.Message, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("import transcript: empty path")
	}
	return transcript.Import(ctx, path)
}

// wrapSessionTools builds the model-visible tool list for a session: visible
// tools, long-term memory tools, host session tools, subagent tools and
// tool_search, each wrapped with the session's permission/approval/limiter
// chain. Deferred tools are pre-wrapped into the session cache but not
// registered until tool_search discovers them.
//
// inject adds tools to the engine at runtime (tool_search discovery) and
// parentMemory reads the engine's memory for the delegate tool. Both are
// late-bound closures: they run during Execute, after the engine exists.
//
// Lock boundary: the caller holds f.mu; only the leaf discoverMu is taken here.
func (f *sessionFactory) wrapSessionTools(ctx context.Context, sessionID, userID string, toolPolicy *SessionToolPolicy, inject func([]types.Tool), parentMemory func() types.MemoryProvider) []types.Tool {
	// E1：注册与模型可见性解耦。初始工具列表只取 Direct 工具；Deferred 工具
	// 预包装入 session 级缓存，靠 tool_search 发现后注入（E2）。GetAll() 保持
	// 原语义（全部工具）供 subagent 分发/调试。
	allTools := f.tools.GetAllVisible()

	logger.Info("[session] Total tools in registry", slog.Int("count", len(allTools)))
	evaluator := f.newSessionEvaluator(toolPolicy)
	senderAdapter := &toolEventSenderAdapter{sender: f.streamSender}
	var wrappedTools []types.Tool
	needApproval := make(map[string]bool)

	// 阶段 2：Deferred 工具预包装（§2.4「包装提前 + 注册延后」）。
	// wrapSessionTool 需要 sessionID/approvalStore/senderAdapter/needApproval，
	// 构造期一次完成；运行中不重新 wrap。权限 Deny 的直接跳过。
	if f.config.Tools.ToolSearchEnabled {
		f.discoverMu.Lock()
		if _, ok := f.sessionDeferredTools[sessionID]; !ok {
			f.sessionDeferredTools[sessionID] = make(map[string]types.Tool)
		}
		if _, ok := f.sessionDiscoveredTools[sessionID]; !ok {
			f.sessionDiscoveredTools[sessionID] = nil
		}
		f.discoverMu.Unlock()

		for _, t := range f.tools.GetDeferred() {
			name := t.Name()
			action := evaluator.Evaluate(name, nil)
			if action == permission.ActionDeny {
				logger.Info("[session] Deferred tool denied by permission", slog.String("tool", name))
				continue
			}
			if action == permission.ActionAsk {
				needApproval[name] = true
			}
			wrapped := f.wrapSessionTool(t, sessionID, senderAdapter, needApproval)
			f.discoverMu.Lock()
			f.sessionDeferredTools[sessionID][name] = wrapped
			f.discoverMu.Unlock()
			logger.Info("[session] Deferred tool pre-wrapped for search", slog.String("tool", name))
		}
	}

	// 长期记忆工具：与 f.longTermMem.Manager() 复用同一进程内单例，不会开第二个连接。
	// uid = userID（user 全局合并，metadata 单一事实源）或回退 sessionID。
	if f.longTermMem != nil {
		ltmTools := f.longTermMem.MemoryToolsForSession(sessionID,
			sessionMem.WithToolNameOverride("memory"),
			sessionMem.WithUserID(userID))
		allTools = append(allTools, ltmTools...)
		logger.Info("[session] Added long-term memory tools", slog.Int("count", len(ltmTools)))
	}

	for _, t := range allTools {
		name := t.Name()
		action := evaluator.Evaluate(name, nil)
		if action == permission.ActionDeny {
			logger.Info("[session] Tool denied by permission", slog.String("tool", name))
			continue
		}
		if action == permission.ActionAsk {
			needApproval[name] = true
		}
		logger.Info("[session] Adding tool", slog.String("tool", name), slog.String("permission", string(action)))
		wrappedTools = append(wrappedTools, f.wrapSessionTool(t, sessionID, senderAdapter, needApproval))
	}

	if f.sessionToolsProvider != nil {
		for _, t := range f.sessionToolsProvider(sessionID) {
			if t == nil {
				continue
			}
			name := t.Name()
			action := evaluator.Evaluate(name, nil)
			if action == permission.ActionDeny {
				logger.Info("[session] Tool denied by permission", slog.String("tool", name))
				continue
			}
			if action == permission.ActionAsk {
				needApproval[name] = true
			}
			logger.Info("[session] Adding tool", slog.String("tool", name), slog.String("permission", string(action)))
			wrappedTools = append(wrappedTools, f.wrapSessionTool(t, sessionID, senderAdapter, needApproval))
		}
	}

	if f.subagentManager != nil {
		delegateTool := sessionAgent.NewSubagentTool(f.subagentManager).WithSessionID(sessionID)
		registerDelegate := types.Tool(delegateTool)
		if f.config.Subagent.ReplayToParentMemory {
			registerDelegate = newDelegateParentMemoryTool(delegateTool, sessionID, parentMemory)
		}
		// Subagent delegate is never approval-gated; apply limiter + nonFatal so
		// oversized results and errors behave like every other session tool.
		wrapped := sessionTools.WrapToolResultLimiter(registerDelegate, f.config.Tools.ResultLimiterMaxBytes, f.config.Tools.ResultLimiterMaxStringBytes)
		wrapped = sessionTools.WrapNonFatalTool(wrapped)
		wrapped = sessionTools.WrapLoopDetection(wrapped, sessionID, f.loopDetector, senderAdapter)
		wrappedTools = append(wrappedTools, wrapped)
		logger.Info("[session] Adding tool", slog.String("tool", registerDelegate.Name()))

		// —— S3：spawn_agent / wait_agent 工具族（subagent-s3s4 §3/§5.2）——
		// 每 session 一个 mailbox，工具用闭包注入（不持 session 状态，实例可复用）。
		mb := sessionAgent.NewMailbox(sessionAgent.DefaultMailboxCap, 0)
		f.sessionMailboxes[sessionID] = mb

		spawnTool := sessionAgent.NewSpawnAgentTool(f.subagentManager,
			func() *sessionAgent.Mailbox { return f.sessionMailbox(sessionID) },
			func() sessionAgent.AgentPath { return sessionAgent.RootAgentPath() },
			func() string { return sessionID })
		waitTool := sessionAgent.NewWaitAgentTool(f.subagentManager,
			func() *sessionAgent.Mailbox { return f.sessionMailbox(sessionID) },
			sessionAgent.DefaultWaitAgentTimeout)

		registerSpawn := types.Tool(spawnTool)
		registerWait := types.Tool(waitTool)
		// 与 delegate 同包装链：limiter + nonFatal（wait 的 {timed_out} 信封是正常结果，
		// nonFatal 不会吞；spawn 的 {task_id} 同理）。
		for _, t := range []types.Tool{registerSpawn, registerWait} {
			wrapped := sessionTools.WrapToolResultLimiter(t, f.config.Tools.ResultLimiterMaxBytes, f.config.Tools.ResultLimiterMaxStringBytes)
			wrapped = sessionTools.WrapNonFatalTool(wrapped)
			wrapped = sessionTools.WrapLoopDetection(wrapped, sessionID, f.loopDetector, senderAdapter)
			wrappedTools = append(wrappedTools, wrapped)
			logger.Info("[session] Adding tool", slog.String("tool", t.Name()))
		}
	}

	logger.Info("[session] Total tools added to agent", slog.Int("count", len(wrappedTools)))

	// —— E2：注入 tool_search 并接线 discover 闭包（机制 A，评审 BLOCKER B1）——
	// Execute 内直接 AddTools 注入（语义内聚），不依赖 tool_result 分支。
	// discover 幂等（命中即 delete）+ discoverMu 保护（评审 BLOCKER B2）。
	if f.config.Tools.ToolSearchEnabled {
		toolSearch := runtimeTools.NewToolSearchTool(runtimeTools.NewToolSearchIndex(f.tools.GetDeferred()))
		toolSearch.SetDiscover(func(ctx context.Context, name string) error {
			// 机制 A（评审 BLOCKER B1）：Execute 内直接注入，语义内聚。
			return f.discoverTool(sessionID, name, inject)
		})

		action := evaluator.Evaluate(toolSearch.Name(), nil)
		if action != permission.ActionDeny {
			wrappedTools = append(wrappedTools, f.wrapSessionTool(toolSearch, sessionID, senderAdapter, needApproval))
			logger.Info("[session] Adding tool_search tool")
		}
	}

	return wrappedTools
}

// registerSession records the session and wires the pre-start observers:
// extension events, approval emission, and live transcript mirroring. All
// observers must be attached before Session.Start so they cannot miss the
// session_start event or the first turn's completion.
//
// Lock boundary: the caller holds f.mu.
func (f *sessionFactory) registerSession(sess *session.Session, sessionID string) {
	f.sessions[sessionID] = sess

	// P6-C：in-process extension 事件桥。订阅须在 Start 之前完成，session_start
	// 在 CreateSession 内同步派发（notification-only，handler 错误由 registry 隔离）。
	f.attachExtensionEvents(sess, sessionID)

	// 审批请求要能传到上层：注册「本会话的审批请求」发射器。
	// 没有它，ApprovalStore 只会把请求交给 sender 回调（自动策略立刻答复），
	// 而上层协议层（Dojo 的 WS）无从得知——用户永远看不到审批卡。
	f.approvalStore.SetSessionEmitter(sessionID, func(requestID, toolName, arguments string) {
		sess.EmitApprovalRequest(requestID, toolName, arguments)
	})

	// Transcript 实时双写（P5-A）：订阅须在 Start 之前完成，否则首个 turn 的
	// Done 可能先于订阅到达。Enabled=false 时无任何开销。
	// P7-A：source-of-truth 已有唯一写者直接写同一文件；再开 mirror 会撞 flock
	// 并重复追加，因此该模式下跳过。
	if !f.config.Transcript.SourceOfTruth {
		f.transcripts.StartLive(sess, sessionID)
	}
}
