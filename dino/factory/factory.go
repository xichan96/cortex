package factory

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/xichan96/cortex/agent/approval"
	"github.com/xichan96/cortex/agent/engine"
	"github.com/xichan96/cortex/agent/extensions"
	"github.com/xichan96/cortex/agent/hooks"
	"github.com/xichan96/cortex/agent/pipeline"
	agentproviders "github.com/xichan96/cortex/agent/providers"
	agentskills "github.com/xichan96/cortex/agent/skills"
	agentTools "github.com/xichan96/cortex/agent/tools/builtin/fs"
	runtimeTools "github.com/xichan96/cortex/agent/tools/builtin/runtime"
	"github.com/xichan96/cortex/agent/types"
	agentutils "github.com/xichan96/cortex/agent/utils"
	dinoAgent "github.com/xichan96/cortex/dino/agent"
	"github.com/xichan96/cortex/dino/chatstore"
	dinoMem "github.com/xichan96/cortex/dino/mem"
	"github.com/xichan96/cortex/dino/permission"
	"github.com/xichan96/cortex/dino/session"
	dinoTools "github.com/xichan96/cortex/dino/tools"
	dinoTrace "github.com/xichan96/cortex/dino/trace"
	"github.com/xichan96/cortex/pkg/logger"
	"github.com/xichan96/cortex/pkg/shell"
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

		if !inQuote && (c == '"' || c == '\'') {
			inQuote = true
			quoteChar = c
		} else if inQuote && c == quoteChar {
			inQuote = false
		} else if !inQuote && c == ' ' {
			if current.Len() > 0 {
				args = append(args, current.String())
				current.Reset()
			}
		} else {
			current.WriteRune(c)
		}
	}

	if current.Len() > 0 {
		args = append(args, current.String())
	}

	return args
}

type Budget = agentutils.Budget
type Cost = agentutils.Cost
type BudgetRequest = agentutils.BudgetRequest
type BudgetResult = agentutils.BudgetResult
type BudgetState = agentutils.BudgetState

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

type memoryAdapter struct {
	provider chatstore.Provider
	// direct is set in P7-A transcript source-of-truth mode: the JSONL
	// transcript is the only memory backend. Reads and lifecycle calls
	// delegate to it and SaveContext writes land in it; provider is ignored.
	// nil keeps the legacy chatstore path byte-for-byte unchanged.
	direct types.MemoryProvider
}

// addMessage routes a message to whichever backend this adapter wraps.
func (m *memoryAdapter) addMessage(ctx context.Context, msg types.Message) error {
	if m.direct != nil {
		w, ok := m.direct.(interface {
			AddMessage(context.Context, types.Message) error
		})
		if !ok {
			return fmt.Errorf("memory provider %T does not support AddMessage", m.direct)
		}
		return w.AddMessage(ctx, msg)
	}
	return m.provider.AddMessage(ctx, chatstore.Message{
		Role:       msg.Role,
		Content:    msg.Content,
		Name:       msg.Name,
		Parts:      msg.Parts,
		ToolCalls:  msg.ToolCalls,
		ToolCallID: msg.ToolCallID,
	})
}

type memProvSaver struct {
	m *memoryAdapter
}

func (s *memProvSaver) AddMessage(ctx context.Context, msg types.Message) error {
	return s.m.addMessage(ctx, msg)
}

func (m *memoryAdapter) LoadMemoryVariables(ctx context.Context) (map[string]interface{}, error) {
	return nil, nil
}

func (m *memoryAdapter) SaveContext(ctx context.Context, input, output map[string]interface{}) error {
	if input != nil {
		if inputMsg, ok := input["input"].(string); ok {
			role, _ := input["role"].(string)
			if role == "" {
				role = "user"
			}
			parts, _ := input["parts"].([]types.MessagePart)
			if len(parts) > 0 {
				sp, serr := types.SerializeMessageParts(parts)
				if serr != nil {
					logger.Warn("[memoryAdapter] serialize parts", slog.String("error", serr.Error()))
					sp = "[]"
				}
				var wrap struct {
					Input string          `json:"input"`
					Role  string          `json:"role,omitempty"`
					Parts json.RawMessage `json:"parts,omitempty"`
				}
				wrap.Input = inputMsg
				wrap.Role = role
				if sp != "" {
					wrap.Parts = json.RawMessage(sp)
				}
				inputJSON, err := json.Marshal(wrap)
				if err != nil {
					logger.Warn("[memoryAdapter] failed to marshal input", slog.String("error", err.Error()))
					inputJSON = []byte(fmt.Sprintf("%v", input))
				}
				if err := m.addMessage(ctx, types.Message{
					Role:    role,
					Content: fmt.Sprintf("Input: %s", string(inputJSON)),
				}); err != nil {
					return err
				}
			} else {
				msg := types.Message{Role: role, Content: inputMsg}
				if err := m.addMessage(ctx, msg); err != nil {
					return err
				}
			}
		} else {
			var role string
			if r, ok := input["role"].(string); ok {
				role = r
			} else {
				role = "user"
			}
			inputJSON, err := json.Marshal(input)
			if err != nil {
				logger.Warn("[memoryAdapter] failed to marshal input", slog.String("error", err.Error()))
				inputJSON = []byte(fmt.Sprintf("%v", input))
			}
			if err := m.addMessage(ctx, types.Message{
				Role:    role,
				Content: fmt.Sprintf("Input: %s", string(inputJSON)),
			}); err != nil {
				return err
			}
		}
	}
	if output == nil {
		return nil
	}
	return agentproviders.SaveOutputWithToolSteps(ctx, &memProvSaver{m: m}, output)
}

func (m *memoryAdapter) Clear(ctx context.Context) error {
	if m.direct != nil {
		return m.direct.Clear(ctx)
	}
	return m.provider.Clear(ctx)
}

// GetSummary 转发到 chatstore.Provider.GetSummary（压缩摘要注入）。
// 不加到 MemoryProvider 接口体（避免破坏 agent/providers 其它实现），
// 由 engine 在 prepareMessages 用类型断言探测（评审 R3）。
//
// 评审 B1 单一注入源：Hybrid 活跃（EnableLLMCompress 且底层被 Hybrid 包裹）时，
// 摘要由 Hybrid.GetMessages 尾部注入，此处返回空禁用 engine 头部注入，避免双注入。
// 非 Hybrid 底层（新路径之外的内存/SQLite provider）仍走头部注入。
func (m *memoryAdapter) GetSummary(ctx context.Context) (string, error) {
	if m.direct != nil {
		// Transcript source-of-truth has no summary channel: compaction is a
		// no-op in P7-A, so there is nothing to inject.
		return "", nil
	}
	if h, ok := m.provider.(*chatstore.Hybrid); ok && h.TailSummaryEnabled() {
		return "", nil
	}
	return m.provider.GetSummary(ctx)
}

// CompactSummary forwards the real summary to the engine's manual /compact
// statistics path. Unlike GetSummary it bypasses the B1 suppression below:
// that rule exists to avoid double prompt injection, not to hide the summary
// from statistics.
func (m *memoryAdapter) CompactSummary(ctx context.Context) (string, error) {
	if m.direct != nil {
		return "", nil
	}
	return m.provider.GetSummary(ctx)
}

// LastCompactUsedLLM forwards Hybrid's "LLM vs deterministic fallback" report.
// Non-Hybrid providers and the transcript backend cannot report it, so it stays
// false there.
func (m *memoryAdapter) LastCompactUsedLLM() bool {
	if m.direct != nil {
		return false
	}
	if r, ok := m.provider.(interface{ LastCompactUsedLLM() bool }); ok {
		return r.LastCompactUsedLLM()
	}
	return false
}

func (m *memoryAdapter) GetChatHistory(ctx context.Context) ([]types.Message, error) {
	if m.direct != nil {
		return m.direct.GetChatHistory(ctx)
	}
	msgs, err := m.provider.GetMessages(ctx, 0)
	if err != nil {
		return nil, err
	}
	result := make([]types.Message, len(msgs))
	for i, msg := range msgs {
		result[i] = types.Message{
			Role:       msg.Role,
			Content:    msg.Content,
			Name:       msg.Name,
			Parts:      msg.Parts,
			ToolCalls:  msg.ToolCalls,
			ToolCallID: msg.ToolCallID,
		}
	}
	return result, nil
}

func (m *memoryAdapter) StoredMessageCount(ctx context.Context) (int, error) {
	if m.direct != nil {
		if c, ok := m.direct.(interface {
			StoredMessageCount(context.Context) (int, error)
		}); ok {
			return c.StoredMessageCount(ctx)
		}
		history, err := m.direct.GetChatHistory(ctx)
		if err != nil {
			return 0, err
		}
		return len(history), nil
	}
	return m.provider.StoredMessageCount(ctx)
}

func (m *memoryAdapter) CompressMemory(ctx context.Context, llm types.LLMProvider, maxMessages int) error {
	if m.direct != nil {
		return m.direct.CompressMemory(ctx, llm, maxMessages)
	}
	// llm 已由 engine 传入（agent_execution.go ae.model）；Hybrid 在 factory 构造时已
	// 注入 LLMSummaryAdapter，无需在此二次传递（避免双源）。maxMessages（keepWindow）
	// 留作尾部预算上限的提示——本版沿用 provider 内部 Config + LLMSummaryAdapter 输入
	// 条数上限（评审 R3），不强耦合。
	return m.provider.Compress(ctx)
}

func (m *memoryAdapter) ReplayMessages(ctx context.Context, messages []types.Message) error {
	if m.direct != nil {
		// Prefer the provider's own replay so a transcript rewrite is atomic
		// with respect to its log (Clear + ordered appends).
		if r, ok := m.direct.(types.MemoryReplay); ok {
			return r.ReplayMessages(ctx, messages)
		}
		if err := m.direct.Clear(ctx); err != nil {
			return err
		}
		for _, msg := range messages {
			if err := m.addMessage(ctx, msg); err != nil {
				return err
			}
		}
		return nil
	}
	if err := m.provider.Clear(ctx); err != nil {
		return err
	}
	for _, msg := range messages {
		if err := m.addMessage(ctx, msg); err != nil {
			return err
		}
	}
	return nil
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
			ctx = dinoAgent.WithParentMemory(ctx, &dinoAgent.ParentMemoryContext{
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
	mb       *dinoAgent.Mailbox
	maxRunes int
	dirty    chan struct{}
	subID    string
}

func newSessionWakeSource(mb *dinoAgent.Mailbox, maxRunes int) *sessionWakeSource {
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

type dinoFactory struct {
	config       *Config
	llmProvider  types.LLMProvider
	tools        *dinoTools.Registry
	loopDetector agentutils.LoopDetector
	budget       Budget
	// skillIndex is the metadata-only skill view built by NewDinoFactory.
	// Bodies are read on demand through LoadBody (see dino/factory/skills.go).
	skillIndex *agentskills.Index
	// skillTool is retained so WithSkillObserver can install an observer after
	// factory options are applied (options run after tool construction).
	skillTool *dinoTools.LazySkillTool
	// skillGrants holds allowed-tools pre-approvals when enabled.
	skillGrants   *skillGrantStore
	skillObserver dinoTools.SkillObserver
	// cortexSkills is retained for compatibility with the legacy hook in
	// dino/factory/home.go composeSystemPrompt. NewDinoFactory leaves it empty: the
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
	subagentManager      *dinoAgent.SubagentManager
	mcpManager           *dinoTools.MCPManager
	longTermMem          *dinoMem.LongTermMem // 长期记忆子系统句柄（nil = 未启用）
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
	home *homeEnv

	// toolPipeline is shared by every session (the pipeline is stateless and
	// safe for concurrent use). nil means ToolPipeline.Enabled is false.
	toolPipeline *pipeline.Pipeline
	// commandPolicy is the host-injected Bash command classifier
	// (Config.CommandPolicy or WithCommandPolicy). nil disables it.
	commandPolicy CommandPolicy

	// —— P6-A approval UI bridge ——
	// uiBridge is the host-injected UI bridge (WithUIBridge). Non-nil routes
	// pipeline ask decisions through it; nil keeps the ApprovalStore sender
	// path unchanged.
	uiBridge approval.Bridge
	// approvalAuthorizer is the pipeline authorizer built when
	// ToolPipeline.Authorizer == "approval". It is retained so WithUIBridge can
	// swap its broker: FactoryOptions are applied after the pipeline is built,
	// and no calls can be in flight until NewDinoFactory returns.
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
	// dino/agent 不引根包）。每个 factory 一个实例，避免 GetGlobalBus 多会话串扰。
	bus *Bus
	// notifier 完成通知（mailbox.Put + bus 旁路事件），跨 session 共享一份。
	notifier *dinoAgent.CompletionNotifier
	// sessionMailboxes 每 session 一个 mailbox，key = sessionID。CloseSession Drop + 删除。
	sessionMailboxes map[string]*dinoAgent.Mailbox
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

	// —— Transcript 实时双写（P5-A）——
	// liveTranscripts 每 session 一个 JSONL 写入器，Transcript.Enabled 时构造。
	// transcriptMu 是叶子锁：持有时绝不获取 f.mu（CreateSession/CloseSession
	// 都持 f.mu，反向加锁会死锁）。见 dino/transcript_live.go。
	transcriptMu    sync.Mutex
	liveTranscripts map[string]*liveTranscript
	// transcriptSources 每 session 一个 source-of-truth JSONL provider
	// （Transcript.SourceOfTruth）。与 liveTranscripts 共用 transcriptMu；
	// 两种模式互斥（source-of-truth 时不再启动 mirror）。
	transcriptSources map[string]*transcriptMemoryProvider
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

func (f *dinoFactory) LoopDetector() agentutils.LoopDetector {
	return f.loopDetector
}

func (f *dinoFactory) Budget() Budget {
	return f.budget
}

func (f *dinoFactory) GetLLMProvider() types.LLMProvider {
	return f.llmProvider
}

// LongTermMemory exposes the LTM subsystem (nil when disabled) for host-side
// memory management. The pointer is set once at construction and immutable.
func (f *dinoFactory) LongTermMemory() *dinoMem.LongTermMem {
	return f.longTermMem
}

func (f *dinoFactory) GetPlannerConfig() *PlannerModeConfig {
	c := f.config.PlannerMode
	return &c
}

func (f *dinoFactory) GetSubagentManager() *dinoAgent.SubagentManager {
	return f.subagentManager
}

func (f *dinoFactory) GetMCPManager() *dinoTools.MCPManager {
	return f.mcpManager
}

func (f *dinoFactory) GetAgent(name string) (*dinoAgent.Info, bool) {
	info, exists := dinoAgent.DefaultAgents()[name]
	return info, exists
}

// permissionRuleset is the factory-wide construction point for the session
// permission ruleset. CreateSession (tool exposure filter), the pipeline
// approval authorizer, and GetParentRuleset all share it so the gates cannot
// drift. WithSessionToolPolicy can replace it per session (see
// newSessionEvaluator); GetParentRuleset keeps the factory-wide value because
// subagent tools are not session-scoped.
func (f *dinoFactory) permissionRuleset() permission.Ruleset {
	if len(f.config.Permission) > 0 {
		return permission.Merge(permission.FromConfig(f.config.Permission), permission.DefaultRuleset())
	}
	return permission.Merge(
		permission.FromAllowDenyAsk(f.config.Tools.Denied, f.config.Tools.ApprovalRequired, f.config.Tools.Allowed),
		permission.DefaultRuleset(),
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

// GetParentRuleset 返回父代理权限约束（restrict-only，P2.4）。
// 子代理 filterTools 时与自身权限取交集：仅同时被两边 allow 的工具可用。
func (f *dinoFactory) GetParentRuleset() permission.Ruleset {
	return f.permissionRuleset()
}

func (f *dinoFactory) RecordLoop(sessionID string, action agentutils.LoopDetectAction) {
	f.loopDetector.Record(sessionID, action)
}

func (f *dinoFactory) RecordTokens(ctx context.Context, sessionID string, tokens int) {
	f.budget.RecordTokens(ctx, sessionID, tokens)
}

func (f *dinoFactory) Detect(ctx context.Context, sessionID string, action agentutils.LoopDetectAction) *agentutils.LoopDetectResult {
	return f.loopDetector.Detect(ctx, sessionID, action)
}

type FactoryOption func(*dinoFactory)

func WithStreamEventSender(sender StreamEventSender) FactoryOption {
	return func(f *dinoFactory) {
		f.streamSender = sender
	}
}

func WithApprovalSender(sender ApprovalSender) FactoryOption {
	return func(f *dinoFactory) {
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
func WithUIBridge(b approval.Bridge) FactoryOption {
	return func(f *dinoFactory) {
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

func WithSessionTools(fn func(sessionID string) []types.Tool) FactoryOption {
	return func(f *dinoFactory) {
		f.sessionToolsProvider = fn
	}
}

// WithCommandPolicy installs a host-provided Bash command classifier
// (Config.CommandPolicy does the same at construction time). It complements
// the tool-name permission ruleset with parameter-level decisions and never
// replaces the existing permission/approval gates: deny blocks execution,
// ask defers to the normal approval flow, allow does not skip either gate.
// Passing nil (or not using the option) keeps behavior unchanged.
func WithCommandPolicy(policy CommandPolicy) FactoryOption {
	return func(f *dinoFactory) {
		f.commandPolicy = policy
		// The pipeline approval authorizer is built during construction, before
		// options run; keep its copy in sync so approval mode sees the policy.
		if f.approvalAuthorizer != nil {
			f.approvalAuthorizer.commandPolicy = policy
		}
	}
}

// WithSkillObserver installs a callback for every skill body load (model tool
// call). Explicit /skill:name expansion is host-driven and emits its own
// event. The callback runs inline after the load; keep it non-blocking.
func WithSkillObserver(obs dinoTools.SkillObserver) FactoryOption {
	return func(f *dinoFactory) {
		f.skillObserver = obs
		if f.skillTool != nil {
			f.skillTool.SetObserver(obs)
		}
	}
}

// WithHooks sets lifecycle hooks that will be applied to every session
// created by this factory. This is a convenience alternative to calling
// session.GetAgent().SetHooks() after CreateSession.
func WithHooks(h hooks.Hooks) FactoryOption {
	return func(f *dinoFactory) {
		f.hooks = h
	}
}

// WithMemoryProvider injects a caller-supplied chatstore.Provider into every
// session created by this factory, replacing dino's built-in
// NewSQLite/NewInMemory construction. While injected, Memory.Type and
// Memory.PersistEnabled are ignored for this factory (they no longer select a
// provider); the Memory.* tuning fields still apply. Memory.EnableLLMCompress
// keeps working: dino wraps the injected provider in chatstore.Hybrid, so the
// caller does not need to implement compression itself. The same provider
// instance is shared by all sessions of this factory — callers that need
// per-session isolation must route internally by sessionID.
func WithMemoryProvider(p chatstore.Provider) FactoryOption {
	return func(f *dinoFactory) {
		if p != nil {
			f.memoryProvider = p
		}
	}
}

func NewDinoFactory(cfg *Config, opts ...FactoryOption) (DinoFactory, error) {
	if cfg == nil {
		cfg = DefaultConfig()
	}

	// Resolve the agent-home layout before provider/skill construction so its
	// settings and skill roots participate in the factory's normal resolution.
	homeEnv, err := loadHomeEnv(cfg.Home)
	if err != nil {
		return nil, err
	}
	// Home settings are folded in before validation/provider construction so
	// settings-provided defaults participate like any other config value. The
	// overlay is opt-in and never overrides values the host set explicitly.
	if cfg.Home.ApplySettings {
		for _, d := range applyHomeSettings(cfg, homeEnv) {
			logger.Warn("[DinoFactory] agent home settings", slog.String("diagnostic", d.Error()))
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

	f := &dinoFactory{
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
		sessionMailboxes:       make(map[string]*dinoAgent.Mailbox),
		sessionWakes:           make(map[string]*sessionWakeSource),
		sessionDeferredTools:   make(map[string]map[string]types.Tool),
		sessionDiscoveredTools: make(map[string][]string),
		sessionTracers:         make(map[string]hooks.Tracer),
		extensionEventSinks:    make(map[string]*extensionEventSink),
	}

	f.setupToolPipeline(cfg, approvalTimeout, approvalStore)
	f.setupSubagents(cfg)
	f.setupMCP(cfg)
	f.setupLongTermMemory(cfg)

	for _, opt := range opts {
		opt(f)
	}
	if _, stats := f.renderSkillCatalog(); stats.Degraded {
		logger.Warn("[DinoFactory] skill catalog degraded to fit the prompt budget",
			slog.String("stats", stats.String()))
	}
	f.registerExtensionTools()
	return f, nil
}

// buildSessionResources loads the builtin tool registry and the lazy skill
// index. Skill bodies are read on demand; only metadata is indexed here.
func buildSessionResources(cfg *Config, homeEnv *homeEnv) (*dinoTools.Registry, *agentskills.Index, *dinoTools.LazySkillTool, *skillGrantStore, error) {
	toolRegistry := dinoTools.NewRegistry()
	if err := loadBuiltinTools(toolRegistry, cfg.WorkspaceRoot); err != nil {
		return nil, nil, nil, nil, fmt.Errorf("load builtin tools: %w", err)
	}

	var skillIndex *agentskills.Index
	var skillTool *dinoTools.LazySkillTool
	var skillGrants *skillGrantStore
	if cfg.Skills.PreApproveAllowedTools {
		skillGrants = newSkillGrantStore()
	}
	skillRoots := cfg.Skills.SkillPaths()
	if homeEnv != nil {
		// Home roots come after explicitly configured roots: config wins on a
		// name collision because discovery scans roots in order and keeps the
		// first occurrence.
		skillRoots = appendUniqueStrings(skillRoots, homeEnv.skillRoots()...)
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
				skillTool = dinoTools.NewLazySkillToolWithOptions(ix, dinoTools.LazySkillOptions{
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
func (f *dinoFactory) setupToolPipeline(cfg *Config, approvalTimeout time.Duration, approvalStore *ApprovalStore) {
	if !cfg.ToolPipeline.Enabled {
		return
	}
	// Authorizer modes:
	//   allow_all (default) — the dino wrapper stack remains the gate; the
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
			logger.Warn("[DinoFactory] Unknown tool_pipeline.approval_scope, falling back to once",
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
		logger.Info("[DinoFactory] Tool pipeline approval authorizer enabled",
			slog.String("approval_scope", string(scope)))
	default:
		logger.Warn("[DinoFactory] Unknown tool_pipeline.authorizer, falling back to allow_all",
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
			DefaultMaxBytes: pipelineTruncationBudget(cfg),
			Spill:           cfg.ToolPipeline.SpillWriter,
		},
	})
}

// setupSubagents creates the subagent manager and completion notifier.
func (f *dinoFactory) setupSubagents(cfg *Config) {
	f.subagentManager = dinoAgent.NewSubagentManager(&cfg.Subagent, f)
	if f.subagentManager == nil {
		return
	}
	// S3/S4 接线（评审 BLOCKER-1：notifier 拆成纯数据 + factory 注入回调，
	// dino/agent 不引根 dino 包）。
	subCfg := cfg.Subagent
	f.subagentManager.SetMaxConcurrentSpawns(subCfg.MaxConcurrentSpawns)
	f.notifier = dinoAgent.NewCompletionNotifier(
		// getMailbox：按父 session 取 mailbox。
		func(sessionID string) *dinoAgent.Mailbox {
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
func (f *dinoFactory) setupMCP(cfg *Config) {
	if !cfg.MCP.Enabled {
		return
	}
	f.mcpManager = dinoTools.NewMCPManager()
	for name, serverCfg := range cfg.MCP.Servers {
		if serverCfg.Enabled {
			logger.Info("[DinoFactory] Initializing MCP server", slog.String("name", name), slog.String("type", serverCfg.Type))
			serverConfig := &dinoTools.ServerConfig{
				Name:      name,
				URL:       serverCfg.URL,
				Transport: serverCfg.Type,
				Headers:   serverCfg.Headers,
				Type:      serverCfg.Type,
				Command:   parseShellCommand(serverCfg.Command),
				Env:       serverCfg.Env,
			}
			if err := f.mcpManager.AddServer(context.Background(), name, serverConfig); err != nil {
				logger.Warn("[DinoFactory] Failed to add MCP server", slog.String("name", name), slog.String("error", err.Error()))
			}
		}
	}
	// Register tools discovered from all connected MCP servers so the agent
	// can call them directly without going through the generic mcp_client tool.
	// E1：MCPDeferred=true 时给所有 MCP 工具打 ExposureDeferred（不进初始
	// 工具列表，靠 tool_search 发现）。MCPTool 是 *pkg/mcp.MCPTool，支持
	// 改名包装（deferredMCPTool）。
	for _, t := range f.mcpManager.GetAllMCPTools() {
		if cfg.Tools.MCPDeferred {
			t = dinoTools.NewDeferredMCPTool(t)
		}
		if err := f.tools.Register(t); err != nil {
			logger.Warn("[DinoFactory] Failed to register MCP tool", slog.String("tool", t.Name()), slog.String("error", err.Error()))
		} else {
			logger.Info("[DinoFactory] Registered MCP tool", slog.String("tool", t.Name()), slog.Bool("deferred", cfg.Tools.MCPDeferred))
		}
	}
}

// setupLongTermMemory starts the long-term memory subsystem when enabled.
func (f *dinoFactory) setupLongTermMemory(cfg *Config) {
	if !cfg.LongTermMemory.Enabled {
		return
	}
	ltm, err := dinoMem.NewLongTermMem(context.Background(), &cfg.LongTermMemory, f.llmProvider, logger.GetLogger().Slog(),
		cfg.Memory.PersistDirectory, cfg.Memory.PersistFileName)
	if err != nil {
		logger.Warn("[DinoFactory] long-term memory disabled", slog.String("error", err.Error()))
		return
	}
	f.longTermMem = ltm
	f.longTermMem.Start()
	logger.Info("[DinoFactory] long-term memory enabled",
		slog.String("persist_dir", cfg.Memory.PersistDirectory),
		slog.String("persist_file", cfg.Memory.PersistFileName))
}

func (f *dinoFactory) CreateSession(ctx context.Context, sessionID string, opts ...session.Option) (*session.Session, error) {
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

	agent := engine.NewAgentEngine(f.llmProvider, agentConfig)
	// The pipeline stamps every Call with this id so the approval broker can
	// route requests (and session emitters) per conversation.
	agent.SetSessionID(sessionID)
	if f.toolPipeline != nil {
		agent.SetToolPipeline(f.toolPipeline)
	}
	// 三段式前缀保留（P3.1）：SummaryGenerator 由构造方注入确定性压缩闭包，
	// engine 自身不 import dino/chatstore（评审 BLOCKER B1）。P3.4 换 LLM 摘要
	// 时只需替换此闭包，engine 侧接口（func(existingSummary, mid)) 不变（R3）。
	//
	// EnableLLMCompress 打开时再注入 LLMSummaryGenerator：三段式中间段改由
	// LLM 生成结构化摘要，engine 侧缓存复用（同一前缀不重复调用），失败/超时
	// 自动回退确定性 SummaryGenerator。摘要调用复用会话同一个 llmProvider，
	// 独立 60s 上限，避免拖死本轮（不过期时以轮次 ctx 为准）。
	if agentConfig.CompactionPrefix {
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
		agent.SetCompactionOptions(opts)
	}
	if f.hooks != nil {
		agent.SetHooks(ctx, f.hooks)
	}

	// context-trace（S3 接线）：Trace.Enabled 时构造 session recorder + 注入引擎
	// + 订阅 session 编排事件。recorder 生命周期绑定 CloseSession/Shutdown。
	// 失败降级为 Disabled（不阻断会话），详见 attachTraceRecorder。
	traceRec := f.attachTraceRecorder(agent, sessionID)

	wrappedTools := f.wrapSessionTools(ctx, sessionID, userID, toolPolicy, agent)
	agent.AddTools(ctx, wrappedTools)

	if err := f.configureSessionMemory(ctx, sessionID, agent, compressTh); err != nil {
		return nil, err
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

	sess := session.NewSession(sessionID, agent, f, shell.WithBackgroundShellManager(ctx, bgManager), cfg, plannerHelper, f.budget, wake)
	// 自动压缩（threshold/compact_after_turns）完成后把结果转成 session 事件，
	// 宿主可以据此展示“上下文已压缩”提示；手动 CompactMemory 不走这里。
	if agent != nil {
		agent.SetCompactionObserver(func(reason string, result engine.CompactResult) {
			sess.NotifyCompaction(reason, result)
		})
	}

	// context-trace: orchestration events (planner/approval/question/subagent)
	// flow to the recorder via the session observer (design §3.3).
	// Uses the locally captured recorder: the map is guarded by traceMu (leaf),
	// not by f.mu, so it must not be read directly under f.mu.
	if traceRec != nil {
		sess.Subscribe(session.ObserverFunc(func(ev *session.Event) {
			if ev == nil {
				return
			}
			traceRec.Record(hooks.TraceEvent{Type: dinoTrace.EventOrchestration, Payload: ev})
		}))
	}

	f.registerSession(sess, sessionID)

	sess.Start()

	return sess, nil
}

// buildSessionSystemPrompt composes the session system prompt and resolves the
// user id used by long-term memory tools and the L1 prompt layer.
func (f *dinoFactory) buildSessionSystemPrompt(ctx context.Context, cfg *session.Config, basePrompt string, hasBasePrompt bool, sessionID string) (string, string) {
	// 会话级追加提示词（WithExtraSystemPrompt）在 composeSystemPrompt 中处理：
	// 顺序为 SYSTEM/APPEND → context 文件 → 会话额外要求。技能索引只含元数据，
	// 由 SystemPromptProvider 在每次 LLM 请求时追加在末尾（见
	// dino/factory/skills.go），因此 ReloadSkills 后活跃会话下一轮就能看到新目录。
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
		resolved := dinoMem.ResolveUserID(cfg.UserID, f.config.LongTermMemory.DefaultUserID)
		if err := f.longTermMem.SetSessionUser(ctx, sessionID, resolved); err != nil {
			logger.Warn("[DinoFactory] set session user",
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
func (f *dinoFactory) configureSessionAgent(agentConfig *types.AgentConfig, systemPrompt, sessionID string) int {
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
		agentConfig.ToolTimeouts["wait_agent"] = dinoAgent.WaitAgentToolShellTimeout
	}
	agentConfig.ToolTimeoutCalculator = f.config.ToolTimeoutCalculator
	agentConfig.DoomLoopThreshold = f.config.LoopDetection.MaxRepeats
	agentConfig.Temperature = f.config.Temperature
	agentConfig.MaxCompletionTokens = f.config.MaxTokens
	agentConfig.TopP = f.config.TopP
	agentConfig.MaxBudgetTokens = f.config.Memory.MaxBudgetTokens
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

// attachTraceRecorder builds and installs the session trace recorder when
// tracing is enabled, returning it for orchestration-event subscription. A
// recorder failure (unwritable disk) is logged and tracing is disabled instead
// of blocking session creation.
//
// Lock boundary: the caller holds f.mu, so this must not touch it; session
// tracers are guarded by the leaf traceMu.
func (f *dinoFactory) attachTraceRecorder(agent *engine.AgentEngine, sessionID string) hooks.Tracer {
	if !f.config.Trace.Enabled {
		return nil
	}
	traceCfg := dinoTrace.DefaultConfig()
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

	rec, err := dinoTrace.NewRecorder(traceCfg.Dir, sessionID, traceCfg)
	if err != nil {
		logger.Warn("[DinoFactory] Trace enabled but recorder failed; disabling", slog.String("error", err.Error()))
		return nil
	}

	agent.SetTracer(rec)
	f.traceMu.Lock()
	f.sessionTracers[sessionID] = rec
	f.traceMu.Unlock()
	// context-trace（评审 B3）：同步给 subagent manager，子代理事件落父 session trace。
	if f.subagentManager != nil {
		f.subagentManager.SetSessionTracer(sessionID, rec)
	}
	logger.Info("[DinoFactory] Trace recorder enabled", slog.String("session_id", sessionID), slog.String("dir", traceCfg.Dir))
	return rec
}

// configureSessionMemory installs the transcript source-of-truth or chatstore
// memory provider on the engine. It returns an error only for the
// source-of-truth path: silently falling back to chatstore there would violate
// the single-writer contract.
//
// Lock boundary: the caller holds f.mu.
func (f *dinoFactory) configureSessionMemory(ctx context.Context, sessionID string, agent *engine.AgentEngine, compressTh int) error {
	// P7-A：transcript source-of-truth（灰度）。开启时 JSONL 是会话唯一的记忆
	// 真相源：写入直接 append，读取用 BuildContext 重建；不构造 chatstore，也
	// 不启动 live mirror（同一文件只允许一个写者）。WithMemoryProvider 注入的
	// provider 在该模式下不参与（单源优先）。打开失败显式返回错误而不是静默
	// 回退，避免“声称 SoT 却在读 chatstore”。
	if f.config.Transcript.SourceOfTruth {
		src, srcErr := newTranscriptMemoryProvider(
			f.transcriptDir(), sessionID, f.config.WorkspaceRoot,
			f.config.Memory.MaxHistoryMessages,
		)
		if srcErr != nil {
			return fmt.Errorf("transcript source of truth: %w", srcErr)
		}
		if regErr := f.registerTranscriptSource(sessionID, src); regErr != nil {
			_ = src.Close()
			return regErr
		}
		agent.SetMemory(ctx, &memoryAdapter{direct: src})
		logger.Info("[DinoFactory] Transcript source of truth enabled",
			slog.String("session_id", sessionID),
			slog.String("path", src.Path()))
		return nil
	}
	if f.memoryProvider == nil && f.config.Memory.MaxHistoryMessages <= 0 && !f.config.Memory.EnableCompress {
		return nil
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
		logger.Info("[DinoFactory] Using injected memory provider", slog.String("session_id", sessionID))
	} else if f.config.Memory.Type == "sqlite" || f.config.Memory.PersistEnabled {
		memProvider, err = chatstore.NewSQLite(sessionID, memConfig)
		if err != nil {
			logger.Warn("[DinoFactory] Failed to create SQLite memory, falling back to in-memory", slog.String("error", err.Error()))
			memProvider = chatstore.NewInMemory(sessionID, memConfig)
		} else {
			logger.Info("[DinoFactory] SQLite memory enabled", slog.String("session_id", sessionID))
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
		logger.Info("[DinoFactory] Hybrid memory wrapper enabled",
			slog.String("session_id", sessionID),
			slog.Bool("llm_summary", lsm != nil))
	}

	agent.SetMemory(ctx, &memoryAdapter{provider: memProvider})
	logger.Info("[DinoFactory] Memory enabled",
		slog.String("session_id", sessionID),
		slog.Int("max_history", f.config.Memory.MaxHistoryMessages),
		slog.String("type", f.config.Memory.Type))
	return nil
}

// wrapSessionTools builds the model-visible tool list for a session: visible
// tools, long-term memory tools, host session tools, subagent tools and
// tool_search, each wrapped with the session's permission/approval/limiter
// chain. Deferred tools are pre-wrapped into the session cache but not
// registered until tool_search discovers them.
//
// Lock boundary: the caller holds f.mu; only the leaf discoverMu is taken here.
func (f *dinoFactory) wrapSessionTools(ctx context.Context, sessionID, userID string, toolPolicy *SessionToolPolicy, agent *engine.AgentEngine) []types.Tool {
	// E1：注册与模型可见性解耦。初始工具列表只取 Direct 工具；Deferred 工具
	// 预包装入 session 级缓存，靠 tool_search 发现后注入（E2）。GetAll() 保持
	// 原语义（全部工具）供 subagent 分发/调试。
	sessionTools := f.tools.GetAllVisible()

	logger.Info("[DinoFactory] Total tools in registry", slog.Int("count", len(sessionTools)))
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
				logger.Info("[DinoFactory] Deferred tool denied by permission", slog.String("tool", name))
				continue
			}
			if action == permission.ActionAsk {
				needApproval[name] = true
			}
			wrapped := f.wrapSessionTool(t, sessionID, senderAdapter, needApproval)
			f.discoverMu.Lock()
			f.sessionDeferredTools[sessionID][name] = wrapped
			f.discoverMu.Unlock()
			logger.Info("[DinoFactory] Deferred tool pre-wrapped for search", slog.String("tool", name))
		}
	}

	// 长期记忆工具：与 f.longTermMem.Manager() 复用同一进程内单例，不会开第二个连接。
	// uid = userID（user 全局合并，metadata 单一事实源）或回退 sessionID。
	if f.longTermMem != nil {
		ltmTools := f.longTermMem.MemoryToolsForSession(sessionID,
			dinoMem.WithToolNameOverride("memory"),
			dinoMem.WithUserID(userID))
		sessionTools = append(sessionTools, ltmTools...)
		logger.Info("[DinoFactory] Added long-term memory tools", slog.Int("count", len(ltmTools)))
	}

	for _, t := range sessionTools {
		name := t.Name()
		action := evaluator.Evaluate(name, nil)
		if action == permission.ActionDeny {
			logger.Info("[DinoFactory] Tool denied by permission", slog.String("tool", name))
			continue
		}
		if action == permission.ActionAsk {
			needApproval[name] = true
		}
		logger.Info("[DinoFactory] Adding tool", slog.String("tool", name), slog.String("permission", string(action)))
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
				logger.Info("[DinoFactory] Tool denied by permission", slog.String("tool", name))
				continue
			}
			if action == permission.ActionAsk {
				needApproval[name] = true
			}
			logger.Info("[DinoFactory] Adding tool", slog.String("tool", name), slog.String("permission", string(action)))
			wrappedTools = append(wrappedTools, f.wrapSessionTool(t, sessionID, senderAdapter, needApproval))
		}
	}

	if f.subagentManager != nil {
		delegateTool := dinoAgent.NewSubagentTool(f.subagentManager).WithSessionID(sessionID)
		registerDelegate := types.Tool(delegateTool)
		if f.config.Subagent.ReplayToParentMemory {
			registerDelegate = newDelegateParentMemoryTool(delegateTool, sessionID, func() types.MemoryProvider {
				return agent.GetMemory()
			})
		}
		// Subagent delegate is never approval-gated; apply limiter + nonFatal so
		// oversized results and errors behave like every other session tool.
		wrapped := dinoTools.WrapToolResultLimiter(registerDelegate, f.config.Tools.ResultLimiterMaxBytes, f.config.Tools.ResultLimiterMaxStringBytes)
		wrapped = dinoTools.WrapNonFatalTool(wrapped)
		wrapped = dinoTools.WrapLoopDetection(wrapped, sessionID, f.loopDetector, senderAdapter)
		wrappedTools = append(wrappedTools, wrapped)
		logger.Info("[DinoFactory] Adding tool", slog.String("tool", registerDelegate.Name()))

		// —— S3：spawn_agent / wait_agent 工具族（subagent-s3s4 §3/§5.2）——
		// 每 session 一个 mailbox，工具用闭包注入（不持 session 状态，实例可复用）。
		mb := dinoAgent.NewMailbox(dinoAgent.DefaultMailboxCap, 0)
		f.sessionMailboxes[sessionID] = mb

		spawnTool := dinoAgent.NewSpawnAgentTool(f.subagentManager,
			func() *dinoAgent.Mailbox { return f.sessionMailbox(sessionID) },
			func() dinoAgent.AgentPath { return dinoAgent.RootAgentPath() },
			func() string { return sessionID })
		waitTool := dinoAgent.NewWaitAgentTool(f.subagentManager,
			func() *dinoAgent.Mailbox { return f.sessionMailbox(sessionID) },
			dinoAgent.DefaultWaitAgentTimeout)

		registerSpawn := types.Tool(spawnTool)
		registerWait := types.Tool(waitTool)
		// 与 delegate 同包装链：limiter + nonFatal（wait 的 {timed_out} 信封是正常结果，
		// nonFatal 不会吞；spawn 的 {task_id} 同理）。
		for _, t := range []types.Tool{registerSpawn, registerWait} {
			wrapped := dinoTools.WrapToolResultLimiter(t, f.config.Tools.ResultLimiterMaxBytes, f.config.Tools.ResultLimiterMaxStringBytes)
			wrapped = dinoTools.WrapNonFatalTool(wrapped)
			wrapped = dinoTools.WrapLoopDetection(wrapped, sessionID, f.loopDetector, senderAdapter)
			wrappedTools = append(wrappedTools, wrapped)
			logger.Info("[DinoFactory] Adding tool", slog.String("tool", t.Name()))
		}
	}

	logger.Info("[DinoFactory] Total tools added to agent", slog.Int("count", len(wrappedTools)))

	// —— E2：注入 tool_search 并接线 discover 闭包（机制 A，评审 BLOCKER B1）——
	// Execute 内直接 AddTools 注入（语义内聚），不依赖 tool_result 分支。
	// discover 幂等（命中即 delete）+ discoverMu 保护（评审 BLOCKER B2）。
	if f.config.Tools.ToolSearchEnabled {
		toolSearch := runtimeTools.NewToolSearchTool(runtimeTools.NewToolSearchIndex(f.tools.GetDeferred()))
		toolSearch.SetDiscover(func(ctx context.Context, name string) error {
			// 机制 A（评审 BLOCKER B1）：Execute 内直接注入，语义内聚。
			return f.discoverTool(ctx, sessionID, name, agent.AddTools)
		})

		action := evaluator.Evaluate(toolSearch.Name(), nil)
		if action != permission.ActionDeny {
			wrappedTools = append(wrappedTools, f.wrapSessionTool(toolSearch, sessionID, senderAdapter, needApproval))
			logger.Info("[DinoFactory] Adding tool_search tool")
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
func (f *dinoFactory) registerSession(sess *session.Session, sessionID string) {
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
		f.startLiveTranscript(sess, sessionID)
	}
}

// defaultTraceDir returns the default trace output directory: the chatstore
// persist root with a "traces" sibling (design §4.1). Falls back to
// "./dino_sessions/traces" when memory persistence is off.
func defaultTraceDir(cfg *Config) string {
	if cfg != nil && cfg.Memory.PersistDirectory != "" {
		return filepath.Join(cfg.Memory.PersistDirectory, "traces")
	}
	return filepath.Join(".", "dino_sessions", "traces")
}

func (f *dinoFactory) GetSession(sessionID string) *session.Session {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.sessions[sessionID]
}

// sessionMailbox 返回指定 session 的 mailbox（工具闭包用；读锁保护）。
func (f *dinoFactory) sessionMailbox(sessionID string) *dinoAgent.Mailbox {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.sessionMailboxes[sessionID]
}

// closeSessionBackgroundManager cancels and waits for the session's background
// shells and drops the factory's handle. The wait is bounded so a wedged
// process cannot hang shutdown; Close is idempotent, so calling it after the
// session already closed the same manager is safe.
//
// Lock boundary: the caller holds f.mu.
func (f *dinoFactory) closeSessionBackgroundManager(sessionID string) {
	mgr := f.sessionBgManagers[sessionID]
	delete(f.sessionBgManagers, sessionID)
	if mgr == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), shell.DefaultBackgroundCloseTimeout)
	defer cancel()
	if err := mgr.Close(ctx); err != nil {
		logger.Warn("[DinoFactory] background shells did not exit before close",
			slog.String("session_id", sessionID),
			slog.String("error", err.Error()))
	}
}

func (f *dinoFactory) CloseSession(sessionID string) {
	f.mu.Lock()
	defer f.mu.Unlock()

	sess, exists := f.sessions[sessionID]
	if exists {
		// P6-C：先停事件桥（取消订阅 + session_shutdown），再关 session loop。
		f.detachExtensionEvents(sessionID, sess)
		sess.Close()
		delete(f.sessions, sessionID)
	} else {
		f.detachExtensionEvents(sessionID, nil)
	}
	// Skill-derived pre-approvals and session-scoped approval decisions die
	// with the session.
	f.skillGrants.Reset(sessionID)
	f.forgetSessionApprovals(sessionID)
	// Per-session tool-policy evaluator cache dies with the session too.
	if f.approvalAuthorizer != nil {
		f.approvalAuthorizer.forgetSessionToolPolicy(sessionID)
	}
	// Transcript 实时双写：flush + fsync + 释放文件锁。只取 transcriptMu
	// （叶子锁），不破坏 f.mu 的加锁顺序；sess 缺失时兜底回收残留 writer。
	f.stopLiveTranscript(sessionID, sess)
	// P7-A：source-of-truth log 在 session loop 停止后再关闭（先 flush）。
	f.stopTranscriptSource(sessionID)
	// S3（评审 R5）：session 关闭 → mailbox Drop（显式回收孤儿结果）。
	if mb, exists := f.sessionMailboxes[sessionID]; exists {
		mb.Drop()
		delete(f.sessionMailboxes, sessionID)
	}
	// 审批请求发射器随会话一起注销：会话没了，再发也没人消费。
	f.approvalStore.SetSessionEmitter(sessionID, nil)
	// S4（评审 RECOMMENDED-7）：唤醒适配器反注册 SubscribeAll。
	if w, exists := f.sessionWakes[sessionID]; exists {
		w.Close()
		delete(f.sessionWakes, sessionID)
	}
	// 后台 shell 随会话终止：session.Close 已关闭同一个 manager，这里兜底
	// 回收工厂持有的句柄（Close 幂等），保证没有会话引用后任务不再存活。
	f.closeSessionBackgroundManager(sessionID)
	// E2（评审 R2）：延迟发现缓存在此清理，与 mailbox 同位置。
	f.discoverMu.Lock()
	delete(f.sessionDeferredTools, sessionID)
	delete(f.sessionDiscoveredTools, sessionID)
	f.discoverMu.Unlock()
	// context-trace：recorder 生命周期绑 CloseSession（drain + fsync + close）。
	// traceMu 只做 map 摘除；Close 在锁外执行（fsync 可能慢），顺序仍是 f.mu → traceMu。
	f.traceMu.Lock()
	tr := f.sessionTracers[sessionID]
	delete(f.sessionTracers, sessionID)
	f.traceMu.Unlock()
	if tr != nil {
		_ = tr.Close()
	}
	// S3/B1 铺路（评审 B2 BLOCKER）：释放该 session 派生的所有子代理 cancel。
	// S1 阶段无 spawn，此钩子是接口预留；S3 spawn_agent 落地后生效。
	if f.subagentManager != nil {
		f.subagentManager.CloseSession(sessionID)
	}
}

func (f *dinoFactory) CloseAll() {
	f.mu.Lock()
	defer f.mu.Unlock()

	for sid, sess := range f.sessions {
		// P6-C：同 CloseSession，先派发 session_shutdown 再关闭 loop。
		f.detachExtensionEvents(sid, sess)
		sess.Close()
	}
	f.sessions = make(map[string]*session.Session)
	for sid := range f.sessionBgManagers {
		f.closeSessionBackgroundManager(sid)
	}
	// Per-session tool-policy evaluator cache is no longer reachable.
	if f.approvalAuthorizer != nil {
		f.approvalAuthorizer.forgetAllSessionToolPolicies()
	}
	for sid, mb := range f.sessionMailboxes {
		mb.Drop()
		delete(f.sessionMailboxes, sid)
	}
	for sid, w := range f.sessionWakes {
		w.Close()
		delete(f.sessionWakes, sid)
	}
	// E2（评审 R2）：全部 session 的延迟发现缓存一并清理。
	f.discoverMu.Lock()
	f.sessionDeferredTools = make(map[string]map[string]types.Tool)
	f.sessionDiscoveredTools = make(map[string][]string)
	f.discoverMu.Unlock()
	// context-trace：全部 recorder 一并关闭。先在 traceMu 下整体摘除，
	// 锁外再 drain + fsync + close。
	f.traceMu.Lock()
	tracers := f.sessionTracers
	f.sessionTracers = make(map[string]hooks.Tracer)
	f.traceMu.Unlock()
	for _, tr := range tracers {
		_ = tr.Close()
	}
	// Transcript 实时双写：全部 writer flush + fsync + 关闭。
	f.stopAllLiveTranscripts()
	// P7-A：全部 source-of-truth log 一并关闭。
	f.stopAllTranscriptSources()
}

func (f *dinoFactory) GetTools() []types.Tool {
	return f.tools.GetAll()
}

func (f *dinoFactory) GetToolPipeline() *pipeline.Pipeline {
	return f.toolPipeline
}

// GetSkills reports the indexed skills as metadata only. Prompt is left empty
// on purpose: bodies are lazy (see the "skill" tool and
// agentskills.Index.LoadBody), so eager body caching no longer happens.
func (f *dinoFactory) GetSkills() []*Skill {
	if f.skillIndex == nil {
		return nil
	}
	entries := f.skillIndex.All()
	result := make([]*Skill, 0, len(entries))
	for _, entry := range entries {
		result = append(result, &Skill{
			Name:         entry.Name,
			Description:  entry.Description,
			AllowedTools: entry.AllowedTools(),
			Paths:        entry.Paths(),
		})
	}
	return result
}

func (f *dinoFactory) RespondToolApproval(requestID string, approved bool) {
	f.RespondToolApprovalWithReason(requestID, approved, "")
}

func (f *dinoFactory) RespondToolApprovalWithReason(requestID string, approved bool, reason string) {
	if f.approvalStore != nil {
		f.approvalStore.RespondWithReason(requestID, approved, reason)
	}
}

// SaveSessionSnapshot writes JSON with GetChatHistory-shaped messages (windowed), not a full DB export.
func (f *dinoFactory) SaveSessionSnapshot(ctx context.Context, sessionID string, dir string) (string, error) {
	f.mu.RLock()
	s := f.sessions[sessionID]
	f.mu.RUnlock()
	if s == nil {
		return "", fmt.Errorf("session not found: %s", sessionID)
	}
	snap, err := session.BuildSnapshotFromSession(ctx, s)
	if err != nil {
		return "", err
	}
	if dir == "" {
		dir = filepath.Join(f.config.Memory.PersistDirectory, "snapshots")
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, sessionID+".json")
	if err := session.SaveFileSnapshot(path, snap); err != nil {
		return "", err
	}
	return path, nil
}

func (f *dinoFactory) RestoreSessionSnapshot(ctx context.Context, sessionID string, snapPath string) error {
	snap, err := session.LoadFileSnapshot(snapPath)
	if err != nil {
		return err
	}
	if snap.SessionID != sessionID {
		return fmt.Errorf("snapshot session_id %q does not match %q", snap.SessionID, sessionID)
	}
	f.mu.RLock()
	s := f.sessions[sessionID]
	f.mu.RUnlock()
	if s == nil {
		var cerr error
		// 快照恢复同样走归属写入（评审 R3）：UserMergeEnabled 时把恢复的 session
		// 归到 DefaultUserID/"default"，避免落进错误的 user 桶。
		var opts []session.Option
		if f.longTermMem != nil && f.config.LongTermMemory.UserMergeEnabled {
			resolved := dinoMem.ResolveUserID("", f.config.LongTermMemory.DefaultUserID)
			opts = append(opts, session.WithUserID(resolved))
		}
		s, cerr = f.CreateSession(ctx, sessionID, opts...)
		if cerr != nil {
			return cerr
		}
	}
	return session.ApplySnapshotToSession(ctx, s, snap)
}

// pipelineHandlesApproval reports whether the installed tool pipeline owns
// approval decisions. When true, wrapSessionTool must not add the legacy
// ApprovalTool: every engine tool call already passes through the pipeline's
// authorize stage, and stacking both would prompt twice.
func (f *dinoFactory) pipelineHandlesApproval() bool {
	return f.toolPipeline != nil && f.config.ToolPipeline.UsesApprovalAuthorizer()
}

// wrapSessionTool applies the full tool wrapper stack for a session tool, from
// innermost to outermost: approval (path + explicit) -> result limiter ->
// nonFatal -> loop detection.
//
// Ordering rationale:
//  1. approval is innermost so a rejection surfaces as a real error (veto) and
//     is NOT turned into a recoverable {ok:false} by nonFatal (BLOCKER-2);
//  2. limiter bounds the execution result (approval input is never bounded);
//     its oversized-result {ok:false} map is a normal result nonFatal returns;
//  3. nonFatal converts execution errors into structured results fed back to
//     the model, but passes through loop and approval-rejection errors;
//  4. loopDetection is outermost so it observes every real call and its
//     LoopDetectedError pierces nonFatal to stop the loop.
//
// When the pipeline approval authorizer is active, the explicit ApprovalTool
// layer is skipped (the pipeline is the single approval gate); path approval,
// limiter, nonFatal, and loop detection remain.
func (f *dinoFactory) wrapSessionTool(t types.Tool, sessionID string, senderAdapter *toolEventSenderAdapter, needApproval map[string]bool) types.Tool {
	wrapped := wrapWorkspacePathTools(t, f.config.WorkspaceRoot, sessionID, f.approvalStore, f.config.AllowedReadRoots)
	if needApproval[t.Name()] && !f.pipelineHandlesApproval() {
		wrapped = NewApprovalTool(wrapped, sessionID, f.approvalStore, needApproval)
	}
	// Command policy is an additional Bash gate. It sits outside the legacy
	// approval wrapper so deny short-circuits before a prompt, while allow/ask
	// still flow through it (allow cannot bypass approval). In pipeline
	// approval mode the authorizer runs the same check, so the wrapper is
	// skipped there to avoid evaluating the policy twice.
	if !f.pipelineHandlesApproval() {
		// approvalGated tells the policy wrapper whether an "ask" decision has
		// a real approval wrapper to fall through to; without one it fails
		// closed.
		wrapped = wrapCommandPolicyTool(wrapped, sessionID, f.commandPolicy, needApproval[t.Name()])
	}
	wrapped = dinoTools.WrapToolResultLimiter(wrapped, f.config.Tools.ResultLimiterMaxBytes, f.config.Tools.ResultLimiterMaxStringBytes)
	wrapped = dinoTools.WrapNonFatalTool(wrapped)
	wrapped = dinoTools.WrapLoopDetection(wrapped, sessionID, f.loopDetector, senderAdapter)
	// Schema augmentation sits outermost so the model sees the augmented
	// properties while execution still flows through every wrapper above.
	return f.applySessionToolSchema(sessionID, wrapped)
}

// discoverTool injects one Deferred tool into the agent's tool list (E2).
//
//   - 幂等：工具在 sessionDeferredTools 里命中即 delete；已发现/不存在返回
//     dinoTools.ErrToolNotFound，tool_search 不再报告为「新发现」。
//   - 并发安全（评审 BLOCKER B2）：tool_search 可在工具执行 goroutine 内并行，
//     所有对 sessionDeferredTools/sessionDiscoveredTools 的读写都受 discoverMu 保护；
//     delete 也在锁内。
//   - 上限（评审 R1）：session 已发现数达到 config.Tools.MaxDiscoveredTools（>0）
//     后拒绝继续注入。
//
// injectFn 默认是 engine.AddTools（在锁外调用：agent.AddTools 拿 ae.mu，与
// discoverMu 无关，不会死锁）。测试注入可替换为记录函数。
func (f *dinoFactory) discoverTool(ctx context.Context, sessionID, name string, injectFn func(context.Context, []types.Tool)) error {
	f.discoverMu.Lock()
	discovered := f.sessionDiscoveredTools[sessionID]
	if capLimit := f.config.Tools.MaxDiscoveredTools; capLimit > 0 && len(discovered) >= capLimit {
		f.discoverMu.Unlock()
		return dinoTools.ErrToolNotFound(name)
	}
	deferred, ok := f.sessionDeferredTools[sessionID]
	if !ok || deferred == nil {
		f.discoverMu.Unlock()
		return dinoTools.ErrToolNotFound(name)
	}
	wrapped, exists := deferred[name]
	if !exists {
		f.discoverMu.Unlock()
		return dinoTools.ErrToolNotFound(name)
	}
	delete(deferred, name)
	f.sessionDiscoveredTools[sessionID] = append(discovered, name)
	total := len(f.sessionDiscoveredTools[sessionID])
	f.discoverMu.Unlock()

	injectFn(ctx, []types.Tool{wrapped})
	logger.Info("[DinoFactory] Discovered deferred tool via tool_search",
		slog.String("tool", name),
		slog.Int("discovered_total", total))
	return nil
}

func wrapWorkspacePathTools(t types.Tool, workspaceRoot, sessionID string, store *ApprovalStore, extraRoots []string) types.Tool {
	switch t.Name() {
	case "Read", "Write", "Edit", "Glob", "Grep":
		return NewExternalPathApprovalTool(t, workspaceRoot, sessionID, store, extraRoots...)
	default:
		return t
	}
}

const shutdownTimeout = 30 * time.Second

func (f *dinoFactory) Shutdown(ctx context.Context) error {
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()

	done := make(chan error, 1)
	go func() {
		f.mu.Lock()
		defer f.mu.Unlock()

		for _, sess := range f.sessions {
			sess.Close()
		}
		f.sessions = make(map[string]*session.Session)
		for sid := range f.sessionBgManagers {
			f.closeSessionBackgroundManager(sid)
		}
		if f.approvalAuthorizer != nil {
			f.approvalAuthorizer.forgetAllSessionToolPolicies()
		}

		// Transcript 实时双写：buffer 仍可读，sync + fsync 后关闭文件。
		f.stopAllLiveTranscripts()
		// P7-A：source-of-truth log 同样 sync 后关闭。
		f.stopAllTranscriptSources()

		// context-trace：Shutdown 也必须 drain + fsync + close 掉 recorder，
		// 否则进程退出会丢掉队列里最后一批事件。与 CloseAll 相同：先在
		// traceMu 下整体摘除，锁外关闭（顺序仍为 f.mu → traceMu）。
		f.traceMu.Lock()
		tracers := f.sessionTracers
		f.sessionTracers = make(map[string]hooks.Tracer)
		f.traceMu.Unlock()
		for _, tr := range tracers {
			_ = tr.Close()
		}

		if resettable, ok := f.budget.(interface{ ResetAll() }); ok {
			resettable.ResetAll()
		}

		if f.subagentManager != nil {
			f.subagentManager.Close()
		}

		if f.mcpManager != nil {
			f.mcpManager.Close()
		}

		if f.longTermMem != nil {
			f.longTermMem.Stop()
			f.longTermMem = nil
		}

		done <- nil
	}()

	select {
	case <-shutdownCtx.Done():
		return fmt.Errorf("shutdown timed out after %v", shutdownTimeout)
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func loadBuiltinTools(reg *dinoTools.Registry, workspace string) error {
	builtinTools := []types.Tool{
		agentTools.NewReadTool(workspace),
		agentTools.NewWriteTool(workspace),
		agentTools.NewEditTool(workspace),
		dinoTools.NewBashTool(workspace),
		dinoTools.NewGlobTool(workspace),
		dinoTools.NewGrepTool(workspace),
		dinoTools.NewQuestionTool(),
		dinoTools.NewJobKillTool(),
		dinoTools.NewJobOutputTool(),
		dinoTools.NewWebFetchTool(),
		dinoTools.NewWebSearchTool(),
		dinoTools.NewTodoTool(),
		dinoTools.NewMCPClientTool(),
	}
	for _, t := range builtinTools {
		if err := reg.Register(t); err != nil {
			return err
		}
	}
	return nil
}
