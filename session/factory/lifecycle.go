package factory

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/xichan96/cortex/agent/hooks"
	"github.com/xichan96/cortex/agent/pipeline"
	agentTools "github.com/xichan96/cortex/agent/tools/builtin/fs"
	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/pkg/logger"
	"github.com/xichan96/cortex/pkg/shell"
	"github.com/xichan96/cortex/session"
	sessionAgent "github.com/xichan96/cortex/session/agent"
	sessionMem "github.com/xichan96/cortex/session/mem"
	"github.com/xichan96/cortex/session/statedir"
	sessionTools "github.com/xichan96/cortex/session/tools"
)

// defaultTraceDir returns the default trace output directory. A host that
// chose a custom memory persistence directory keeps traces under it; the
// stock layout puts traces in .cortex/traces next to .cortex/sessions.
func defaultTraceDir(cfg *Config) string {
	if cfg != nil && cfg.Memory.PersistDirectory != "" && filepath.Clean(cfg.Memory.PersistDirectory) != statedir.SessionsDir {
		return filepath.Join(cfg.Memory.PersistDirectory, "traces")
	}
	return statedir.TracesDir
}

func (f *sessionFactory) GetSession(sessionID string) *session.Session {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.sessions[sessionID]
}

// sessionMailbox 返回指定 session 的 mailbox（工具闭包用；读锁保护）。
func (f *sessionFactory) sessionMailbox(sessionID string) *sessionAgent.Mailbox {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.sessionMailboxes[sessionID]
}

// takeBackgroundManager removes and returns the session's background-shell
// manager.
//
// Lock boundary: the caller holds f.mu.
func (f *sessionFactory) takeBackgroundManager(sessionID string) *shell.BackgroundShellManager {
	mgr := f.sessionBgManagers[sessionID]
	delete(f.sessionBgManagers, sessionID)
	return mgr
}

// closeBackgroundManager cancels and waits for the session's background shells.
// The wait is bounded so a wedged process cannot hang shutdown; Close is
// idempotent, so calling it after the session already closed the same manager
// is safe. It is slow I/O and must run outside f.mu.
func closeBackgroundManager(sessionID string, mgr *shell.BackgroundShellManager) {
	if mgr == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), shell.DefaultBackgroundCloseTimeout)
	defer cancel()
	if err := mgr.Close(ctx); err != nil {
		logger.Warn("[session] background shells did not exit before close",
			slog.String("session_id", sessionID),
			slog.String("error", err.Error()))
	}
}

// CloseSession tears a session down. Only fast map bookkeeping happens under
// f.mu: the session loop drain, extension shutdown handlers, transcript
// fsyncs, and the bounded background-shell wait all run with the factory lock
// released, so a slow or wedged session cannot block other sessions.
func (f *sessionFactory) CloseSession(sessionID string) {
	f.mu.Lock()
	sess, exists := f.sessions[sessionID]
	delete(f.sessions, sessionID)
	sink := f.takeExtensionSink(sessionID)

	// Skill-derived pre-approvals and session-scoped approval decisions die
	// with the session.
	f.skillGrants.Reset(sessionID)
	f.forgetSessionApprovals(sessionID)
	// Per-session tool-policy evaluator cache dies with the session too.
	if f.approvalAuthorizer != nil {
		f.approvalAuthorizer.forgetSessionToolPolicy(sessionID)
	}
	// S3（评审 R5）：session 关闭 → mailbox Drop（显式回收孤儿结果）。
	mb := f.sessionMailboxes[sessionID]
	delete(f.sessionMailboxes, sessionID)
	// 审批请求发射器随会话一起注销：会话没了，再发也没人消费。
	f.approvalStore.SetSessionEmitter(sessionID, nil)
	// 进度监控器的窗口状态随会话一起丢弃。
	f.forgetProgressMonitor(sessionID)
	// S4（评审 RECOMMENDED-7）：唤醒适配器反注册 SubscribeAll。
	wake := f.sessionWakes[sessionID]
	delete(f.sessionWakes, sessionID)
	// 后台 shell 随会话终止：session.Close 已关闭同一个 manager，这里兜底
	// 回收工厂持有的句柄（Close 幂等），保证没有会话引用后任务不再存活。
	bgMgr := f.takeBackgroundManager(sessionID)
	// E2（评审 R2）：延迟发现缓存在此清理，与 mailbox 同位置。
	f.discoverMu.Lock()
	delete(f.sessionDeferredTools, sessionID)
	delete(f.sessionDiscoveredTools, sessionID)
	f.discoverMu.Unlock()
	// context-trace：map 摘除在锁内，Close（drain + fsync）在锁外。
	f.traceMu.Lock()
	tr := f.sessionTracers[sessionID]
	delete(f.sessionTracers, sessionID)
	f.traceMu.Unlock()

	subagentManager := f.subagentManager
	f.mu.Unlock()

	// P6-C：先停事件桥（取消订阅 + session_shutdown），再关 session loop。
	detachExtensionSink(sink, sess)
	if exists {
		sess.Close()
	}
	// Transcript 实时双写：flush + fsync + 释放文件锁。sess 缺失时兜底回收
	// 残留 writer；source-of-truth log 在 session loop 停止后再关闭（先 flush）。
	f.transcripts.StopLive(sessionID, sess)
	f.transcripts.StopSource(sessionID)
	if mb != nil {
		mb.Drop()
	}
	if wake != nil {
		wake.Close()
	}
	closeBackgroundManager(sessionID, bgMgr)
	if tr != nil {
		_ = tr.Close()
	}
	// S3/B1 铺路（评审 B2 BLOCKER）：释放该 session 派生的所有子代理 cancel。
	if subagentManager != nil {
		subagentManager.CloseSession(sessionID)
	}
}

// CloseAll tears down every session. Like CloseSession it snapshots the maps
// under f.mu and performs the slow teardown outside the lock.
func (f *sessionFactory) CloseAll() {
	f.mu.Lock()
	sessions := f.sessions
	f.sessions = make(map[string]*session.Session)

	bgManagers := f.sessionBgManagers
	f.sessionBgManagers = make(map[string]*shell.BackgroundShellManager)

	// Per-session tool-policy evaluator cache is no longer reachable.
	if f.approvalAuthorizer != nil {
		f.approvalAuthorizer.forgetAllSessionToolPolicies()
	}

	mailboxes := f.sessionMailboxes
	f.sessionMailboxes = make(map[string]*sessionAgent.Mailbox)
	wakes := f.sessionWakes
	f.sessionWakes = make(map[string]*sessionWakeSource)

	sinks := f.extensionEventSinks
	f.extensionEventSinks = make(map[string]*extensionEventSink)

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

	f.mu.Unlock()

	for sid, sess := range sessions {
		// P6-C：同 CloseSession，先派发 session_shutdown 再关闭 loop。
		detachExtensionSink(sinks[sid], sess)
		delete(sinks, sid)
		sess.Close()
	}
	// Extension sinks without a live session still need their shutdown event.
	for sid, sink := range sinks {
		detachExtensionSink(sink, nil)
		delete(sinks, sid)
	}
	for sid, mgr := range bgManagers {
		closeBackgroundManager(sid, mgr)
	}
	for _, mb := range mailboxes {
		mb.Drop()
	}
	for _, w := range wakes {
		w.Close()
	}
	for _, tr := range tracers {
		_ = tr.Close()
	}
	// Transcript 实时双写：全部 writer flush + fsync + 关闭。
	f.transcripts.StopAllLive()
	// P7-A：全部 source-of-truth log 一并关闭。
	f.transcripts.StopAllSources()
}

func (f *sessionFactory) GetTools() []types.Tool {
	return f.tools.GetAll()
}

func (f *sessionFactory) GetToolPipeline() *pipeline.Pipeline {
	return f.toolPipeline
}

// GetSkills reports the indexed skills as metadata only. Prompt is left empty
// on purpose: bodies are lazy (see the "skill" tool and
// agentskills.Index.LoadBody), so eager body caching no longer happens.
func (f *sessionFactory) GetSkills() []*Skill {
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

func (f *sessionFactory) RespondToolApproval(requestID string, approved bool) {
	f.RespondToolApprovalWithReason(requestID, approved, "")
}

func (f *sessionFactory) RespondToolApprovalWithReason(requestID string, approved bool, reason string) {
	if f.approvalStore != nil {
		f.approvalStore.RespondWithReason(requestID, approved, reason)
	}
}

// SaveSessionSnapshot writes JSON with GetChatHistory-shaped messages (windowed), not a full DB export.
func (f *sessionFactory) SaveSessionSnapshot(ctx context.Context, sessionID string, dir string) (string, error) {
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

func (f *sessionFactory) RestoreSessionSnapshot(ctx context.Context, sessionID string, snapPath string) error {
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
			resolved := sessionMem.ResolveUserID("", f.config.LongTermMemory.DefaultUserID)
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
func (f *sessionFactory) pipelineHandlesApproval() bool {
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
func (f *sessionFactory) wrapSessionTool(t types.Tool, sessionID string, senderAdapter *toolEventSenderAdapter, needApproval map[string]bool) types.Tool {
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
	wrapped = sessionTools.WrapToolResultLimiter(wrapped, f.config.Tools.ResultLimiterMaxBytes, f.config.Tools.ResultLimiterMaxStringBytes)
	wrapped = sessionTools.WrapNonFatalTool(wrapped)
	wrapped = sessionTools.WrapLoopDetection(wrapped, sessionID, f.loopDetector, senderAdapter)
	wrapped = f.wrapProgressJudge(wrapped, sessionID)
	// Schema augmentation sits outermost so the model sees the augmented
	// properties while execution still flows through every wrapper above.
	return f.applySessionToolSchema(sessionID, wrapped)
}

// discoverTool injects one Deferred tool into the agent's tool list (E2).
//
//   - 幂等：工具在 sessionDeferredTools 里命中即 delete；已发现/不存在返回
//     sessionTools.ErrToolNotFound，tool_search 不再报告为「新发现」。
//   - 并发安全（评审 BLOCKER B2）：tool_search 可在工具执行 goroutine 内并行，
//     所有对 sessionDeferredTools/sessionDiscoveredTools 的读写都受 discoverMu 保护；
//     delete 也在锁内。
//   - 上限（评审 R1）：session 已发现数达到 config.Tools.MaxDiscoveredTools（>0）
//     后拒绝继续注入。
//
// injectFn 是 engine.AddTools 的延迟绑定闭包（在锁外调用：AddTools 拿 ae.mu，
// 与 discoverMu 无关，不会死锁）。测试注入可替换为记录函数。
func (f *sessionFactory) discoverTool(sessionID, name string, injectFn func([]types.Tool)) error {
	f.discoverMu.Lock()
	discovered := f.sessionDiscoveredTools[sessionID]
	if capLimit := f.config.Tools.MaxDiscoveredTools; capLimit > 0 && len(discovered) >= capLimit {
		f.discoverMu.Unlock()
		return sessionTools.ErrToolNotFound(name)
	}
	deferred, ok := f.sessionDeferredTools[sessionID]
	if !ok || deferred == nil {
		f.discoverMu.Unlock()
		return sessionTools.ErrToolNotFound(name)
	}
	wrapped, exists := deferred[name]
	if !exists {
		f.discoverMu.Unlock()
		return sessionTools.ErrToolNotFound(name)
	}
	delete(deferred, name)
	f.sessionDiscoveredTools[sessionID] = append(discovered, name)
	total := len(f.sessionDiscoveredTools[sessionID])
	f.discoverMu.Unlock()

	injectFn([]types.Tool{wrapped})
	logger.Info("[session] Discovered deferred tool via tool_search",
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

func (f *sessionFactory) Shutdown(ctx context.Context) error {
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()

	done := make(chan error, 1)
	go func() {
		// Snapshot and detach state under f.mu; every slow or potentially
		// blocking operation (session drain, fsync, bounded shell wait, MCP /
		// LTM teardown) runs after the lock is released. A Shutdown that times
		// out must never leave the factory lock held forever.
		f.mu.Lock()
		if f.shutdownStarted {
			// A previous Shutdown (possibly one that returned on timeout) owns
			// the cleanup; starting another teardown would close the same
			// managers concurrently.
			f.mu.Unlock()
			done <- nil
			return
		}
		f.shutdownStarted = true
		sessions := f.sessions
		f.sessions = make(map[string]*session.Session)
		bgManagers := f.sessionBgManagers
		f.sessionBgManagers = make(map[string]*shell.BackgroundShellManager)
		if f.approvalAuthorizer != nil {
			f.approvalAuthorizer.forgetAllSessionToolPolicies()
		}
		// context-trace：map 摘除在锁内，Close（drain + fsync）在锁外。
		f.traceMu.Lock()
		tracers := f.sessionTracers
		f.sessionTracers = make(map[string]hooks.Tracer)
		f.traceMu.Unlock()
		subagentManager := f.subagentManager
		mcpManager := f.mcpManager
		longTermMem := f.longTermMem
		f.longTermMem = nil
		f.mu.Unlock()

		for _, sess := range sessions {
			sess.Close()
		}
		for sid, mgr := range bgManagers {
			closeBackgroundManager(sid, mgr)
		}

		// Transcript 实时双写：buffer 仍可读，sync + fsync 后关闭文件。
		f.transcripts.StopAllLive()
		// P7-A：source-of-truth log 同样 sync 后关闭。
		f.transcripts.StopAllSources()

		// context-trace：Shutdown 也必须 drain + fsync + close 掉 recorder，
		// 否则进程退出会丢掉队列里最后一批事件。
		for _, tr := range tracers {
			_ = tr.Close()
		}

		if resettable, ok := f.budget.(interface{ ResetAll() }); ok {
			resettable.ResetAll()
		}

		if subagentManager != nil {
			subagentManager.Close()
		}

		if mcpManager != nil {
			mcpManager.Close()
		}

		if longTermMem != nil {
			longTermMem.Stop()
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

func loadBuiltinTools(reg *sessionTools.Registry, workspace string, fsObservation bool) error {
	readTool := agentTools.NewReadTool(workspace)
	writeTool := agentTools.NewWriteTool(workspace)
	editTool := agentTools.NewEditTool(workspace)
	if fsObservation {
		// Read-before-write policy: Read records what this session saw and
		// Write/Edit refuse to touch a file the session never read.
		readTool = agentTools.NewObservingReadTool(workspace)
		writeTool = agentTools.NewObservingWriteTool(workspace)
		editTool = agentTools.NewObservingEditTool(workspace)
	}
	builtinTools := []types.Tool{
		readTool,
		writeTool,
		editTool,
		sessionTools.NewBashTool(workspace),
		sessionTools.NewGlobTool(workspace),
		sessionTools.NewGrepTool(workspace),
		sessionTools.NewQuestionTool(),
		sessionTools.NewJobKillTool(),
		sessionTools.NewJobOutputTool(),
		sessionTools.NewWebFetchTool(),
		sessionTools.NewWebSearchTool(),
		sessionTools.NewTodoTool(),
		sessionTools.NewMCPClientTool(),
	}
	for _, t := range builtinTools {
		if err := reg.Register(t); err != nil {
			return err
		}
	}
	return nil
}
