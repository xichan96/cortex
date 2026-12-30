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
	"sync/atomic"
	"time"

	agentfs "github.com/xichan96/cortex/agent/tools/builtin/fs"
	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/pkg/logger"
	sessionTools "github.com/xichan96/cortex/session/tools"
)

// ExecuteRequest is the host-facing execute payload accepted by DefinedTool.
type ExecuteRequest struct {
	SessionID         string
	Content           string
	Files             []FileAttachment
	ExtraSystemPrompt string
	Stream            bool
}

// FileAttachment is a file attached to an execute request.
type FileAttachment struct {
	Path    string
	Name    string
	Content []byte
}

// ToolDefinition is the serializable description of a defined tool.
type ToolDefinition struct {
	ID          string
	Name        string
	Description string
	Parameters  map[string]interface{}
	Metadata    ToolMetadataExt
}

// ToolMetadataExt is host-facing metadata produced by a tool call.
type ToolMetadataExt struct {
	Title       string                 `json:"title,omitempty"`
	Snapshot    string                 `json:"snapshot,omitempty"`
	Truncated   bool                   `json:"truncated,omitempty"`
	OutputPath  string                 `json:"output_path,omitempty"`
	Attachments []FileAttachment       `json:"attachments,omitempty"`
	Extra       map[string]interface{} `json:"extra,omitempty"`
}

// ToolContext is the execution context handed to a ToolExecutor.
type ToolContext struct {
	SessionID string
	MessageID string
	Agent     string
	Abort     <-chan struct{}
	CallID    string
	Extra     map[string]interface{}
	Messages  []MessageInfo
	Metadata  func(title string, metadata map[string]interface{})
	Ask       func(request PermissionRequest) error
}

// MessageInfo is a flattened view of one conversation message.
type MessageInfo struct {
	Role    string
	Content string
	Parts   []PartInfo
}

// PartInfo is a flattened view of one message part.
type PartInfo struct {
	Type   string
	Text   string
	Tool   string
	CallID string
	State  ToolState
	Input  map[string]interface{}
	Output string
	Error  string
}

// ToolState is the persisted state of one tool call.
type ToolState struct {
	Status   string                 `json:"status"`
	Input    map[string]interface{} `json:"input,omitempty"`
	Output   string                 `json:"output,omitempty"`
	Metadata map[string]interface{} `json:"metadata,omitempty"`
	Title    string                 `json:"title,omitempty"`
	Time     *ToolTime              `json:"time,omitempty"`
}

// ToolTime holds tool start and end timestamps in Unix milliseconds.
type ToolTime struct {
	Start int64 `json:"start"`
	End   int64 `json:"end,omitempty"`
}

// ToolResult is what a ToolExecutor returns on success.
type ToolResult struct {
	Title       string                 `json:"title"`
	Metadata    map[string]interface{} `json:"metadata"`
	Output      string                 `json:"output"`
	Attachments []FileAttachment       `json:"attachments,omitempty"`
}

// ToolExecutor implements a defined tool.
type ToolExecutor func(args map[string]interface{}, ctx ToolContext) (*ToolResult, error)

// DefinedTool is a host-defined tool: a ToolDefinition plus an executor.
type DefinedTool struct {
	definition  *ToolDefinition
	executor    ToolExecutor
	paramSchema map[string]interface{}
}

// NewDefinedTool returns a defined tool with the given identity and executor.
func NewDefinedTool(id, name, description string, executor ToolExecutor) *DefinedTool {
	return &DefinedTool{
		definition: &ToolDefinition{
			ID:          id,
			Name:        name,
			Description: description,
		},
		executor: executor,
	}
}

func (t *DefinedTool) WithParameters(params map[string]interface{}) *DefinedTool {
	t.definition.Parameters = params
	return t
}

func (t *DefinedTool) Name() string {
	return t.definition.Name
}

func (t *DefinedTool) Description() string {
	return t.definition.Description
}

func (t *DefinedTool) Schema() map[string]interface{} {
	if t.definition.Parameters != nil {
		return t.definition.Parameters
	}
	return map[string]interface{}{}
}

func (t *DefinedTool) Metadata() types.ToolMetadata {
	return types.ToolMetadata{
		ToolType: "builtin",
	}
}

func (t *DefinedTool) Execute(ctx context.Context, input map[string]interface{}) (interface{}, error) {
	if t.executor == nil {
		return nil, fmt.Errorf("tool %s: no executor (e.g. from DefinedToolFromJSON)", t.definition.Name)
	}
	var abortChan <-chan struct{}
	if ctx != nil {
		abortChan = ctx.Done()
	}

	var localMeta ToolMetadataExt
	toolCtx := ToolContext{
		Abort: abortChan,
		Metadata: func(title string, metadata map[string]interface{}) {
			localMeta.Title = title
			localMeta.Extra = metadata
		},
		Ask: func(request PermissionRequest) error {
			return ErrApprovalNotAvailable
		},
	}

	result, err := t.executor(input, toolCtx)
	if err != nil {
		return nil, err
	}

	return map[string]interface{}{
		"title":       result.Title,
		"metadata":    result.Metadata,
		"output":      result.Output,
		"attachments": result.Attachments,
	}, nil
}

func (t *DefinedTool) ToAgentTool() types.Tool {
	return &definedToolAdapter{
		tool: t,
	}
}

type definedToolAdapter struct {
	tool *DefinedTool
}

func (a *definedToolAdapter) Name() string                   { return a.tool.Name() }
func (a *definedToolAdapter) Description() string            { return a.tool.Description() }
func (a *definedToolAdapter) Schema() map[string]interface{} { return a.tool.Schema() }
func (a *definedToolAdapter) Metadata() types.ToolMetadata   { return a.tool.Metadata() }

func (a *definedToolAdapter) Execute(ctx context.Context, input map[string]interface{}) (interface{}, error) {
	return a.tool.Execute(ctx, input)
}

// PermissionRequest asks the host to approve one tool call.
type PermissionRequest struct {
	Permission string
	SessionID  string
	Input      map[string]interface{}
	Metadata   map[string]interface{}
}

// DefinedToolFromAgent adapts an agent tool to a DefinedTool. The result has
// no executor; it describes the tool for serialization only.
func DefinedToolFromAgent(agentTool types.Tool) *DefinedTool {
	id := agentTool.Name()
	if meta := agentTool.Metadata(); meta.SourceNodeName != "" {
		id = meta.SourceNodeName
	}
	return &DefinedTool{
		definition: &ToolDefinition{
			ID:          id,
			Name:        agentTool.Name(),
			Description: agentTool.Description(),
			Parameters:  agentTool.Schema(),
		},
		paramSchema: agentTool.Schema(),
	}
}

func (t *DefinedTool) ToJSON() (string, error) {
	data, err := json.Marshal(t.definition)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// DefinedToolFromJSON decodes a tool definition previously emitted by
// DefinedTool.ToJSON. The result has no executor.
func DefinedToolFromJSON(jsonStr string) (*DefinedTool, error) {
	var def ToolDefinition
	if err := json.Unmarshal([]byte(jsonStr), &def); err != nil {
		return nil, err
	}
	return &DefinedTool{
		definition: &def,
	}, nil
}

// ApprovalStore gates tool execution on user approval via ApprovalSender.
// Call SetSender before any tool that uses ActionAsk runs; if sender is nil,
// RequestApproval returns ErrApprovalNotAvailable immediately.
type ApprovalStore struct {
	mu      sync.Mutex
	pending map[string]chan approvalReply
	sender  ApprovalSender
	timeout time.Duration
	// emitters 按 sessionID 暴露审批请求事件的能力（由 factory 注入）。
	// 有了它，消费方（宿主的 WS 层）才能在**等待期间**看到请求；
	// 只有 SendToolApprovalRequest 回调的话，请求是发给了「某个 sender」，
	// 而上层协议层无从得知。
	emitters map[string]func(requestID, toolName, arguments string)
}

// approvalReply is the decision delivered to a waiting RequestApproval call.
// Reason is host-provided and only meaningful for denials; it is surfaced to
// the model by the pipeline authorizer so a blocked tool call can explain why
// (for example "command needs write permission; use the Write tool").
type approvalReply struct {
	approved bool
	reason   string
}

// ApprovalSender delivers approval requests and decisions to the host.
type ApprovalSender interface {
	SendToolApprovalRequest(sessionID, requestID, toolName, arguments string)
	SendToolApprovalResponse(sessionID, requestID, toolName string, approved bool)
}

// NewApprovalStore timeout 是**人工审批**的等待上限。
//
// 语义区分（重要）：
//   - timeout > 0：超时后自动拒绝并返回 ErrApprovalTimeout（旧的自动策略用法）
//   - timeout == 0：**永不超时**，一直等到用户答复或被 ctx 取消。
//     手动审批模式下必须用这个——用户可能几分钟后才回来看，静默拒绝
//     等于让任务白跑，而且用户根本不知道发生过什么。
//   - timeout < 0：按默认 5 分钟处理（历史行为）
func NewApprovalStore(timeout time.Duration) *ApprovalStore {
	if timeout < 0 {
		timeout = 5 * time.Minute
	}
	return &ApprovalStore{
		pending:  make(map[string]chan approvalReply),
		timeout:  timeout,
		emitters: make(map[string]func(requestID, toolName, arguments string)),
	}
}

// SetSessionEmitter 注册「把审批请求告诉消费方」的回调（每会话一个）。
// 传 nil 表示该会话不再需要（会话关闭时调用）。
func (s *ApprovalStore) SetSessionEmitter(sessionID string, fn func(requestID, toolName, arguments string)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if fn == nil {
		delete(s.emitters, sessionID)
		return
	}
	s.emitters[sessionID] = fn
}

func (s *ApprovalStore) SetSender(sender ApprovalSender) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sender = sender
}

func (s *ApprovalStore) RequestApproval(
	ctx context.Context,
	sessionID,
	toolName,
	arguments string,
) (approved bool, err error) {
	approved, _, err = s.RequestApprovalWithReason(ctx, sessionID, toolName, arguments)
	return approved, err
}

// RequestApprovalWithReason is RequestApproval plus the host's denial reason.
// A sender that only knows yes/no (Respond) yields an empty reason, preserving
// the v1.29 behavior for every existing caller.
func (s *ApprovalStore) RequestApprovalWithReason(
	ctx context.Context,
	sessionID,
	toolName,
	arguments string,
) (approved bool, reason string, err error) {
	s.mu.Lock()
	sender := s.sender
	s.mu.Unlock()
	if sender == nil {
		return false, "", ErrApprovalNotAvailable
	}

	requestID := generateRequestID()
	ch := make(chan approvalReply, 1)

	s.mu.Lock()
	s.pending[requestID] = ch
	s.mu.Unlock()

	sendRequest := func() {
		// 先让消费方看到「有请求在等」，再走 sender 回调（自动策略会立刻答复）。
		// 顺序很重要：事件必须在等待开始之前发出，否则消费方拿到时请求可能已被
		// 自动批准，用户看到一条已经失效的审批卡。
		s.mu.Lock()
		emit := s.emitters[sessionID]
		s.mu.Unlock()
		if emit != nil {
			emit(requestID, toolName, arguments)
		}
		sender.SendToolApprovalRequest(sessionID, requestID, toolName, arguments)
	}

	cleanup := func() {
		s.mu.Lock()
		delete(s.pending, requestID)
		s.mu.Unlock()
	}

	sendRequest()

	// timeout == 0 → 永不超时，一直等。见 NewApprovalStore 的语义说明。
	// 手动审批模式下会话会**卡在这里**直到用户答复或请求被取消——这是刻意的：
	// 没有人工答复就绝不往下执行（宁可卡住，也不静默执行危险操作）。
	if s.timeout <= 0 {
		select {
		case reply := <-ch:
			cleanup()
			sender.SendToolApprovalResponse(sessionID, requestID, toolName, reply.approved)
			return reply.approved, reply.reason, nil
		case <-ctx.Done():
			cleanup()
			return false, "", ctx.Err()
		}
	}

	timer := time.NewTimer(s.timeout)
	defer timer.Stop()

	select {
	case reply := <-ch:
		cleanup()
		sender.SendToolApprovalResponse(sessionID, requestID, toolName, reply.approved)
		return reply.approved, reply.reason, nil
	case <-ctx.Done():
		cleanup()
		return false, "", ctx.Err()
	case <-timer.C:
		cleanup()
		return false, "", ErrApprovalTimeout
	}
}

// approvalRespondTimeout bounds how long Respond blocks when the approval
// channel is full (the previous response has not been consumed yet, e.g. a
// double response). After the timeout the response is dropped rather than
// hanging the caller (HTTP/MCP gateway goroutine) forever. A var (not const)
// so tests can shorten it.
var approvalRespondTimeout = 5 * time.Second

// Respond delivers an approval decision to the pending RequestApproval waiter.
// It returns true if the decision was delivered, false if the requestID is
// unknown/cleaned up or the delivery timed out. Unlike the previous
// select-default drop, it blocks (up to approvalRespondTimeout) so a response
// is never silently lost while the waiter is still alive.
func (s *ApprovalStore) Respond(requestID string, approved bool) bool {
	return s.RespondWithReason(requestID, approved, "")
}

// RespondWithReason is Respond plus an optional denial reason. The reason is
// returned by RequestApprovalWithReason and included in the blocked tool
// result by the pipeline authorizer (empty keeps the generic message).
func (s *ApprovalStore) RespondWithReason(requestID string, approved bool, reason string) bool {
	s.mu.Lock()
	ch := s.pending[requestID]
	s.mu.Unlock()

	if ch == nil {
		return false // unknown / already cleaned up
	}
	timer := time.NewTimer(approvalRespondTimeout)
	defer timer.Stop()
	select {
	case ch <- approvalReply{approved: approved, reason: reason}:
		return true
	case <-timer.C:
		logger.Warn("[ApprovalStore] approval response timed out",
			slog.String("request_id", requestID),
			slog.Bool("approved", approved))
		return false
	}
}

func (s *ApprovalStore) Clear() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ch := range s.pending {
		select {
		case ch <- approvalReply{}:
		default:
		}
	}
	s.pending = make(map[string]chan approvalReply)
}

// ApprovalTool wraps a tool so dangerous calls require user approval.
type ApprovalTool struct {
	inner     types.Tool
	sessionID string
	store     *ApprovalStore
	dangerous map[string]bool
}

// NewApprovalTool wraps inner; names present in dangerous ask store before
// running.
func NewApprovalTool(inner types.Tool, sessionID string, store *ApprovalStore, dangerous map[string]bool) *ApprovalTool {
	return &ApprovalTool{
		inner:     inner,
		sessionID: sessionID,
		store:     store,
		dangerous: dangerous,
	}
}

func (a *ApprovalTool) Name() string {
	return a.inner.Name()
}

func (a *ApprovalTool) Description() string {
	return a.inner.Description()
}

func (a *ApprovalTool) Schema() map[string]interface{} {
	return a.inner.Schema()
}

func (a *ApprovalTool) Metadata() types.ToolMetadata {
	return a.inner.Metadata()
}

func (a *ApprovalTool) Execute(ctx context.Context, input map[string]interface{}) (interface{}, error) {
	toolName := a.inner.Name()

	if !a.dangerous[toolName] {
		return a.inner.Execute(ctx, input)
	}

	argsJSON, errMarshal := marshalJSON(input)
	if errMarshal != nil {
		return nil, fmt.Errorf("failed to marshal tool arguments: %w", errMarshal)
	}
	approved, err := a.store.RequestApproval(ctx, a.sessionID, toolName, argsJSON)

	if err != nil {
		// The approval channel itself failed (timeout / sender not available /
		// ctx cancelled). This is NOT a user veto — the user never said no. The
		// engine may have cancelled us (ctx.Err) or the approval flow is
		// unavailable; surface it as a plain error so nonFatalTool feeds it back
		// and the model can re-try or switch tools. A wrapped approval error must
		// never be misread as a rejection. (P4.2)
		return nil, fmt.Errorf("approval request failed for tool '%s': %w", toolName, err)
	}

	if !approved {
		// Unrecoverable user veto — must surface as a real error, never be
		// swallowed by nonFatalTool and fed back to the model.
		return nil, &ApprovalRejectedError{ToolName: toolName}
	}

	return a.inner.Execute(ctx, input)
}

func (a *ApprovalTool) RequiresApproval() bool {
	return true
}

func collectOutsideAbsPaths(workspace, toolName string, input map[string]interface{}) ([]string, error) {
	if workspace == "*" || strings.TrimSpace(workspace) == "" {
		return nil, nil
	}
	var raw []string
	add := func(p string) error {
		p = strings.TrimSpace(p)
		if p == "" {
			return nil
		}
		absW, absR, err := agentfs.ResolveAbsRequested(workspace, p)
		if err != nil {
			return err
		}
		inside, err := agentfs.WithinWorkspace(absW, absR)
		if err != nil {
			return err
		}
		if !inside {
			raw = append(raw, absR)
		}
		return nil
	}
	switch toolName {
	case "Read", "Write", "Edit":
		if p, ok := input["file_path"].(string); ok && p != "" {
			if err := add(p); err != nil {
				return nil, err
			}
		} else if p, ok := input["path"].(string); ok {
			if err := add(p); err != nil {
				return nil, err
			}
		}
	case "Glob":
		// The search root is `path` when present; otherwise the pattern itself
		// is relative to the workspace and cannot escape it.
		if p, ok := input["path"].(string); ok && p != "" {
			if err := add(p); err != nil {
				return nil, err
			}
		}
	case "Grep":
		if p, ok := input["path"].(string); ok && p != "" {
			if err := add(p); err != nil {
				return nil, err
			}
		}
	case "file":
		if p, ok := input["path"].(string); ok {
			if err := add(p); err != nil {
				return nil, err
			}
		}
		if tp, ok := input["target_path"].(string); ok && tp != "" {
			if err := add(tp); err != nil {
				return nil, err
			}
		}
	}
	seen := make(map[string]struct{}, len(raw))
	var out []string
	for _, p := range raw {
		c := filepath.Clean(p)
		if _, ok := seen[c]; ok {
			continue
		}
		seen[c] = struct{}{}
		out = append(out, c)
	}
	return out, nil
}

// ExternalPathApprovalTool requires approval when a call touches paths
// outside the workspace and the allowed extra roots.
type ExternalPathApprovalTool struct {
	// extraRoots 视同工作区的额外根（如技能目录），只影响「算不算外部」，
	// 不影响写权限——写仍受各工具自身的路径约束。
	extraRoots []string
	inner      types.Tool
	workspace  string
	sessionID  string
	store      *ApprovalStore
}

// NewExternalPathApprovalTool workspace 之外的路径要人工审批。
//
// extraReadRoots 里的路径**不算外部**：典型场景是宿主的技能目录——它不在
// 会话工作区里，但 agent 读它是正常且必要的（技能正文里就是这些路径）。
// 不给这个口子，模型每读一次技能文件就要用户点一次批准，几十次下来完全没法用。
func NewExternalPathApprovalTool(inner types.Tool, workspace, sessionID string, store *ApprovalStore, extraReadRoots ...string) *ExternalPathApprovalTool {
	return &ExternalPathApprovalTool{
		inner:      inner,
		workspace:  workspace,
		sessionID:  sessionID,
		store:      store,
		extraRoots: normalizeRoots(extraReadRoots),
	}
}

// isReadOnlyPathTool reports whether a path tool only reads. Extra read roots
// (skill directories, spilled tool output) are exempt from approval for these
// tools only; Write/Edit still need explicit approval to touch them.
func isReadOnlyPathTool(name string) bool {
	switch name {
	case "Read", "Glob", "Grep":
		return true
	default:
		return false
	}
}

// normalizeRoots 去空、去尾斜杠，保持绝对路径语义。
func normalizeRoots(roots []string) []string {
	out := make([]string, 0, len(roots))
	for _, r := range roots {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		out = append(out, strings.TrimRight(r, string(filepath.Separator)))
	}
	return out
}

func (e *ExternalPathApprovalTool) Name() string {
	return e.inner.Name()
}

func (e *ExternalPathApprovalTool) Description() string {
	return e.inner.Description()
}

func (e *ExternalPathApprovalTool) Schema() map[string]interface{} {
	return e.inner.Schema()
}

func (e *ExternalPathApprovalTool) Metadata() types.ToolMetadata {
	return e.inner.Metadata()
}

func (e *ExternalPathApprovalTool) Execute(ctx context.Context, input map[string]interface{}) (interface{}, error) {
	if e.workspace == "*" {
		return e.inner.Execute(ctx, input)
	}
	outside, err := collectOutsideAbsPaths(e.workspace, e.inner.Name(), input)
	if err != nil {
		return nil, err
	}
	// extraRoots（技能目录、工具落盘目录等）只对**读**工具免审批。写工具
	// （Write/Edit）即使目标在 extraRoots 下也照常走审批：这些根是宿主
	// 自己管理的目录，模型没有理由改它们，放行写权限等于把「可读」悄悄
	// 升级成「可写」。读工具仍享受免审批 + 内层 SafePath 放行。
	readTool := isReadOnlyPathTool(e.inner.Name())
	if len(outside) > 0 && len(e.extraRoots) > 0 && readTool {
		kept := outside[:0]
		for _, p := range outside {
			if !underAnyRoot(p, e.extraRoots) {
				kept = append(kept, p)
			}
		}
		outside = kept
	}
	// extraRoots 下的路径不算外部，但内层工具自己的 SafePath 仍只认
	// workspace；必须把这些根作为 approved prefix 传下去，否则「不算外部」
	// 只是跳过了审批，内层依旧报 path outside workspace。
	ctx2 := ctx
	if readTool {
		for _, root := range e.extraRoots {
			ctx2 = agentfs.ContextWithApprovedPrefix(ctx2, root)
		}
	}
	if len(outside) == 0 {
		return e.inner.Execute(ctx2, input)
	}
	payload := map[string]interface{}{
		"reason":             "external_workspace_paths",
		"absolute_paths":     outside,
		"workspace_root":     e.workspace,
		"original_arguments": input,
	}
	argsJSON, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal approval payload: %w", err)
	}
	approved, err := e.store.RequestApproval(ctx, e.sessionID, e.inner.Name(), string(argsJSON))
	if err != nil {
		return nil, fmt.Errorf("workspace path approval: %w", err)
	}
	if !approved {
		// Unrecoverable user veto — pass through, never recoverable.
		return nil, &ApprovalRejectedError{ToolName: e.inner.Name()}
	}
	for _, abs := range outside {
		ctx2 = agentfs.ContextWithApprovedPath(ctx2, abs)
		if strings.ContainsAny(abs, "*?[") {
			ctx2 = agentfs.ContextWithApprovedPrefix(ctx2, filepath.Dir(abs))
			continue
		}
		if st, err := os.Stat(abs); err == nil && st.IsDir() {
			ctx2 = agentfs.ContextWithApprovedPrefix(ctx2, abs)
		}
	}
	return e.inner.Execute(ctx2, input)
}

var approvalRequestIDCounter uint64

func generateRequestID() string {
	return fmt.Sprintf("%d-%d", time.Now().UnixNano(), atomic.AddUint64(&approvalRequestIDCounter, 1))
}

func marshalJSON(v interface{}) (string, error) {
	if v == nil {
		return "", nil
	}
	data, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// ApprovalError is a static approval failure.
type ApprovalError string

func (e ApprovalError) Error() string {
	return string(e)
}

// Approval failure values.
const (
	ErrApprovalTimeout      ApprovalError = "approval timeout"
	ErrApprovalNotAvailable ApprovalError = "approval not available in this context"
)

// ApprovalRejectedError marks a user denial of a tool approval. It is an
// unrecoverable user veto: feeding it back to the model as a recoverable
// {ok:false} result would make the model retry the very tool the user just
// refused, looping until the doom detector fires. Wrappers (nonFatalTool) must
// pass it through as a real error so the engine surfaces the veto instead of
// resuming the loop. Defined in session/tools so both the approval wrappers here
// and nonFatalTool (in session/tools) can share it without an import cycle.
type ApprovalRejectedError = sessionTools.ApprovalRejectedError

// underAnyRoot 路径是否落在任一根之下（含根本身）。
func underAnyRoot(path string, roots []string) bool {
	clean := filepath.Clean(path)
	for _, root := range roots {
		if clean == root {
			return true
		}
		if strings.HasPrefix(clean, root+string(filepath.Separator)) {
			return true
		}
	}
	return false
}
