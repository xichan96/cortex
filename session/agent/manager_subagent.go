package agent

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/xichan96/cortex/agent/hooks"
	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/pkg/logger"
	"github.com/xichan96/cortex/session/permission"
)

type SubagentManager struct {
	config  *SubagentConfig
	manager *Manager
	llmProv types.LLMProvider
	tools   []types.Tool
	mu      sync.RWMutex

	// —— S3/B1 铺路（评审 B2 BLOCKER，S1 阶段无 spawn 所以只有接口 + 钩子）——
	// sessionCancels 按 sessionID 分包：map[sessionID]map[taskID]context.CancelFunc。
	// CloseSession 通知 manager 释放该 session 派生的所有子代理 cancel，杜绝孤儿
	// goroutine 在父 session 关闭后继续烧 token。S3 spawn_agent 落地时把子代理 ctx
	// 的 cancel 注册进这里，CloseSession 遍历 cancel。
	sessionCancels map[string]map[string]context.CancelFunc
	// tracerBySession 每 session 的 trace 句柄（context-trace，评审 B3）。
	// Execute/Spawn 给子代理注入 tracer，使子代理事件也落父 session 的 trace。
	tracerBySession map[string]hooks.Tracer

	// notifier 完成通知（mailbox.Put + 旁路事件）。S3 spawn 完成时调用。
	notifier *CompletionNotifier
	// spawnSem spawn 并发 semaphore（MaxConcurrentSpawns，满则 Spawn 阻塞排队）。
	spawnSem chan struct{}
}

// SpawnHandle 由 Spawn 立刻返回，后台 goroutine 异步执行。
// Done 在完成且已回发（notifier.Notify 返回）后关闭。
type SpawnHandle struct {
	TaskID    string
	AgentPath AgentPath
	Done      <-chan struct{}
}

// SpawnOptions 覆盖 spawn 默认参数（subagent-s3s4 §5.1）。
type SpawnOptions struct {
	TimeoutMS int64  // 覆盖 watchdog（默认 SpawnTimeout / 3min）
	Model     string // 模型覆盖，"" = 继承（S3 仅支持继承，非空时 Spawn 拒绝）
	TaskName  string // 可选 run 名（roadmap list_agents 用）
}

// Spawn 发起 fire-and-forget 子代理（subagent-s3s4 §5.1）。
// ctx 为父 turn ctx（取消传播）：父 ctx cancel → 子代理 ctx 取消。
// 后台 goroutine 执行 subagent.Execute，完成后经 notifier 回发 mailbox + 事件，
// 再 close(Done)（保证 Done 语义 = "已完成且已回发"）。
func (sm *SubagentManager) Spawn(
	ctx context.Context,
	parentSessionID string,
	req *Request,
	parent AgentPath,
	mailbox *Mailbox,
	opts SpawnOptions,
) (*SpawnHandle, error) {
	if sm == nil || sm.manager == nil {
		return nil, nil
	}

	if opts.Model != "" {
		// S3 仅支持继承父 provider（设计 §12 风险 9 / OPTIONAL-2：schema 不暴露 model）。
		return nil, errors.New("spawn_agent model override not supported in this stage")
	}

	sm.mu.RLock()
	notifier := sm.notifier
	spawnSem := sm.spawnSem
	sm.mu.RUnlock()

	timeout := DefaultSpawnTimeout
	if sm.config != nil && sm.config.SpawnTimeout > 0 {
		timeout = sm.config.SpawnTimeout
	}
	if opts.TimeoutMS > 0 {
		timeout = time.Duration(opts.TimeoutMS) * time.Millisecond
	}

	taskID := uuid.NewString()
	taskCtx, cancel := context.WithTimeout(ctx, timeout)

	sm.registerSubagentCancel(parentSessionID, taskID, cancel)

	sa, err := sm.manager.GetSubagent(req.AgentName)
	if err != nil {
		sm.unregisterSubagentCancel(parentSessionID, taskID)
		cancel()
		return nil, err
	}
	sm.attachSessionTracer(parentSessionID, sa)

	done := make(chan struct{})
	go func() {
		// close(done) 必须无条件执行（含 semaphore 排队被 ctx 取消的提前退出），
		// 否则调用方 SpawnHandle.Done 永不关闭 → wait_agent 挂死。
		defer close(done)
		defer sm.unregisterSubagentCancel(parentSessionID, taskID)
		defer cancel()

		// 并发 semaphore：Spawn 本身不阻塞（保持 fire-and-forget，父 turn 不被排队拖死）；
		// 令牌由 goroutine 持有到执行完毕，真正限制并发运行的子代理数。
		// 父 ctx cancel 时排队中的 goroutine 立即退出（select ctx.Done）。
		if spawnSem != nil {
			select {
			case spawnSem <- struct{}{}:
				defer func() { <-spawnSem }()
			case <-ctx.Done():
				// 提前退出：不投递（父已放弃），仅保证 Done 关闭。
				return
			}
		}

		result, err := sa.Execute(taskCtx, req)
		env := DelegateResultFromResult(req.AgentName, result, err)
		env.TaskID = taskID
		env.AgentPath = parent.Join(req.AgentName).String()
		env.ParentPath = parent.String()

		if notifier != nil {
			notifier.Notify(parentSessionID, taskID, env)
		} else if mailbox != nil {
			// 无 notifier 时兜底直投 mailbox（测试/未接线场景）。
			_ = mailbox.Put(taskID, env)
		}
	}()

	return &SpawnHandle{
		TaskID:    taskID,
		AgentPath: parent.Join(req.AgentName),
		Done:      done,
	}, nil
}

// SetNotifier 注入完成通知器（factory 接线用）。
func (sm *SubagentManager) SetNotifier(n *CompletionNotifier) {
	if sm == nil {
		return
	}
	sm.mu.Lock()
	defer sm.mu.Unlock()
	sm.notifier = n
}

// SetMaxConcurrentSpawns 配置 spawn 并发上限（factory 接线用）。
func (sm *SubagentManager) SetMaxConcurrentSpawns(n int) {
	if sm == nil {
		return
	}
	sm.mu.Lock()
	defer sm.mu.Unlock()
	if n <= 0 {
		n = DefaultMaxConcurrentSpawns
	}
	sm.spawnSem = make(chan struct{}, n)
}

// SetSessionTracer 记录某 session 的 trace 句柄（context-trace，评审 B3）。
// Execute/Spawn 时给子代理注入 tracer，使子代理事件落父 session 的 trace。
func (sm *SubagentManager) SetSessionTracer(sessionID string, t hooks.Tracer) {
	if sm == nil {
		return
	}
	sm.mu.Lock()
	defer sm.mu.Unlock()
	if t == nil {
		delete(sm.tracerBySession, sessionID)
		return
	}
	sm.tracerBySession[sessionID] = t
}

// sessionTracer 取某 session 的 trace 句柄（nil 表示不 trace）。
func (sm *SubagentManager) sessionTracer(sessionID string) hooks.Tracer {
	sm.mu.RLock()
	defer sm.mu.RUnlock()
	return sm.tracerBySession[sessionID]
}

// attachSessionTracer 给 subagent 注入该 session 的 tracer（评审 B3）。
func (sm *SubagentManager) attachSessionTracer(sessionID string, sa Subagent) {
	if sm == nil || sa == nil {
		return
	}
	if impl, ok := sa.(*subagentImpl); ok {
		if t := sm.sessionTracer(sessionID); t != nil {
			impl.WithTracer(t)
		}
	}
}

type SubagentManagerFactory interface {
	GetLLMProvider() types.LLMProvider
	GetTools() []types.Tool
	GetAgent(name string) (*Info, bool)
	// GetParentRuleset 返回父代理权限约束（restrict-only，P2.4）。
	// 子代理工具按「子权限 ∩ 父权限」过滤，子代理永不比父代理更特权。
	GetParentRuleset() permission.Ruleset
}

func NewSubagentManager(config *SubagentConfig, factory SubagentManagerFactory) *SubagentManager {
	if config == nil || !config.Enabled {
		return nil
	}

	mgr := &SubagentManager{
		config:          config,
		manager:         NewManager(factory, config.MaxHistoryMessages),
		llmProv:         factory.GetLLMProvider(),
		sessionCancels:  make(map[string]map[string]context.CancelFunc),
		tracerBySession: make(map[string]hooks.Tracer),
		tools:           factory.GetTools(),
	}
	// restrict-only（P2.4）：父权限注入，子代理工具过滤取交集。
	if rs := factory.GetParentRuleset(); len(rs) > 0 {
		mgr.manager.SetParentRuleset(rs)
	}
	return mgr
}

func (sm *SubagentManager) Execute(ctx context.Context, agentName, input string) (*Result, error) {
	return sm.ExecuteWithSession(ctx, "", agentName, input)
}

// ExecuteWithSession 在 Execute 基础上带 sessionID（context-trace，评审 B3）：
// 给子代理注入该 session 的 tracer，使子代理事件落父 session 的 trace。
func (sm *SubagentManager) ExecuteWithSession(ctx context.Context, sessionID, agentName, input string) (*Result, error) {
	if sm == nil || sm.manager == nil {
		return nil, nil
	}

	logger.Info("[SubagentManager] delegating to subagent",
		slog.String("agent", agentName),
		slog.String("input_length", strconv.Itoa(len(input))))

	sa, err := sm.manager.GetSubagent(agentName)
	if err != nil {
		return nil, err
	}
	sm.attachSessionTracer(sessionID, sa)

	result, err := sa.Execute(ctx, &Request{
		AgentName: agentName,
		Input:     input,
	})

	if err != nil {
		logger.Error("[SubagentManager] subagent execution failed",
			slog.String("agent", agentName),
			slog.String("error", err.Error()))
		return nil, err
	}

	logger.Info("[SubagentManager] subagent completed",
		slog.String("agent", agentName),
		slog.Int("output_length", len(result.Output)))

	return result, nil
}

func (sm *SubagentManager) Close() {
	if sm != nil && sm.manager != nil {
		sm.manager.Close()
	}
	// S3/B1 铺路（评审 B2）：Close 全量 cancel 所有 session 的子代理。
	sm.cancelSessionAll("")
}

// CloseSession 释放指定 session 派生的所有子代理 cancel（评审 B2 BLOCKER）。
// session factory 的 CloseSession 必须调用它（见 session/factory/factory.go 接线），否则 spawn
// 的子代理 goroutine 会脱离父 session 生命周期、只能靠 watchdog 收尸。
// S1 阶段无 spawn（delegate 仍同步执行），此处只有分桶/释放接口，S3 落地填充。
func (sm *SubagentManager) CloseSession(sessionID string) {
	sm.cancelSessionAll(sessionID)
	// context-trace（评审 B3）：释放该 session 的 tracer 引用。
	sm.SetSessionTracer(sessionID, nil)
}

// registerSubagentCancel 注册一次子代理执行的 cancel（S3 spawn_agent 用）。
func (sm *SubagentManager) registerSubagentCancel(sessionID, taskID string, cancel context.CancelFunc) {
	if sm == nil || sessionID == "" || taskID == "" || cancel == nil {
		return
	}
	sm.mu.Lock()
	defer sm.mu.Unlock()
	if sm.sessionCancels == nil {
		sm.sessionCancels = make(map[string]map[string]context.CancelFunc)
	}
	bucket := sm.sessionCancels[sessionID]
	if bucket == nil {
		bucket = make(map[string]context.CancelFunc)
		sm.sessionCancels[sessionID] = bucket
	}
	bucket[taskID] = cancel
}

// unregisterSubagentCancel 移除已完成的子代理 cancel 注册（S3 spawn_agent 完成时调）。
func (sm *SubagentManager) unregisterSubagentCancel(sessionID, taskID string) {
	if sm == nil {
		return
	}
	sm.mu.Lock()
	defer sm.mu.Unlock()
	if bucket := sm.sessionCancels[sessionID]; bucket != nil {
		delete(bucket, taskID)
		if len(bucket) == 0 {
			delete(sm.sessionCancels, sessionID)
		}
	}
}

// cancelSessionAll cancel 指定 session（或全部，sessionID==""）的所有子代理。
func (sm *SubagentManager) cancelSessionAll(sessionID string) {
	if sm == nil {
		return
	}
	sm.mu.Lock()
	defer sm.mu.Unlock()
	for sid, bucket := range sm.sessionCancels {
		if sessionID != "" && sid != sessionID {
			continue
		}
		for taskID, cancel := range bucket {
			cancel()
			delete(bucket, taskID)
		}
		delete(sm.sessionCancels, sid)
	}
}

type SubagentTool struct {
	manager *SubagentManager
	// sessionID 是父 session（context-trace，评审 B3）。Execute 用它给子代理注入 tracer。
	sessionID string
}

func NewSubagentTool(manager *SubagentManager) *SubagentTool {
	return &SubagentTool{manager: manager}
}

// WithSessionID 注入父 session ID（context-trace，评审 B3）。
func (t *SubagentTool) WithSessionID(sessionID string) *SubagentTool {
	t.sessionID = sessionID
	return t
}

func (t *SubagentTool) Name() string {
	return "delegate_to_agent"
}

func (t *SubagentTool) Description() string {
	return "Delegate complex tasks to specialized subagents (general) for better results"
}

func (t *SubagentTool) Schema() map[string]interface{} {
	return map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"agent": map[string]interface{}{
				"type":        "string",
				"description": "The agent to delegate to: 'general' for complex research",
				"enum":        []string{"general"},
			},
			"task": map[string]interface{}{
				"type":        "string",
				"description": "The task description for the subagent",
			},
			"task_id": map[string]interface{}{
				"type":        "string",
				"description": "Optional; omit to auto-generate. Reuse to attach to an existing run (B 阶段).",
			},
		},
		"required": []string{"agent", "task"},
	}
}

func (t *SubagentTool) Metadata() types.ToolMetadata {
	// B1（评审 BLOCKER）：工具结果缓存毒化。delegate_to_agent 返回值从裸字符串改成
	// 信封后，AgentEngine 的 toolCache（LRU + 5min TTL，key = toolName+args MD5）会让
	// 父 LLM 在 5 分钟内混读裸字符串/信封两种形态。这里用 Extra["no_cache"]=true
	// （agent_execution.go:354-359 已支持）从根上关掉 delegate 的缓存。
	return types.ToolMetadata{
		ToolType: "builtin",
		Extra:    map[string]interface{}{"no_cache": true},
	}
}

// Execute 按 DelegateReturnMode 分支返回形态（设计 §14 遗留点 1，P2.2）：
//   - envelope（默认）：返回 *DelegateResult 信封（S1 方案 A）。错误路径折叠进信封
//     （评审 R1）：manager.Execute 出错时返回 Status=="error" 的信封 + nil error，
//     让错误态在 A 阶段对模型可见，而非走 toolObservationError 字符串分支。
//   - string：返回裸字符串 result.Output（S1 之前的兼容形态），错误直接透传，不做信封
//     折叠。FilesChanged/Status/Usage 等信息在该模式下不进工具返回值——纯兼容开关。
func (t *SubagentTool) Execute(ctx context.Context, input map[string]interface{}) (interface{}, error) {
	if t.manager == nil {
		return "", nil
	}

	agentName, _ := input["agent"].(string)
	task, _ := input["task"].(string)

	if agentName == "" || task == "" {
		return nil, errors.New("agent and task are required")
	}

	if t.manager.config != nil &&
		DelegateReturnModeOrDefault(t.manager.config.DelegateReturnMode) == DelegateReturnModeString {
		result, err := t.manager.ExecuteWithSession(ctx, t.sessionID, agentName, task)
		if err != nil {
			return nil, err
		}
		if result != nil {
			t.maybeReplayToParentMemory(ctx, agentName, task, result)
			return result.Output, nil
		}
		return "", nil
	}

	start := time.Now()
	result, err := t.manager.ExecuteWithSession(ctx, t.sessionID, agentName, task)

	env := DelegateResultFromResult(agentName, result, err)
	env.TaskID = uuid.NewString()
	if env.DurationMS == 0 {
		env.DurationMS = time.Since(start).Milliseconds()
	}

	if result != nil {
		t.maybeReplayToParentMemory(ctx, agentName, task, result)
	}
	return env, nil
}

const replayTaskMax = 2048
const replayOutputMax = 12000

func (t *SubagentTool) maybeReplayToParentMemory(ctx context.Context, agentName, task string, result *Result) {
	if t.manager == nil || t.manager.config == nil || !t.manager.config.ReplayToParentMemory {
		return
	}
	pm := ParentMemoryFromContext(ctx)
	if pm == nil || pm.Memory == nil {
		return
	}
	taskPreview := task
	if len(taskPreview) > replayTaskMax {
		taskPreview = taskPreview[:replayTaskMax] + "…"
	}
	out := result.Output
	if len(out) > replayOutputMax {
		out = out[:replayOutputMax] + "…"
	}
	label := "[subagent " + agentName + "] " + taskPreview
	if err := pm.Memory.SaveContext(ctx, map[string]interface{}{
		"input": label,
		"role":  "user",
	}, map[string]interface{}{"output": out}); err != nil {
		logger.Warn("[SubagentTool] replay to parent memory failed",
			slog.String("session_id", pm.SessionID),
			slog.String("agent", agentName),
			slog.String("error", err.Error()))
	}
}
