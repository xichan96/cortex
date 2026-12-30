package factory

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/approval"
	"github.com/xichan96/cortex/agent/pipeline"
	agentfs "github.com/xichan96/cortex/agent/tools/builtin/fs"
	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/session/factory/internal/homecfg"
	"github.com/xichan96/cortex/session/permission"
	"github.com/xichan96/cortex/session/tools"
)

// fakeApprovalBridge is a Bridge that answers every request with a fixed
// decision and records the request it received. Auto allow/deny is enough for
// the pipeline tests; request mapping is asserted from LastRequest.
type fakeApprovalBridge struct {
	mu        sync.Mutex
	requests  []approval.BridgeRequest
	approved  bool
	cancelled bool
	err       error
}

func (b *fakeApprovalBridge) Request(_ context.Context, req approval.BridgeRequest) (approval.BridgeResponse, error) {
	b.mu.Lock()
	b.requests = append(b.requests, req)
	b.mu.Unlock()
	if b.err != nil {
		return approval.BridgeResponse{ID: req.ID}, b.err
	}
	return approval.BridgeResponse{ID: req.ID, Approved: b.approved, Cancelled: b.cancelled}, nil
}

func (b *fakeApprovalBridge) Calls() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.requests)
}

func (b *fakeApprovalBridge) LastRequest() approval.BridgeRequest {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.requests) == 0 {
		return approval.BridgeRequest{}
	}
	return b.requests[len(b.requests)-1]
}

func TestBridgeBrokerMapsRequestFields(t *testing.T) {
	bridge := &fakeApprovalBridge{approved: true}
	broker := &bridgeBroker{bridge: bridge}

	resp, err := broker.Request(context.Background(), approval.ApprovalRequest{
		ID:         "call-42",
		SessionID:  "sess-7",
		TurnID:     "turn-3",
		ToolCallID: "call-42",
		ToolName:   "Bash",
		Args:       map[string]any{"command": "ls -la"},
		Timeout:    90 * time.Second,
	})
	if err != nil {
		t.Fatalf("Request: %v", err)
	}
	if !resp.Allowed() {
		t.Fatalf("response = %+v, want allow", resp)
	}

	if bridge.Calls() != 1 {
		t.Fatalf("bridge calls = %d, want 1", bridge.Calls())
	}
	req := bridge.LastRequest()
	if req.Kind != approval.KindApproval {
		t.Fatalf("kind = %q, want %q", req.Kind, approval.KindApproval)
	}
	if req.ID != "call-42" {
		t.Fatalf("id = %q, want the tool-call id call-42", req.ID)
	}
	if req.Title != "Bash" {
		t.Fatalf("title = %q, want the tool name Bash", req.Title)
	}
	if req.SessionID != "sess-7" || req.TurnID != "turn-3" {
		t.Fatalf("session/turn = %q/%q, want sess-7/turn-3", req.SessionID, req.TurnID)
	}
	if req.Timeout != 90*time.Second {
		t.Fatalf("timeout = %v, want 90s", req.Timeout)
	}
	var payload map[string]any
	if err := json.Unmarshal(req.Payload, &payload); err != nil {
		t.Fatalf("payload is not JSON: %v (%q)", err, req.Payload)
	}
	if payload["command"] != "ls -la" {
		t.Fatalf("payload = %q, want command=ls -la", req.Payload)
	}
}

func TestBridgeBrokerDecisions(t *testing.T) {
	tests := []struct {
		name      string
		approved  bool
		cancelled bool
		wantAllow bool
		wantErr   bool
		reason    string
	}{
		{name: "approved allows", approved: true, wantAllow: true},
		{name: "rejected denies", approved: false, reason: "approval denied"},
		{name: "cancelled denies", cancelled: true, reason: "approval cancelled"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			broker := &bridgeBroker{bridge: &fakeApprovalBridge{approved: tc.approved, cancelled: tc.cancelled}}
			resp, err := broker.Request(context.Background(), approval.ApprovalRequest{ToolName: "Bash"})
			if err != nil {
				t.Fatalf("a bridge decision must not become an error: %v", err)
			}
			if resp.Allowed() != tc.wantAllow {
				t.Fatalf("allowed = %v, want %v (resp=%+v)", resp.Allowed(), tc.wantAllow, resp)
			}
			if !tc.wantAllow && resp.Reason != tc.reason {
				t.Fatalf("reason = %q, want %q", resp.Reason, tc.reason)
			}
		})
	}
}

func TestBridgeBrokerReturnsBridgeErrorUnchanged(t *testing.T) {
	wantErr := errors.New("ui disconnected")
	broker := &bridgeBroker{bridge: &fakeApprovalBridge{err: wantErr}}

	_, err := broker.Request(context.Background(), approval.ApprovalRequest{ToolName: "Bash"})
	if !errors.Is(err, wantErr) {
		t.Fatalf("err = %v, want the bridge error unchanged", err)
	}
}

// bridgeFunc adapts a function to approval.Bridge for one-off test cases.
type bridgeFunc func(context.Context, approval.BridgeRequest) (approval.BridgeResponse, error)

func (f bridgeFunc) Request(ctx context.Context, req approval.BridgeRequest) (approval.BridgeResponse, error) {
	return f(ctx, req)
}

func TestBridgeBrokerResponseErrorIsAnError(t *testing.T) {
	broker := &bridgeBroker{bridge: bridgeFunc(func(context.Context, approval.BridgeRequest) (approval.BridgeResponse, error) {
		return approval.BridgeResponse{Error: "render failed"}, nil
	})}
	_, err := broker.Request(context.Background(), approval.ApprovalRequest{ToolName: "Bash"})
	if err == nil || !strings.Contains(err.Error(), "render failed") {
		t.Fatalf("err = %v, want the UI error surfaced", err)
	}
}

func TestBridgeBrokerMissingBridgeIsUnavailable(t *testing.T) {
	_, err := (&bridgeBroker{}).Request(context.Background(), approval.ApprovalRequest{ToolName: "Bash"})
	if !errors.Is(err, approval.ErrApprovalUnavailable) {
		t.Fatalf("err = %v, want ErrApprovalUnavailable", err)
	}
}

func TestBridgeBrokerUnmarshalableArgsFailsClosed(t *testing.T) {
	bridge := &fakeApprovalBridge{approved: true}
	broker := &bridgeBroker{bridge: bridge}

	_, err := broker.Request(context.Background(), approval.ApprovalRequest{
		ToolName: "Bash",
		Args:     map[string]any{"bad": func() {}},
	})
	if err == nil {
		t.Fatal("unmarshalable args must return an error")
	}
	if bridge.Calls() != 0 {
		t.Fatalf("bridge calls = %d, want 0 when the payload cannot be built", bridge.Calls())
	}
}

// newBridgePipelineFactory builds an approval-mode factory whose ask rule
// names ask_tool, mirroring the wiring verified in pipeline_approval_test.go.
func newBridgePipelineFactory(t *testing.T, opts ...Option) *sessionFactory {
	t.Helper()
	cfg := getTestConfig()
	cfg.Provider.Type = "mock"
	cfg.ToolPipeline.Enabled = true
	cfg.ToolPipeline.Authorizer = ToolPipelineAuthorizerApproval
	cfg.Tools.ApprovalRequired = []string{"ask_tool"}

	raw, err := New(cfg, opts...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	df := raw.(*sessionFactory)
	t.Cleanup(func() {
		df.CloseAll()
		_ = df.Shutdown(context.Background())
	})
	return df
}

func TestNewFactoryWithUIBridgeRoutesAskDecisions(t *testing.T) {
	tests := []struct {
		name      string
		approved  bool
		wantRuns  int
		wantError bool
	}{
		{name: "allow executes", approved: true, wantRuns: 1},
		{name: "deny blocks", approved: false, wantRuns: 0, wantError: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			bridge := &fakeApprovalBridge{approved: tc.approved}
			df := newBridgePipelineFactory(t, WithUIBridge(bridge))

			p := df.GetToolPipeline()
			if p == nil {
				t.Fatal("GetToolPipeline() = nil, want an approval pipeline")
			}
			tool := &countingPipeTool{name: "ask_tool"}
			res, err := p.ExecuteOne(context.Background(), &pipeline.Call{
				ID:        "call-42",
				Name:      "ask_tool",
				Tool:      tool,
				SessionID: "sess-bridge",
				TurnID:    "turn-7",
				Args:      map[string]any{"command": "ls"},
			})
			if err != nil {
				t.Fatalf("ExecuteOne: %v", err)
			}
			if res.IsError != tc.wantError {
				t.Fatalf("result = %q (isError=%v), want isError=%v", res.Text(), res.IsError, tc.wantError)
			}
			if tool.CallCount() != tc.wantRuns {
				t.Fatalf("tool calls = %d, want %d", tool.CallCount(), tc.wantRuns)
			}
			if bridge.Calls() != 1 {
				t.Fatalf("bridge calls = %d, want 1", bridge.Calls())
			}
			req := bridge.LastRequest()
			if req.Kind != approval.KindApproval || req.Title != "ask_tool" {
				t.Fatalf("bridge request = %+v, want kind=approval title=ask_tool", req)
			}
			if req.SessionID != "sess-bridge" || req.TurnID != "turn-7" {
				t.Fatalf("bridge routing = %q/%q, want sess-bridge/turn-7", req.SessionID, req.TurnID)
			}
		})
	}
}

// TestNewFactoryWithUIBridgeErrorFailsClosed pins the fail-closed rule: a
// broken bridge must block execution, not fall through to another channel.
func TestNewFactoryWithUIBridgeErrorFailsClosed(t *testing.T) {
	bridge := &fakeApprovalBridge{err: errors.New("ui disconnected")}
	df := newBridgePipelineFactory(t, WithUIBridge(bridge))

	tool := &countingPipeTool{name: "ask_tool"}
	res, err := df.GetToolPipeline().ExecuteOne(context.Background(), &pipeline.Call{
		ID:   "call-err",
		Name: "ask_tool",
		Tool: tool,
	})
	if err != nil {
		t.Fatalf("ExecuteOne: %v", err)
	}
	if !res.IsError || !strings.Contains(res.Text(), "ui disconnected") {
		t.Fatalf("result = %q (isError=%v), want a fail-closed authorization error", res.Text(), res.IsError)
	}
	if tool.CallCount() != 0 {
		t.Fatalf("tool executed %d times with a broken bridge, want 0", tool.CallCount())
	}
	if bridge.Calls() != 1 {
		t.Fatalf("bridge calls = %d, want 1", bridge.Calls())
	}
}

// TestNewFactoryWithoutUIBridgeKeepsApprovalStore is the compatibility
// case: no bridge means the ApprovalStore sender still answers ask decisions.
func TestNewFactoryWithoutUIBridgeKeepsApprovalStore(t *testing.T) {
	df := newBridgePipelineFactory(t)
	sender := &capturingApprovalSender{store: df.approvalStore, approve: true}
	df.approvalStore.SetSender(sender)

	tool := &countingPipeTool{name: "ask_tool"}
	res, err := df.GetToolPipeline().ExecuteOne(context.Background(), &pipeline.Call{
		ID:        "call-store",
		Name:      "ask_tool",
		Tool:      tool,
		SessionID: "sess-store",
	})
	if err != nil {
		t.Fatalf("ExecuteOne: %v", err)
	}
	if res.IsError {
		t.Fatalf("approved tool returned an error result: %s", res.Text())
	}
	if tool.CallCount() != 1 {
		t.Fatalf("tool calls = %d, want 1", tool.CallCount())
	}
	if n, sessionID, _, toolName, _ := sender.Snapshot(); n != 1 || sessionID != "sess-store" || toolName != "ask_tool" {
		t.Fatalf("ApprovalStore sender got requests=%d session=%q tool=%q, want 1/sess-store/ask_tool", n, sessionID, toolName)
	}
}

// TestWithUIBridgeLeavesNonApprovalPipelinesAlone covers the compatibility
// rules: the option must not route anything when the pipeline is disabled or
// uses the allow_all authorizer.
func TestWithUIBridgeLeavesNonApprovalPipelinesAlone(t *testing.T) {
	t.Run("pipeline disabled", func(t *testing.T) {
		cfg := getTestConfig()
		cfg.Provider.Type = "mock"
		bridge := &fakeApprovalBridge{approved: true}

		raw, err := New(cfg, WithUIBridge(bridge))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		df := raw.(*sessionFactory)
		t.Cleanup(func() {
			df.CloseAll()
			_ = df.Shutdown(context.Background())
		})
		if df.GetToolPipeline() != nil {
			t.Fatal("pipeline = non-nil with ToolPipeline.Enabled=false")
		}
		if bridge.Calls() != 0 {
			t.Fatalf("bridge calls = %d, want 0", bridge.Calls())
		}
	})

	t.Run("allow_all authorizer", func(t *testing.T) {
		cfg := getTestConfig()
		cfg.Provider.Type = "mock"
		cfg.ToolPipeline.Enabled = true
		bridge := &fakeApprovalBridge{approved: false}

		raw, err := New(cfg, WithUIBridge(bridge))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		df := raw.(*sessionFactory)
		t.Cleanup(func() {
			df.CloseAll()
			_ = df.Shutdown(context.Background())
		})
		tool := &countingPipeTool{name: "free_tool"}
		res, err := df.GetToolPipeline().ExecuteOne(context.Background(), &pipeline.Call{
			ID:   "call-free",
			Name: "free_tool",
			Tool: tool,
		})
		if err != nil {
			t.Fatalf("ExecuteOne: %v", err)
		}
		if res.IsError {
			t.Fatalf("allow_all pipeline blocked the tool: %s", res.Text())
		}
		if tool.CallCount() != 1 || bridge.Calls() != 0 {
			t.Fatalf("tool calls = %d bridge calls = %d, want 1/0", tool.CallCount(), bridge.Calls())
		}
	})
}

// TestApprovalStoreEmitsRequest 审批请求必须在**等待之前**推给消费方。
// 没有这条事件，上层无从得知"有个审批在等"，用户只能等超时。
func TestApprovalStoreEmitsRequest(t *testing.T) {
	store := NewApprovalStore(time.Second)
	var gotID, gotTool string
	store.SetSessionEmitter("s1", func(requestID, toolName, arguments string) {
		gotID, gotTool = requestID, toolName
	})
	store.SetSender(&autoApproveSender{store: store})

	approved, err := store.RequestApproval(context.Background(), "s1", "Bash", `{"command":"ls"}`)
	if err != nil || !approved {
		t.Fatalf("approved=%v err=%v", approved, err)
	}
	if gotID == "" || gotTool != "Bash" {
		t.Fatalf("emitter not called: id=%q tool=%q", gotID, gotTool)
	}
}

// TestApprovalStoreManualBlocks 手动模式下没有回应时阻塞到超时。
func TestApprovalStoreManualBlocks(t *testing.T) {
	store := NewApprovalStore(80 * time.Millisecond)
	store.SetSessionEmitter("s2", func(string, string, string) {})
	// 不设 sender 的自动答复：只有 emitter，没有人工回应
	store.SetSender(&noopSender{})

	start := time.Now()
	approved, err := store.RequestApproval(context.Background(), "s2", "Bash", "{}")
	elapsed := time.Since(start)
	if approved {
		t.Fatal("should not be approved without a responder")
	}
	if err == nil {
		t.Fatal("expected timeout error")
	}
	if elapsed < 50*time.Millisecond {
		t.Fatalf("returned too early (%v)，应当等到超时", elapsed)
	}
}

type autoApproveSender struct {
	store *ApprovalStore
}

func (s *autoApproveSender) SendToolApprovalRequest(sessionID, requestID, toolName, arguments string) {
	go s.store.Respond(requestID, true)
}
func (s *autoApproveSender) SendToolApprovalResponse(string, string, string, bool) {}

type noopSender struct{}

func (s *noopSender) SendToolApprovalRequest(string, string, string, string) {}
func (s *noopSender) SendToolApprovalResponse(string, string, string, bool)  {}

// TestApprovalStoreNoTimeoutWaitsForever timeout=0 表示永不超时：
// 没有答复就一直等，直到 ctx 取消。手动审批模式依赖这个语义。
func TestApprovalStoreNoTimeoutWaitsForever(t *testing.T) {
	store := NewApprovalStore(0)
	store.SetSessionEmitter("s3", func(string, string, string) {})
	store.SetSender(&noopSender{})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		approved, err := store.RequestApproval(ctx, "s3", "Bash", "{}")
		if approved {
			done <- nil
			return
		}
		done <- err
	}()

	// 远超任何合理的"默认超时"，仍然不该返回
	select {
	case <-done:
		t.Fatal("RequestApproval returned without an answer (should wait forever)")
	case <-time.After(300 * time.Millisecond):
		// 正确：还在等
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected ctx error after cancel")
		}
	case <-time.After(time.Second):
		t.Fatal("did not return after ctx cancel")
	}
}

// TestExtraReadRootsSkipApproval 技能目录这类额外可读根不该触发审批——
// 否则模型每读一次技能文件都要用户点一次，几十次下来没法用。
func TestExtraReadRootsSkipApproval(t *testing.T) {
	store := NewApprovalStore(0)
	asked := false
	store.SetSessionEmitter("s", func(string, string, string) { asked = true })
	store.SetSender(&noopSender{})

	inner := &fakePathTool{}
	tool := NewExternalPathApprovalTool(inner, "/work", "s", store, "/data/skills")

	// 技能目录内的路径：直接执行，不审批
	if _, err := tool.Execute(context.Background(), map[string]interface{}{
		"path": "/data/skills/dojo-api/SKILL.md",
	}); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if asked {
		t.Error("技能目录内的读取不应触发审批")
	}

	// 真正的外部路径：仍要审批（这里会阻塞，用带超时的 store 单独验）
	store2 := NewApprovalStore(30 * time.Millisecond)
	store2.SetSender(&noopSender{})
	tool2 := NewExternalPathApprovalTool(inner, "/work", "s", store2, "/data/skills")
	if _, err := tool2.Execute(context.Background(), map[string]interface{}{
		"path": "/etc/passwd",
	}); err == nil {
		t.Error("/etc/passwd 仍应走审批（并因无人答复而失败）")
	}
}

type fakePathTool struct{}

func (f *fakePathTool) Name() string                   { return "Read" }
func (f *fakePathTool) Description() string            { return "fake" }
func (f *fakePathTool) Schema() map[string]interface{} { return nil }
func (f *fakePathTool) Metadata() types.ToolMetadata   { return types.ToolMetadata{} }
func (f *fakePathTool) Execute(context.Context, map[string]interface{}) (interface{}, error) {
	return "ok", nil
}

// TestExtraReadRootsReachInnerTool 回归：extraRoots 只跳过外层审批还不够，
// 内层工具自己的 SafePath 也必须把技能目录当成已批准前缀；否则 Read 仍报
// "path outside workspace"（线上读 skill scripts 实测）。
func TestExtraReadRootsReachInnerTool(t *testing.T) {
	skills := t.TempDir()
	file := filepath.Join(skills, "dojo-weekly-report", "scripts", "publish.py")
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("print(1)\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	store := NewApprovalStore(0)
	store.SetSender(&noopSender{})
	tool := NewExternalPathApprovalTool(&safePathReadTool{workspace: t.TempDir()}, t.TempDir(), "s", store, skills)

	if _, err := tool.Execute(context.Background(), map[string]interface{}{
		"path": file,
	}); err != nil {
		t.Fatalf("extra read root must reach the inner tool: %v", err)
	}
}

type safePathReadTool struct{ workspace string }

func (t *safePathReadTool) Name() string                   { return "Read" }
func (t *safePathReadTool) Description() string            { return "safe path read" }
func (t *safePathReadTool) Schema() map[string]interface{} { return nil }
func (t *safePathReadTool) Metadata() types.ToolMetadata   { return types.ToolMetadata{} }
func (t *safePathReadTool) Execute(ctx context.Context, input map[string]interface{}) (interface{}, error) {
	p, _ := input["path"].(string)
	if p == "" {
		p, _ = input["file_path"].(string)
	}
	return agentfs.SafePath(ctx, t.workspace, p)
}

// reasonSender answers every approval request with a fixed decision + reason.
type reasonSender struct {
	store    *ApprovalStore
	approved bool
	reason   string
}

func (s reasonSender) SendToolApprovalRequest(_, requestID, _, _ string) {
	go s.store.RespondWithReason(requestID, s.approved, s.reason)
}

func (s reasonSender) SendToolApprovalResponse(_, _, _ string, _ bool) {}

func TestApprovalStoreRespondWithReason(t *testing.T) {
	store := NewApprovalStore(0)
	store.SetSender(reasonSender{store: store, approved: false, reason: "命令不在只读白名单；请改用 Read/Write 工具"})

	approved, reason, err := store.RequestApprovalWithReason(context.Background(), "s1", "Bash", `{"command":"rm x"}`)
	if err != nil {
		t.Fatalf("RequestApprovalWithReason: %v", err)
	}
	if approved {
		t.Fatal("approved = true, want denial")
	}
	if !strings.Contains(reason, "只读白名单") {
		t.Fatalf("reason = %q, want host reason", reason)
	}

	// The reason-less API keeps working and still sees the decision.
	store2 := NewApprovalStore(0)
	store2.SetSender(reasonSender{store: store2, approved: false, reason: "ignored"})
	approved, err = store2.RequestApproval(context.Background(), "s1", "Bash", "{}")
	if err != nil || approved {
		t.Fatalf("RequestApproval = %v/%v, want false/nil", approved, err)
	}
}

// TestApprovalStoreRespondTimesOutWhenChannelFull covers the bounded delivery
// path: a duplicate response must not hang the caller when the pending channel
// is already full.
func TestApprovalStoreRespondTimesOutWhenChannelFull(t *testing.T) {
	old := approvalRespondTimeout
	approvalRespondTimeout = 20 * time.Millisecond
	defer func() { approvalRespondTimeout = old }()

	store := NewApprovalStore(0)
	ch := make(chan approvalReply, 1)
	ch <- approvalReply{approved: true}
	store.pending["req-full"] = ch

	start := time.Now()
	if store.Respond("req-full", false) {
		t.Fatal("Respond = true, want false when the channel is full")
	}
	if elapsed := time.Since(start); elapsed < 10*time.Millisecond {
		t.Fatalf("Respond returned after %v, want it to wait for the timeout", elapsed)
	}
}

// TestPipelineDenialReasonReachesModel pins the wire from the approval broker
// to the blocked tool result: hosts can tell the model *why* it was denied.
func TestPipelineDenialReasonReachesModel(t *testing.T) {
	tool := &countingPipeTool{name: "ask_tool"}
	broker := &recordingApprovalBroker{
		decision: approval.ActionDeny,
		reason:   "需要写权限：请改用 Write 工具",
	}
	p := pipeline.New(pipeline.Config{Authorizer: newPermissionAuthorizer(nil, []string{"ask_tool"}, broker)})

	res, err := p.ExecuteOne(context.Background(), &pipeline.Call{ID: "c-reason", Name: tool.name, Tool: tool})
	if err != nil {
		t.Fatalf("ExecuteOne: %v", err)
	}
	if !res.IsError {
		t.Fatalf("denied tool must return an error result, got %q", res.Text())
	}
	if !strings.Contains(res.Text(), "需要写权限") {
		t.Fatalf("result = %q, want host denial reason", res.Text())
	}
	if tool.CallCount() != 0 {
		t.Fatalf("tool calls = %d, want 0", tool.CallCount())
	}
}

type policyCheck struct {
	sessionID string
	command   string
}

// fakeCommandPolicy returns a fixed decision and records every check.
type fakeCommandPolicy struct {
	mu       sync.Mutex
	decision CommandDecision
	reason   string
	checks   []policyCheck
}

func (p *fakeCommandPolicy) Check(_ context.Context, sessionID, command string) (CommandDecision, string) {
	p.mu.Lock()
	p.checks = append(p.checks, policyCheck{sessionID: sessionID, command: command})
	p.mu.Unlock()
	return p.decision, p.reason
}

func (p *fakeCommandPolicy) Checks() []policyCheck {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]policyCheck, len(p.checks))
	copy(out, p.checks)
	return out
}

func newCommandPolicyFactory(t *testing.T, mutate func(*Config)) *sessionFactory {
	t.Helper()
	cfg := getTestConfig()
	if mutate != nil {
		mutate(cfg)
	}
	raw, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	df := raw.(*sessionFactory)
	t.Cleanup(func() {
		df.CloseAll()
		_ = df.Shutdown(context.Background())
	})
	return df
}

// TestCommandPolicyNilKeepsBehavior pins the nil contract: without a policy a
// command tool executes exactly as before and no check is made.
func TestCommandPolicyNilKeepsBehavior(t *testing.T) {
	df := newCommandPolicyFactory(t, nil)
	if df.commandPolicy != nil {
		t.Fatal("commandPolicy is non-nil without configuration")
	}
	inner := &countingPipeTool{name: "Bash"}
	wrapped := df.wrapSessionTool(inner, "sess-nil", &toolEventSenderAdapter{}, nil)

	out, err := wrapped.Execute(context.Background(), map[string]interface{}{"command": "rm -rf /"})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out != "executed" {
		t.Fatalf("result = %v, want executed", out)
	}
	if inner.CallCount() != 1 {
		t.Fatalf("tool calls = %d, want 1", inner.CallCount())
	}
}

// TestCommandPolicyDenyBlocksBeforeExecution covers the deny verdict on the
// non-approval path: the tool never runs and the reason reaches the model.
func TestCommandPolicyDenyBlocksBeforeExecution(t *testing.T) {
	policy := &fakeCommandPolicy{decision: CommandDeny, reason: "only read-only commands"}
	df := newCommandPolicyFactory(t, func(cfg *Config) { cfg.CommandPolicy = policy })

	inner := &countingPipeTool{name: "Bash"}
	wrapped := df.wrapSessionTool(inner, "sess-deny", &toolEventSenderAdapter{}, nil)

	out, err := wrapped.Execute(context.Background(), map[string]interface{}{"command": "rm -rf /"})
	if err != nil {
		t.Fatalf("Execute returned a hard error; nonFatal should feed it back: %v", err)
	}
	m, ok := out.(map[string]interface{})
	if !ok {
		t.Fatalf("result = %#v, want the non-fatal {ok:false} envelope", out)
	}
	if okVal, _ := m["ok"].(bool); okVal {
		t.Fatalf("result = %#v, want ok=false", m)
	}
	if msg, _ := m["error"].(string); !strings.Contains(msg, "only read-only commands") {
		t.Fatalf("error = %q, want the policy reason", msg)
	}
	if inner.CallCount() != 0 {
		t.Fatalf("denied command executed %d times, want 0", inner.CallCount())
	}
	if checks := policy.Checks(); len(checks) != 1 || checks[0].sessionID != "sess-deny" || checks[0].command != "rm -rf /" {
		t.Fatalf("policy checks = %+v, want one check for sess-deny / rm -rf /", checks)
	}
}

// TestCommandPolicyAllowExecutes covers the allow verdict: it accepts the
// command and leaves execution to the normal path.
func TestCommandPolicyAllowExecutes(t *testing.T) {
	policy := &fakeCommandPolicy{decision: CommandAllow}
	df := newCommandPolicyFactory(t, func(cfg *Config) { cfg.CommandPolicy = policy })

	inner := &countingPipeTool{name: "Bash"}
	wrapped := df.wrapSessionTool(inner, "sess-allow", &toolEventSenderAdapter{}, nil)

	out, err := wrapped.Execute(context.Background(), map[string]interface{}{"command": "ls"})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out != "executed" {
		t.Fatalf("result = %v, want executed", out)
	}
	if inner.CallCount() != 1 {
		t.Fatalf("tool calls = %d, want 1", inner.CallCount())
	}
}

// TestCommandPolicyAskDefersToLegacyApproval proves "ask" is not decided by the
// policy: the legacy approval wrapper still prompts exactly once and its answer
// decides execution.
func TestCommandPolicyAskDefersToLegacyApproval(t *testing.T) {
	policy := &fakeCommandPolicy{decision: CommandAsk, reason: "needs review"}
	df := newCommandPolicyFactory(t, func(cfg *Config) { cfg.CommandPolicy = policy })

	sender := &capturingApprovalSender{store: df.approvalStore, approve: true}
	df.approvalStore.SetSender(sender)

	inner := &countingPipeTool{name: "Bash"}
	wrapped := df.wrapSessionTool(inner, "sess-ask", &toolEventSenderAdapter{}, map[string]bool{"Bash": true})

	out, err := wrapped.Execute(context.Background(), map[string]interface{}{"command": "npm install"})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out != "executed" {
		t.Fatalf("result = %v, want executed after approval", out)
	}
	if inner.CallCount() != 1 {
		t.Fatalf("tool calls = %d, want 1", inner.CallCount())
	}
	if n, _, _, toolName, _ := sender.Snapshot(); n != 1 || toolName != "Bash" {
		t.Fatalf("approval requests = %d (tool %q), want exactly 1 for Bash", n, toolName)
	}
}

// TestCommandPolicyAskWithoutApprovalGateFailsClosed proves ask cannot fall
// through to execution when the legacy path has no approval wrapper (the tool
// rule is allow, so needApproval is false and no ApprovalTool is installed).
func TestCommandPolicyAskWithoutApprovalGateFailsClosed(t *testing.T) {
	policy := &fakeCommandPolicy{decision: CommandAsk, reason: "needs review"}
	df := newCommandPolicyFactory(t, func(cfg *Config) { cfg.CommandPolicy = policy })

	inner := &countingPipeTool{name: "Bash"}
	// needApproval is empty: no legacy ApprovalTool wraps the tool.
	wrapped := df.wrapSessionTool(inner, "sess-ask-ungated", &toolEventSenderAdapter{}, nil)

	out, err := wrapped.Execute(context.Background(), map[string]interface{}{"command": "npm install"})
	if err != nil {
		t.Fatalf("Execute returned a hard error; nonFatal should feed it back: %v", err)
	}
	m, ok := out.(map[string]interface{})
	if !ok {
		t.Fatalf("result = %#v, want the non-fatal {ok:false} envelope", out)
	}
	if okVal, _ := m["ok"].(bool); okVal {
		t.Fatalf("result = %#v, want ok=false for an unanswerable ask", m)
	}
	msg, _ := m["error"].(string)
	if !strings.Contains(msg, "no approval gate") || !strings.Contains(msg, "needs review") {
		t.Fatalf("error = %q, want a fail-closed message carrying the policy reason", msg)
	}
	if inner.CallCount() != 0 {
		t.Fatalf("unanswerable ask executed the command %d times, want 0", inner.CallCount())
	}
}

// TestCommandPolicyAskLegacyDenialDoesNotExecute proves the existing denial
// semantics survive: a rejected approval vetoes the call.
func TestCommandPolicyAskLegacyDenialDoesNotExecute(t *testing.T) {
	policy := &fakeCommandPolicy{decision: CommandAsk}
	df := newCommandPolicyFactory(t, func(cfg *Config) { cfg.CommandPolicy = policy })

	sender := &capturingApprovalSender{store: df.approvalStore, approve: false}
	df.approvalStore.SetSender(sender)

	inner := &countingPipeTool{name: "Bash"}
	wrapped := df.wrapSessionTool(inner, "sess-ask-deny", &toolEventSenderAdapter{}, map[string]bool{"Bash": true})

	_, err := wrapped.Execute(context.Background(), map[string]interface{}{"command": "npm install"})
	var rejected *tools.ApprovalRejectedError
	if !errors.As(err, &rejected) {
		t.Fatalf("error = %v (%T), want ApprovalRejectedError", err, err)
	}
	if inner.CallCount() != 0 {
		t.Fatalf("rejected command executed %d times, want 0", inner.CallCount())
	}
	if n, _, _, _, _ := sender.Snapshot(); n != 1 {
		t.Fatalf("approval requests = %d, want 1", n)
	}
}

// TestCommandPolicyDenySkipsApprovalPrompt proves deny short-circuits before
// the legacy approval wrapper, so the user is never asked about a command the
// policy already rejected.
func TestCommandPolicyDenySkipsApprovalPrompt(t *testing.T) {
	policy := &fakeCommandPolicy{decision: CommandDeny, reason: "blocked"}
	df := newCommandPolicyFactory(t, func(cfg *Config) { cfg.CommandPolicy = policy })

	sender := &capturingApprovalSender{store: df.approvalStore, approve: true}
	df.approvalStore.SetSender(sender)

	inner := &countingPipeTool{name: "Bash"}
	wrapped := df.wrapSessionTool(inner, "sess-deny-prompt", &toolEventSenderAdapter{}, map[string]bool{"Bash": true})

	if _, err := wrapped.Execute(context.Background(), map[string]interface{}{"command": "curl evil"}); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if n, _, _, _, _ := sender.Snapshot(); n != 0 {
		t.Fatalf("approval requests = %d, want 0 for a policy deny", n)
	}
	if inner.CallCount() != 0 {
		t.Fatalf("denied command executed %d times, want 0", inner.CallCount())
	}
}

// --- pipeline approval authorizer integration ---

// TestPermissionAuthorizerCommandPolicyDenyBlocks covers deny inside the single
// approval gate: no broker request, no execution.
func TestPermissionAuthorizerCommandPolicyDenyBlocks(t *testing.T) {
	broker := &recordingApprovalBroker{decision: approval.ActionAllow}
	auth := newPermissionAuthorizer(nil, nil, broker)
	auth.commandPolicy = &fakeCommandPolicy{decision: CommandDeny, reason: "no network"}
	p := pipeline.New(pipeline.Config{Authorizer: auth})

	tool := &countingPipeTool{name: "Bash"}
	res, err := p.ExecuteOne(context.Background(), &pipeline.Call{
		ID: "cp1", Name: "Bash", Tool: tool, SessionID: "sess-auth",
		Args: map[string]any{"command": "curl https://example.com"},
	})
	if err != nil {
		t.Fatalf("ExecuteOne: %v", err)
	}
	if !res.IsError || !strings.Contains(res.Text(), "no network") {
		t.Fatalf("result = %q (isError=%v), want the policy reason", res.Text(), res.IsError)
	}
	if tool.CallCount() != 0 {
		t.Fatalf("denied command executed %d times, want 0", tool.CallCount())
	}
	if broker.Calls() != 0 {
		t.Fatalf("broker calls = %d, want 0 for a policy deny", broker.Calls())
	}
}

// TestPermissionAuthorizerCommandPolicyAskRoutesToBroker covers ask: it reuses
// the existing approval broker (one request) instead of deciding itself.
func TestPermissionAuthorizerCommandPolicyAskRoutesToBroker(t *testing.T) {
	broker := &recordingApprovalBroker{decision: approval.ActionAllow}
	auth := newPermissionAuthorizer(nil, nil, broker)
	policy := &fakeCommandPolicy{decision: CommandAsk, reason: "review"}
	auth.commandPolicy = policy
	p := pipeline.New(pipeline.Config{Authorizer: auth})

	tool := &countingPipeTool{name: "Bash"}
	res, err := p.ExecuteOne(context.Background(), &pipeline.Call{
		ID: "cp2", Name: "Bash", Tool: tool, SessionID: "sess-auth",
		Args: map[string]any{"command": "npm install"},
	})
	if err != nil {
		t.Fatalf("ExecuteOne: %v", err)
	}
	if res.IsError {
		t.Fatalf("approved command returned an error: %s", res.Text())
	}
	if tool.CallCount() != 1 {
		t.Fatalf("tool calls = %d, want 1", tool.CallCount())
	}
	if broker.Calls() != 1 {
		t.Fatalf("broker calls = %d, want 1", broker.Calls())
	}
	if req := broker.LastRequest(); req.SessionID != "sess-auth" || req.ToolName != "Bash" {
		t.Fatalf("broker request = %+v, want session sess-auth tool Bash", req)
	}
	if checks := policy.Checks(); len(checks) != 1 || checks[0].command != "npm install" {
		t.Fatalf("policy checks = %+v, want npm install", checks)
	}
}

// TestPermissionAuthorizerCommandPolicyAllowDoesNotBypassAsk proves allow is
// not an override: a ruleset ask still goes to the broker.
func TestPermissionAuthorizerCommandPolicyAllowDoesNotBypassAsk(t *testing.T) {
	broker := &recordingApprovalBroker{decision: approval.ActionAllow}
	auth := newPermissionAuthorizer(nil, []string{"Bash"}, broker)
	auth.commandPolicy = &fakeCommandPolicy{decision: CommandAllow}
	p := pipeline.New(pipeline.Config{Authorizer: auth})

	tool := &countingPipeTool{name: "Bash"}
	res, err := p.ExecuteOne(context.Background(), &pipeline.Call{
		ID: "cp3", Name: "Bash", Tool: tool, Args: map[string]any{"command": "ls"},
	})
	if err != nil {
		t.Fatalf("ExecuteOne: %v", err)
	}
	if res.IsError {
		t.Fatalf("approved command returned an error: %s", res.Text())
	}
	if broker.Calls() != 1 {
		t.Fatalf("broker calls = %d, want the existing ask to still prompt", broker.Calls())
	}
	if tool.CallCount() != 1 {
		t.Fatalf("tool calls = %d, want 1", tool.CallCount())
	}
}

// TestPermissionAuthorizerCommandPolicyAskNotDowngradedBySkillGrant proves a
// tool-level skill pre-approval cannot silently satisfy a parameter-level ask.
func TestPermissionAuthorizerCommandPolicyAskNotDowngradedBySkillGrant(t *testing.T) {
	broker := &recordingApprovalBroker{decision: approval.ActionAllow}
	auth := newPermissionAuthorizer(nil, nil, broker) // tool rule: allow
	auth.commandPolicy = &fakeCommandPolicy{decision: CommandAsk, reason: "review"}
	auth.grants = newSkillGrantStore()
	auth.grants.Grant("sess-grant", []string{"Bash"})
	p := pipeline.New(pipeline.Config{Authorizer: auth})

	tool := &countingPipeTool{name: "Bash"}
	res, err := p.ExecuteOne(context.Background(), &pipeline.Call{
		ID: "cp7", Name: "Bash", Tool: tool, SessionID: "sess-grant",
		Args: map[string]any{"command": "npm install"},
	})
	if err != nil {
		t.Fatalf("ExecuteOne: %v", err)
	}
	if res.IsError {
		t.Fatalf("approved command returned an error: %s", res.Text())
	}
	if broker.Calls() != 1 {
		t.Fatalf("broker calls = %d, want 1: a skill grant must not cover a policy ask", broker.Calls())
	}
	if tool.CallCount() != 1 {
		t.Fatalf("tool calls = %d, want 1", tool.CallCount())
	}
}

// TestPermissionAuthorizerSkillGrantStillCoversToolAsk pins the contrast: a
// grant may pre-approve a tool-name ask when the command policy did not ask.
func TestPermissionAuthorizerSkillGrantStillCoversToolAsk(t *testing.T) {
	broker := &recordingApprovalBroker{decision: approval.ActionDeny}
	auth := newPermissionAuthorizer(nil, []string{"Bash"}, broker) // tool rule: ask
	auth.commandPolicy = &fakeCommandPolicy{decision: CommandAllow}
	auth.grants = newSkillGrantStore()
	auth.grants.Grant("sess-grant", []string{"Bash"})
	p := pipeline.New(pipeline.Config{Authorizer: auth})

	tool := &countingPipeTool{name: "Bash"}
	res, err := p.ExecuteOne(context.Background(), &pipeline.Call{
		ID: "cp8", Name: "Bash", Tool: tool, SessionID: "sess-grant",
		Args: map[string]any{"command": "ls"},
	})
	if err != nil {
		t.Fatalf("ExecuteOne: %v", err)
	}
	if res.IsError {
		t.Fatalf("grant-covered call returned an error: %s", res.Text())
	}
	if broker.Calls() != 0 {
		t.Fatalf("broker calls = %d, want 0: the grant covers the tool-name ask", broker.Calls())
	}
	if tool.CallCount() != 1 {
		t.Fatalf("tool calls = %d, want 1", tool.CallCount())
	}
}

// TestPermissionAuthorizerPermissionDenyWinsOverCommandPolicyAllow proves the
// tool-name ruleset is not relaxable by a command policy.
func TestPermissionAuthorizerPermissionDenyWinsOverCommandPolicyAllow(t *testing.T) {
	broker := &recordingApprovalBroker{decision: approval.ActionAllow}
	auth := newPermissionAuthorizer([]string{"Bash"}, nil, broker)
	auth.commandPolicy = &fakeCommandPolicy{decision: CommandAllow}
	p := pipeline.New(pipeline.Config{Authorizer: auth})

	tool := &countingPipeTool{name: "Bash"}
	res, err := p.ExecuteOne(context.Background(), &pipeline.Call{
		ID: "cp4", Name: "Bash", Tool: tool, Args: map[string]any{"command": "ls"},
	})
	if err != nil {
		t.Fatalf("ExecuteOne: %v", err)
	}
	if !res.IsError || !strings.Contains(res.Text(), "denied by permission: Bash") {
		t.Fatalf("result = %q, want denied by permission: Bash", res.Text())
	}
	if tool.CallCount() != 0 || broker.Calls() != 0 {
		t.Fatalf("tool calls = %d broker calls = %d, want 0/0", tool.CallCount(), broker.Calls())
	}
}

// TestPermissionAuthorizerUnknownCommandPolicyDecisionFailsClosed covers a
// non-nil policy returning a value outside allow/ask/deny.
func TestPermissionAuthorizerUnknownCommandPolicyDecisionFailsClosed(t *testing.T) {
	broker := &recordingApprovalBroker{decision: approval.ActionAllow}
	auth := newPermissionAuthorizer(nil, nil, broker)
	auth.commandPolicy = &fakeCommandPolicy{decision: CommandDecision("maybe")}
	p := pipeline.New(pipeline.Config{Authorizer: auth})

	tool := &countingPipeTool{name: "Bash"}
	res, err := p.ExecuteOne(context.Background(), &pipeline.Call{
		ID: "cp5", Name: "Bash", Tool: tool, Args: map[string]any{"command": "ls"},
	})
	if err != nil {
		t.Fatalf("ExecuteOne: %v", err)
	}
	if !res.IsError || !strings.Contains(res.Text(), "unknown decision") {
		t.Fatalf("result = %q, want an unknown-decision block", res.Text())
	}
	if tool.CallCount() != 0 || broker.Calls() != 0 {
		t.Fatalf("tool calls = %d broker calls = %d, want 0/0", tool.CallCount(), broker.Calls())
	}
}

// TestPermissionAuthorizerNilCommandPolicyUnchanged pins behavior without a
// policy: the existing ruleset decides and the broker is untouched.
func TestPermissionAuthorizerNilCommandPolicyUnchanged(t *testing.T) {
	broker := &recordingApprovalBroker{decision: approval.ActionDeny}
	auth := newPermissionAuthorizer(nil, nil, broker)
	p := pipeline.New(pipeline.Config{Authorizer: auth})

	tool := &countingPipeTool{name: "Bash"}
	res, err := p.ExecuteOne(context.Background(), &pipeline.Call{
		ID: "cp6", Name: "Bash", Tool: tool, Args: map[string]any{"command": "ls"},
	})
	if err != nil {
		t.Fatalf("ExecuteOne: %v", err)
	}
	if res.IsError {
		t.Fatalf("allowed command returned an error: %s", res.Text())
	}
	if tool.CallCount() != 1 || broker.Calls() != 0 {
		t.Fatalf("tool calls = %d broker calls = %d, want 1/0", tool.CallCount(), broker.Calls())
	}
}

// --- configuration wiring ---

// TestCommandPolicyFromConfig verifies Config.CommandPolicy reaches both the
// wrapper path and the pipeline approval authorizer.
func TestCommandPolicyFromConfig(t *testing.T) {
	policy := &fakeCommandPolicy{decision: CommandAllow}
	cfg := getTestConfig()
	cfg.CommandPolicy = policy
	cfg.ToolPipeline.Enabled = true
	cfg.ToolPipeline.Authorizer = ToolPipelineAuthorizerApproval

	raw, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	df := raw.(*sessionFactory)
	t.Cleanup(func() {
		df.CloseAll()
		_ = df.Shutdown(context.Background())
	})

	if df.commandPolicy != policy {
		t.Fatal("factory commandPolicy not set from Config")
	}
	if df.approvalAuthorizer == nil || df.approvalAuthorizer.commandPolicy != policy {
		t.Fatal("pipeline approval authorizer does not see Config.CommandPolicy")
	}
}

// TestCommandPolicyFromFactoryOption verifies WithCommandPolicy installs and
// overrides Config.CommandPolicy, including on the already-built authorizer.
func TestCommandPolicyFromFactoryOption(t *testing.T) {
	fromConfig := &fakeCommandPolicy{decision: CommandDeny}
	fromOption := &fakeCommandPolicy{decision: CommandAllow}

	cfg := getTestConfig()
	cfg.CommandPolicy = fromConfig
	cfg.ToolPipeline.Enabled = true
	cfg.ToolPipeline.Authorizer = ToolPipelineAuthorizerApproval

	raw, err := New(cfg, WithCommandPolicy(fromOption))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	df := raw.(*sessionFactory)
	t.Cleanup(func() {
		df.CloseAll()
		_ = df.Shutdown(context.Background())
	})

	if df.commandPolicy != fromOption {
		t.Fatal("WithCommandPolicy did not override the factory policy")
	}
	if df.approvalAuthorizer == nil || df.approvalAuthorizer.commandPolicy != fromOption {
		t.Fatal("WithCommandPolicy did not update the pipeline approval authorizer")
	}
}

// TestCommandPolicyOnlyWrapsCommandTools makes sure the policy is not applied
// to unrelated tools.
func TestCommandPolicyOnlyWrapsCommandTools(t *testing.T) {
	policy := &fakeCommandPolicy{decision: CommandDeny}
	df := newCommandPolicyFactory(t, func(cfg *Config) { cfg.CommandPolicy = policy })

	inner := &countingPipeTool{name: "Read"}
	wrapped := df.wrapSessionTool(inner, "sess-read", &toolEventSenderAdapter{}, nil)
	out, err := wrapped.Execute(context.Background(), map[string]interface{}{"command": "rm -rf /"})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out != "executed" {
		t.Fatalf("result = %v, want executed for a non-command tool", out)
	}
	if len(policy.Checks()) != 0 {
		t.Fatalf("policy checked a non-command tool: %+v", policy.Checks())
	}
	if inner.CallCount() != 1 {
		t.Fatalf("tool calls = %d, want 1", inner.CallCount())
	}
}

// countingPipeTool is a types.Tool that records how often it executed.
type countingPipeTool struct {
	name string
	mu   sync.Mutex
	call int
}

func (t *countingPipeTool) Name() string                   { return t.name }
func (t *countingPipeTool) Description() string            { return "counting test tool" }
func (t *countingPipeTool) Schema() map[string]interface{} { return map[string]interface{}{} }
func (t *countingPipeTool) Metadata() types.ToolMetadata   { return types.ToolMetadata{} }
func (t *countingPipeTool) Execute(context.Context, map[string]interface{}) (interface{}, error) {
	t.mu.Lock()
	t.call++
	t.mu.Unlock()
	return "executed", nil
}

func (t *countingPipeTool) CallCount() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.call
}

// recordingApprovalBroker records requests and answers with a fixed decision.
type recordingApprovalBroker struct {
	mu       sync.Mutex
	requests []approval.ApprovalRequest
	decision approval.Action
	reason   string
	err      error
}

func (b *recordingApprovalBroker) Request(_ context.Context, req approval.ApprovalRequest) (approval.ApprovalResponse, error) {
	b.mu.Lock()
	b.requests = append(b.requests, req)
	b.mu.Unlock()
	if b.err != nil {
		return approval.ApprovalResponse{}, b.err
	}
	return approval.ApprovalResponse{Decision: b.decision, Scope: approval.ScopeOnce, Reason: b.reason}, nil
}

func (b *recordingApprovalBroker) Calls() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.requests)
}

func (b *recordingApprovalBroker) LastRequest() approval.ApprovalRequest {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.requests) == 0 {
		return approval.ApprovalRequest{}
	}
	return b.requests[len(b.requests)-1]
}

// capturingApprovalSender records the approval request and answers it with a
// configurable decision. Responding synchronously is safe: ApprovalStore's
// pending channel is buffered and Respond does not hold the store lock while
// sending.
type capturingApprovalSender struct {
	store   *ApprovalStore
	approve bool

	mu        sync.Mutex
	requests  int
	sessionID string
	requestID string
	toolName  string
	arguments string
}

func (s *capturingApprovalSender) SendToolApprovalRequest(sessionID, requestID, toolName, arguments string) {
	s.mu.Lock()
	s.requests++
	s.sessionID, s.requestID, s.toolName, s.arguments = sessionID, requestID, toolName, arguments
	s.mu.Unlock()
	s.store.Respond(requestID, s.approve)
}

func (s *capturingApprovalSender) SendToolApprovalResponse(string, string, string, bool) {}

func (s *capturingApprovalSender) Snapshot() (int, string, string, string, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requests, s.sessionID, s.requestID, s.toolName, s.arguments
}

// pipelineTestRuleset builds a ruleset with optional deny/ask tool lists plus
// the same default rules the factory uses.
func pipelineTestRuleset(denied, ask []string) permission.Ruleset {
	return permission.Merge(permission.FromAllowDenyAsk(denied, ask, nil), permission.DefaultRuleset())
}

func newPermissionAuthorizer(denied, ask []string, broker approval.Broker) *permissionAuthorizer {
	return &permissionAuthorizer{
		evaluator: permission.NewEvaluator(pipelineTestRuleset(denied, ask)),
		broker:    broker,
		timeout:   time.Second,
	}
}

func TestPipelineApprovalAllowSkipsBrokerAndExecutes(t *testing.T) {
	tool := &countingPipeTool{name: "allowed_tool"}
	broker := &recordingApprovalBroker{decision: approval.ActionDeny}
	p := pipeline.New(pipeline.Config{Authorizer: newPermissionAuthorizer(nil, nil, broker)})

	res, err := p.ExecuteOne(context.Background(), &pipeline.Call{ID: "c1", Name: tool.name, Tool: tool})
	if err != nil {
		t.Fatalf("ExecuteOne: %v", err)
	}
	if res.IsError {
		t.Fatalf("allowed tool returned error result: %s", res.Text())
	}
	if tool.CallCount() != 1 {
		t.Fatalf("tool calls = %d, want 1", tool.CallCount())
	}
	if broker.Calls() != 0 {
		t.Fatalf("broker calls = %d, want 0 for an allowed tool", broker.Calls())
	}
}

func TestPipelineApprovalDenyBlocksWithoutExecuting(t *testing.T) {
	tool := &countingPipeTool{name: "denied_tool"}
	broker := &recordingApprovalBroker{decision: approval.ActionAllow}
	p := pipeline.New(pipeline.Config{Authorizer: newPermissionAuthorizer([]string{"denied_tool"}, nil, broker)})

	res, err := p.ExecuteOne(context.Background(), &pipeline.Call{ID: "c2", Name: tool.name, Tool: tool})
	if err != nil {
		t.Fatalf("ExecuteOne: %v", err)
	}
	if !res.IsError {
		t.Fatalf("denied tool must return an error result, got %q", res.Text())
	}
	if msg := res.Text(); !strings.Contains(msg, "denied by permission: denied_tool") {
		t.Fatalf("result = %q, want denied-by-permission message", msg)
	}
	if tool.CallCount() != 0 {
		t.Fatalf("denied tool executed %d times, want 0", tool.CallCount())
	}
	if broker.Calls() != 0 {
		t.Fatalf("broker calls = %d, want 0 for a deny rule", broker.Calls())
	}
}

func TestPipelineApprovalAskApprovedExecutesOnce(t *testing.T) {
	tool := &countingPipeTool{name: "ask_tool"}
	broker := &recordingApprovalBroker{decision: approval.ActionAllow}
	p := pipeline.New(pipeline.Config{Authorizer: newPermissionAuthorizer(nil, []string{"ask_tool"}, broker)})

	res, err := p.ExecuteOne(context.Background(), &pipeline.Call{
		ID:        "c3",
		Name:      tool.name,
		Tool:      tool,
		SessionID: "sess-42",
		Args:      map[string]any{"command": "ls"},
	})
	if err != nil {
		t.Fatalf("ExecuteOne: %v", err)
	}
	if res.IsError {
		t.Fatalf("approved tool returned error result: %s", res.Text())
	}
	if tool.CallCount() != 1 {
		t.Fatalf("tool calls = %d, want 1", tool.CallCount())
	}
	if broker.Calls() != 1 {
		t.Fatalf("broker calls = %d, want 1", broker.Calls())
	}
	req := broker.LastRequest()
	if req.SessionID != "sess-42" || req.ToolName != "ask_tool" {
		t.Fatalf("broker request = %+v, want session sess-42 tool ask_tool", req)
	}
	if req.Args["command"] != "ls" {
		t.Fatalf("broker request args = %+v, want command=ls", req.Args)
	}
}

func TestPipelineApprovalAskDeniedDoesNotExecute(t *testing.T) {
	tool := &countingPipeTool{name: "ask_tool"}
	broker := &recordingApprovalBroker{decision: approval.ActionDeny, reason: "user rejected"}
	p := pipeline.New(pipeline.Config{Authorizer: newPermissionAuthorizer(nil, []string{"ask_tool"}, broker)})

	res, err := p.ExecuteOne(context.Background(), &pipeline.Call{ID: "c4", Name: tool.name, Tool: tool})
	if err != nil {
		t.Fatalf("ExecuteOne: %v", err)
	}
	if !res.IsError {
		t.Fatalf("rejected tool must return an error result, got %q", res.Text())
	}
	if msg := res.Text(); !strings.Contains(msg, "user rejected") {
		t.Fatalf("result = %q, want the broker's rejection reason", msg)
	}
	if tool.CallCount() != 0 {
		t.Fatalf("rejected tool executed %d times, want 0", tool.CallCount())
	}
	if broker.Calls() != 1 {
		t.Fatalf("broker calls = %d, want 1", broker.Calls())
	}
}

// TestPipelineApprovalWithoutSenderFailsClosed covers the design rule that an
// approval-mode ask with no approval channel must never silently execute.
func TestPipelineApprovalWithoutSenderFailsClosed(t *testing.T) {
	tool := &countingPipeTool{name: "ask_tool"}
	store := NewApprovalStore(time.Second) // no sender installed
	auth := newPermissionAuthorizer(nil, []string{"ask_tool"}, &approvalStoreBroker{store: store})
	p := pipeline.New(pipeline.Config{Authorizer: auth})

	res, err := p.ExecuteOne(context.Background(), &pipeline.Call{ID: "c5", Name: tool.name, Tool: tool})
	if err != nil {
		t.Fatalf("ExecuteOne: %v", err)
	}
	if !res.IsError {
		t.Fatalf("missing approval channel must fail closed, got %q", res.Text())
	}
	if msg := res.Text(); !strings.Contains(msg, "approval") {
		t.Fatalf("result = %q, want an approval-related error", msg)
	}
	if tool.CallCount() != 0 {
		t.Fatalf("tool executed %d times without an approval channel, want 0", tool.CallCount())
	}
}

func TestApprovalStoreBrokerRoutesSessionToolAndArgs(t *testing.T) {
	store := NewApprovalStore(time.Second)
	sender := &capturingApprovalSender{store: store, approve: true}
	store.SetSender(sender)
	broker := &approvalStoreBroker{store: store}

	resp, err := broker.Request(context.Background(), approval.ApprovalRequest{
		SessionID: "sess-42",
		ToolName:  "Bash",
		Args:      map[string]any{"command": "ls"},
	})
	if err != nil {
		t.Fatalf("Request: %v", err)
	}
	if !resp.Allowed() {
		t.Fatalf("response = %+v, want allow", resp)
	}

	n, sessionID, requestID, toolName, arguments := sender.Snapshot()
	if n != 1 || sessionID != "sess-42" || toolName != "Bash" || requestID == "" {
		t.Fatalf("sender got requests=%d session=%q request=%q tool=%q", n, sessionID, requestID, toolName)
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(arguments), &decoded); err != nil {
		t.Fatalf("arguments are not JSON: %v (%q)", err, arguments)
	}
	if decoded["command"] != "ls" {
		t.Fatalf("arguments = %q, want command=ls", arguments)
	}
}

func TestApprovalStoreBrokerDenyIsNotAnError(t *testing.T) {
	store := NewApprovalStore(time.Second)
	sender := &capturingApprovalSender{store: store, approve: false}
	store.SetSender(sender)
	broker := &approvalStoreBroker{store: store}

	resp, err := broker.Request(context.Background(), approval.ApprovalRequest{
		SessionID: "sess-42",
		ToolName:  "Bash",
	})
	if err != nil {
		t.Fatalf("a user denial must be a response, not an error: %v", err)
	}
	if resp.Allowed() {
		t.Fatalf("response = %+v, want deny", resp)
	}
}

func TestApprovalStoreBrokerMissingStoreIsUnavailable(t *testing.T) {
	_, err := (&approvalStoreBroker{}).Request(context.Background(), approval.ApprovalRequest{ToolName: "Bash"})
	if err == nil {
		t.Fatal("missing ApprovalStore must return an error")
	}
}

// TestWrapSessionToolSkipsApprovalToolForPipelineApproval proves the pipeline
// is the single approval gate: with approval mode active, the tool wrapper
// stack must not contain the legacy ApprovalTool (otherwise the user would be
// prompted twice).
func TestWrapSessionToolSkipsApprovalToolForPipelineApproval(t *testing.T) {
	df := newPipelineApprovalFactory(t, ToolPipelineAuthorizerApproval)
	sender := &capturingApprovalSender{store: df.approvalStore, approve: true}
	df.approvalStore.SetSender(sender)

	inner := &countingPipeTool{name: "needs_approval"}
	wrapped := df.wrapSessionTool(inner, "sess-1", &toolEventSenderAdapter{}, map[string]bool{"needs_approval": true})

	res, err := wrapped.Execute(context.Background(), map[string]interface{}{"command": "ls"})
	if err != nil {
		t.Fatalf("wrapped tool: %v", err)
	}
	if res != "executed" {
		t.Fatalf("result = %v, want executed", res)
	}
	if inner.CallCount() != 1 {
		t.Fatalf("inner calls = %d, want 1", inner.CallCount())
	}
	if n, _, _, _, _ := sender.Snapshot(); n != 0 {
		t.Fatalf("legacy approval wrapper still active (%d requests); pipeline owns approval", n)
	}
	if !df.pipelineHandlesApproval() {
		t.Fatal("pipelineHandlesApproval() = false, want true")
	}
}

// TestWrapSessionToolKeepsApprovalToolWithoutPipeline is the contrast case: the
// legacy path must keep prompting.
func TestWrapSessionToolKeepsApprovalToolWithoutPipeline(t *testing.T) {
	cfg := getTestConfig()
	cfg.Provider.Type = "mock"
	raw, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	df := raw.(*sessionFactory)
	t.Cleanup(func() {
		df.CloseAll()
		_ = df.Shutdown(context.Background())
	})
	if df.pipelineHandlesApproval() {
		t.Fatal("pipelineHandlesApproval() = true without a pipeline")
	}

	sender := &capturingApprovalSender{store: df.approvalStore, approve: true}
	df.approvalStore.SetSender(sender)

	inner := &countingPipeTool{name: "needs_approval"}
	wrapped := df.wrapSessionTool(inner, "sess-1", &toolEventSenderAdapter{}, map[string]bool{"needs_approval": true})

	if _, err := wrapped.Execute(context.Background(), map[string]interface{}{"command": "ls"}); err != nil {
		t.Fatalf("wrapped tool: %v", err)
	}
	if inner.CallCount() != 1 {
		t.Fatalf("inner calls = %d, want 1", inner.CallCount())
	}
	if n, _, _, _, _ := sender.Snapshot(); n != 1 {
		t.Fatalf("approval requests = %d, want 1 on the legacy path", n)
	}
}

// TestNewFactoryApprovalAuthorizerDeniesTool verifies that New
// actually installs the permission authorizer when configured, using the same
// ruleset as the session tool filter.
func TestNewFactoryApprovalAuthorizerDeniesTool(t *testing.T) {
	cfg := getTestConfig()
	cfg.Provider.Type = "mock"
	cfg.Tools.Denied = []string{"blocked_tool"}
	cfg.ToolPipeline.Enabled = true
	cfg.ToolPipeline.Authorizer = ToolPipelineAuthorizerApproval

	raw, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	df := raw.(*sessionFactory)
	t.Cleanup(func() {
		df.CloseAll()
		_ = df.Shutdown(context.Background())
	})

	p := df.GetToolPipeline()
	if p == nil {
		t.Fatal("pipeline not installed")
	}
	tool := &countingPipeTool{name: "blocked_tool"}
	res, err := p.ExecuteOne(context.Background(), &pipeline.Call{ID: "c1", Name: tool.name, Tool: tool})
	if err != nil {
		t.Fatalf("ExecuteOne: %v", err)
	}
	if !res.IsError || !strings.Contains(res.Text(), "denied by permission: blocked_tool") {
		t.Fatalf("result = %q (isError=%v), want denied by permission", res.Text(), res.IsError)
	}
	if tool.CallCount() != 0 {
		t.Fatalf("blocked tool executed %d times, want 0", tool.CallCount())
	}
}

// TestNewFactoryDefaultAuthorizerAllowsTool pins the backward-compatible
// default: an enabled pipeline without an authorizer setting stays allow_all.
func TestNewFactoryDefaultAuthorizerAllowsTool(t *testing.T) {
	cfg := getTestConfig()
	cfg.Provider.Type = "mock"
	cfg.ToolPipeline.Enabled = true

	raw, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	df := raw.(*sessionFactory)
	t.Cleanup(func() {
		df.CloseAll()
		_ = df.Shutdown(context.Background())
	})
	if df.pipelineHandlesApproval() {
		t.Fatal("default must not be approval mode")
	}

	tool := &countingPipeTool{name: "free_tool"}
	res, err := df.GetToolPipeline().ExecuteOne(context.Background(), &pipeline.Call{ID: "c1", Name: tool.name, Tool: tool})
	if err != nil {
		t.Fatalf("ExecuteOne: %v", err)
	}
	if res.IsError {
		t.Fatalf("default authorizer blocked the tool: %s", res.Text())
	}
	if tool.CallCount() != 1 {
		t.Fatalf("tool calls = %d, want 1", tool.CallCount())
	}
}

// TestCreateSessionBindsEngineSessionID verifies the engine carries the
// session id into pipeline calls, so the approval broker can route them.
func TestCreateSessionBindsEngineSessionID(t *testing.T) {
	df := newPipelineApprovalFactory(t, ToolPipelineAuthorizerApproval)
	sess, err := df.CreateSession(context.Background(), "sess-xyz")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if got := sess.GetAgent().SessionID(); got != "sess-xyz" {
		t.Fatalf("engine SessionID = %q, want sess-xyz", got)
	}
}

func newPipelineApprovalFactory(t *testing.T, authorizer string) *sessionFactory {
	t.Helper()
	cfg := getTestConfig()
	cfg.Provider.Type = "mock"
	cfg.ToolPipeline.Enabled = true
	cfg.ToolPipeline.Authorizer = authorizer
	raw, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	df := raw.(*sessionFactory)
	t.Cleanup(func() {
		df.CloseAll()
		_ = df.Shutdown(context.Background())
	})
	return df
}

// TestToolPipelineEffectiveApprovalScope pins the config normalization:
// once is the default and unknown values never widen to a persistent scope.
func TestToolPipelineEffectiveApprovalScope(t *testing.T) {
	cases := map[string]approval.ApprovalScope{
		"":          approval.ScopeOnce,
		"once":      approval.ScopeOnce,
		"session":   approval.ScopeSession,
		"workspace": approval.ScopeWorkspace,
		"always":    approval.ScopeAlways,
		"bogus":     approval.ScopeOnce,
	}
	for raw, want := range cases {
		cfg := ToolPipelineConfig{ApprovalScope: raw}
		if got := cfg.EffectiveApprovalScope(); got != want {
			t.Fatalf("EffectiveApprovalScope(%q) = %q, want %q", raw, got, want)
		}
	}
}

// TestApprovalStoreBrokerScopePassthrough verifies that the configured scope is
// attached to both allow and deny answers, and that once never sets Remember.
func TestApprovalStoreBrokerScopePassthrough(t *testing.T) {
	cases := []struct {
		scope    approval.ApprovalScope
		remember bool
	}{
		{approval.ScopeOnce, false},
		{approval.ScopeSession, true},
		{approval.ScopeWorkspace, true},
		{approval.ScopeAlways, true},
	}
	for _, tc := range cases {
		for _, approve := range []bool{true, false} {
			store := NewApprovalStore(time.Second)
			sender := &capturingApprovalSender{store: store, approve: approve}
			store.SetSender(sender)
			broker := &approvalStoreBroker{store: store, scope: tc.scope}

			resp, err := broker.Request(context.Background(), approval.ApprovalRequest{
				SessionID: "sess-1",
				ToolName:  "Bash",
				Scopes:    approval.AllScopes(),
			})
			if err != nil {
				t.Fatalf("%s approve=%v: Request: %v", tc.scope, approve, err)
			}
			if resp.Allowed() != approve {
				t.Fatalf("%s approve=%v: decision = %+v", tc.scope, approve, resp)
			}
			if resp.Scope != tc.scope || resp.Remember != tc.remember {
				t.Fatalf("%s approve=%v: scope=%q remember=%v, want %q/%v",
					tc.scope, approve, resp.Scope, resp.Remember, tc.scope, tc.remember)
			}
		}
	}
}

// TestApprovalStoreBrokerDefaultScopeIsOnce covers the zero value, which is
// what every pre-existing construction site uses.
func TestApprovalStoreBrokerDefaultScopeIsOnce(t *testing.T) {
	store := NewApprovalStore(time.Second)
	sender := &capturingApprovalSender{store: store, approve: true}
	store.SetSender(sender)

	resp, err := (&approvalStoreBroker{store: store}).Request(context.Background(), approval.ApprovalRequest{
		ToolName: "Bash",
		Scopes:   approval.AllScopes(),
	})
	if err != nil {
		t.Fatalf("Request: %v", err)
	}
	if resp.Scope != approval.ScopeOnce || resp.Remember {
		t.Fatalf("zero scope = %+v, want once without remember", resp)
	}
}

// TestApprovalStoreBrokerClampsPersistentScopeForNarrowedRequest proves a
// persistent approval_scope cannot persist a high-risk call: when the request
// only offers once/session, the answer is once.
func TestApprovalStoreBrokerClampsPersistentScopeForNarrowedRequest(t *testing.T) {
	store := NewApprovalStore(time.Second)
	sender := &capturingApprovalSender{store: store, approve: true}
	store.SetSender(sender)
	broker := &approvalStoreBroker{store: store, scope: approval.ScopeAlways}

	resp, err := broker.Request(context.Background(), approval.ApprovalRequest{
		ToolName: "Bash",
		Scopes:   []approval.ApprovalScope{approval.ScopeOnce, approval.ScopeSession},
	})
	if err != nil {
		t.Fatalf("Request: %v", err)
	}
	if resp.Scope != approval.ScopeOnce || resp.Remember {
		t.Fatalf("narrowed request = %+v, want once without remember", resp)
	}
}

// TestBrokerAuthorizerHonorsRememberedDecisions is the pipeline-level check:
// a remembered allow executes without asking, a remembered deny blocks without
// asking.
func TestBrokerAuthorizerHonorsRememberedDecisions(t *testing.T) {
	call := &pipeline.Call{Name: "Bash", Args: map[string]any{"command": "git push origin main"}}
	if got := approvalRule(call); got != "git push" {
		t.Fatalf("approvalRule = %q, want %q", got, "git push")
	}

	allowStore := approval.NewScopeStore(approval.NewMemoryStore(), nil, nil)
	if err := allowStore.Session.Put(approval.PermissionRecord{
		Tool: "Bash", Pattern: "git push", Scope: approval.ScopeSession, Decision: approval.ActionAllow,
	}); err != nil {
		t.Fatalf("Put allow: %v", err)
	}
	broker := &recordingApprovalBroker{decision: approval.ActionDeny}
	auth := pipeline.BrokerAuthorizer{Broker: broker, Store: allowStore, Rule: approvalRule}
	d, err := auth.Authorize(context.Background(), call)
	if err != nil {
		t.Fatalf("allow Authorize: %v", err)
	}
	if d.Action != pipeline.ActionContinue {
		t.Fatalf("remembered allow decision = %+v", d)
	}
	if broker.Calls() != 0 {
		t.Fatalf("broker calls = %d, want 0 for a remembered allow", broker.Calls())
	}

	denyStore := approval.NewScopeStore(approval.NewMemoryStore(), nil, nil)
	if err := denyStore.Session.Put(approval.PermissionRecord{
		Tool: "Bash", Pattern: "git push", Scope: approval.ScopeSession, Decision: approval.ActionDeny,
	}); err != nil {
		t.Fatalf("Put deny: %v", err)
	}
	broker = &recordingApprovalBroker{decision: approval.ActionAllow}
	auth = pipeline.BrokerAuthorizer{Broker: broker, Store: denyStore, Rule: approvalRule}
	d, err = auth.Authorize(context.Background(), call)
	if err != nil {
		t.Fatalf("deny Authorize: %v", err)
	}
	if d.Action != pipeline.ActionBlock || !strings.Contains(d.Reason, "remembered deny") {
		t.Fatalf("remembered deny decision = %+v", d)
	}
	if broker.Calls() != 0 {
		t.Fatalf("broker calls = %d, want 0 for a remembered deny", broker.Calls())
	}
}

// TestNewApprovalScopeStoreGatesWorkspaceOnTrust covers the store construction
// rule: workspace requires a trusted home layout, always is available
// regardless.
func TestNewApprovalScopeStoreGatesWorkspaceOnTrust(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	root, cwd := t.TempDir(), t.TempDir()
	untrusted, err := homecfg.Load(HomeConfig{Enabled: true, Root: root, CWD: cwd, ProjectTrust: "never"})
	if err != nil {
		t.Fatalf("homecfg.Load: %v", err)
	}
	s := newApprovalScopeStore(untrusted)
	if s.Workspace != nil {
		t.Fatal("workspace store must be nil for an untrusted project")
	}
	if s.Always == nil {
		t.Fatal("always store must be available without project trust")
	}

	trusted, err := homecfg.Load(HomeConfig{Enabled: true, Root: root, CWD: cwd, ProjectTrust: "always"})
	if err != nil {
		t.Fatalf("homecfg.Load: %v", err)
	}
	s = newApprovalScopeStore(trusted)
	if s.Workspace == nil {
		t.Fatal("workspace store must be available for a trusted project")
	}

	s = newApprovalScopeStore(nil)
	if s.Workspace != nil {
		t.Fatal("workspace store must be nil without a home layout")
	}
	if s.Always == nil {
		t.Fatal("always store must be available without a home layout")
	}
}

// scopedApprovalFactory builds a factory whose pipeline approval mode uses
// scope. homeCfg may set up a trusted project layout.
func scopedApprovalFactory(t *testing.T, scope string, homeCfg HomeConfig) *sessionFactory {
	t.Helper()
	cfg := getTestConfig()
	cfg.Provider.Type = "mock"
	cfg.ToolPipeline.Enabled = true
	cfg.ToolPipeline.Authorizer = ToolPipelineAuthorizerApproval
	cfg.ToolPipeline.ApprovalScope = scope
	cfg.Home = homeCfg
	raw, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	df := raw.(*sessionFactory)
	t.Cleanup(func() {
		df.CloseAll()
		_ = df.Shutdown(context.Background())
	})
	return df
}

func runBashApproval(t *testing.T, df *sessionFactory, command string) *pipeline.Result {
	t.Helper()
	tool := &countingPipeTool{name: "Bash"}
	res, err := df.GetToolPipeline().ExecuteOne(context.Background(), &pipeline.Call{
		ID:        "call-" + command,
		Name:      "Bash",
		Tool:      tool,
		SessionID: "sess-scope",
		Args:      map[string]any{"command": command},
	})
	if err != nil {
		t.Fatalf("ExecuteOne(%q): %v", command, err)
	}
	if res.IsError {
		t.Fatalf("ExecuteOne(%q) failed: %s", command, res.Text())
	}
	if tool.CallCount() != 1 {
		t.Fatalf("tool calls after %q = %d, want 1", command, tool.CallCount())
	}
	return res
}

// TestSetApprovalScopeHotUpdateAppliesToRunningFactory covers the runtime
// settings path: the management UI updates approval_scope on a factory that is
// already serving sessions. The update must reach both the offered scopes and
// the store broker's remember scope, and session decisions must not leak into
// another session of the same factory.
func TestSetApprovalScopeHotUpdateAppliesToRunningFactory(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	df := scopedApprovalFactory(t, "once", HomeConfig{})
	sender := &capturingApprovalSender{store: df.approvalStore, approve: true}
	df.approvalStore.SetSender(sender)

	// once: every identical call asks again.
	runBashApproval(t, df, "git status")
	runBashApproval(t, df, "git status")
	if n, _, _, _, _ := sender.Snapshot(); n != 2 {
		t.Fatalf("approval requests with once = %d, want 2", n)
	}

	if err := df.SetApprovalScope("session"); err != nil {
		t.Fatalf("SetApprovalScope(session): %v", err)
	}

	// session: the first answer is remembered for this session only.
	runBashApproval(t, df, "git push origin main")
	runBashApproval(t, df, "git push origin main")
	if n, _, _, _, _ := sender.Snapshot(); n != 3 {
		t.Fatalf("approval requests after session scope = %d, want 3", n)
	}

	// Another session of the same factory must not inherit the decision.
	other := &countingPipeTool{name: "Bash"}
	if _, err := df.GetToolPipeline().ExecuteOne(context.Background(), &pipeline.Call{
		ID:        "call-other-session",
		Name:      "Bash",
		Tool:      other,
		SessionID: "sess-other",
		Args:      map[string]any{"command": "git push origin main"},
	}); err != nil {
		t.Fatalf("ExecuteOne(other session): %v", err)
	}
	if n, sid, _, _, _ := sender.Snapshot(); n != 4 || sid != "sess-other" {
		t.Fatalf("other session requests = %d (session %q), want 4 for sess-other", n, sid)
	}

	if err := df.SetApprovalScope("forever"); err == nil {
		t.Fatal("SetApprovalScope must reject an unknown scope")
	}
	if got := df.approvalAuthorizer.offeredScopes(); len(got) != 1 || got[0] != approval.ScopeSession {
		t.Fatalf("offered scopes after rejected update = %v, want [session]", got)
	}
}

// TestCloseSessionForgetsSessionApprovals proves session decisions do not
// outlive their session in a long-lived factory.
func TestCloseSessionForgetsSessionApprovals(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	df := scopedApprovalFactory(t, "session", HomeConfig{})
	if err := df.SetApprovalScope("session"); err != nil {
		t.Fatalf("SetApprovalScope: %v", err)
	}
	store := df.approvalAuthorizer.store
	scoped, ok := store.Session.(approval.SessionScopedStore)
	if !ok {
		t.Fatalf("session store type = %T, want SessionScopedStore", store.Session)
	}
	if err := scoped.PutSession("sess-scope", approval.PermissionRecord{
		Tool: "Bash", Pattern: "git push", Scope: approval.ScopeSession, Decision: approval.ActionAllow,
	}); err != nil {
		t.Fatalf("PutSession: %v", err)
	}
	if _, ok := store.LookupRequest(approval.ApprovalRequest{SessionID: "sess-scope", ToolName: "Bash", Rule: "git push"}); !ok {
		t.Fatal("session decision missing before CloseSession")
	}
	df.CloseSession("sess-scope")
	if _, ok := store.LookupRequest(approval.ApprovalRequest{SessionID: "sess-scope", ToolName: "Bash", Rule: "git push"}); ok {
		t.Fatal("session decision survived CloseSession")
	}
}

// TestNewFactoryApprovalScopeWorkspacePersists drives the whole path:
// config -> broker response -> workspace permissions.json -> remembered allow.
func TestNewFactoryApprovalScopeWorkspacePersists(t *testing.T) {
	tmp := t.TempDir()
	cwd := filepath.Join(tmp, "workspace")
	userHome := filepath.Join(tmp, "userhome")
	for _, dir := range []string{cwd, userHome} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	t.Setenv("HOME", userHome)

	df := scopedApprovalFactory(t, "workspace", HomeConfig{
		Enabled:      true,
		Root:         filepath.Join(tmp, "home-root"),
		CWD:          cwd,
		ProjectTrust: "always",
	})
	sender := &capturingApprovalSender{store: df.approvalStore, approve: true}
	df.approvalStore.SetSender(sender)

	runBashApproval(t, df, "git push origin main")
	if n, _, _, _, _ := sender.Snapshot(); n != 1 {
		t.Fatalf("approval requests = %d, want 1", n)
	}

	path := approval.WorkspacePermissionsPath(cwd)
	rec, ok := approval.NewFileStore(path).Lookup("Bash", "git push")
	if !ok {
		t.Fatalf("no remembered record in %s", path)
	}
	if rec.Decision != approval.ActionAllow || rec.Scope != approval.ScopeWorkspace {
		t.Fatalf("remembered record = %+v, want workspace allow", rec)
	}

	// Same command pattern under a different argument list: no second prompt.
	runBashApproval(t, df, "git push --force")
	if n, _, _, _, _ := sender.Snapshot(); n != 1 {
		t.Fatalf("approval requests = %d, want 1 (remembered)", n)
	}
}

// TestNewFactoryApprovalScopeAlwaysPersistsToUserHome covers the user-wide
// store location.
func TestNewFactoryApprovalScopeAlwaysPersistsToUserHome(t *testing.T) {
	tmp := t.TempDir()
	userHome := filepath.Join(tmp, "userhome")
	if err := os.MkdirAll(userHome, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	t.Setenv("HOME", userHome)

	df := scopedApprovalFactory(t, "always", HomeConfig{})
	sender := &capturingApprovalSender{store: df.approvalStore, approve: true}
	df.approvalStore.SetSender(sender)

	runBashApproval(t, df, "git status")

	path := approval.UserPermissionsPath(userHome)
	rec, ok := approval.NewFileStore(path).Lookup("Bash", "git status")
	if !ok {
		t.Fatalf("no remembered record in %s", path)
	}
	if rec.Decision != approval.ActionAllow || rec.Scope != approval.ScopeAlways {
		t.Fatalf("remembered record = %+v, want always allow", rec)
	}
}

// TestNewFactoryApprovalScopeUntrustedWorkspaceIsNotPersisted proves the
// trust gate: an untrusted project cannot write permissions.json, while the
// call itself still runs on an allow.
func TestNewFactoryApprovalScopeUntrustedWorkspaceIsNotPersisted(t *testing.T) {
	tmp := t.TempDir()
	cwd := filepath.Join(tmp, "workspace")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	t.Setenv("HOME", filepath.Join(tmp, "userhome"))

	df := scopedApprovalFactory(t, "workspace", HomeConfig{
		Enabled:      true,
		Root:         filepath.Join(tmp, "home-root"),
		CWD:          cwd,
		ProjectTrust: "never",
	})
	sender := &capturingApprovalSender{store: df.approvalStore, approve: true}
	df.approvalStore.SetSender(sender)

	runBashApproval(t, df, "git push")
	if n, _, _, _, _ := sender.Snapshot(); n != 1 {
		t.Fatalf("approval requests = %d, want 1", n)
	}
	if _, err := os.Stat(approval.WorkspacePermissionsPath(cwd)); !os.IsNotExist(err) {
		t.Fatalf("untrusted project wrote permissions.json: %v", err)
	}

	// No home layout at all: the workspace store stays empty too, and the call
	// still runs (a Remember failure must never turn into a denial).
	dfNoHome := scopedApprovalFactory(t, "workspace", HomeConfig{})
	sender = &capturingApprovalSender{store: dfNoHome.approvalStore, approve: true}
	dfNoHome.approvalStore.SetSender(sender)
	runBashApproval(t, dfNoHome, "git push")
	if n, _, _, _, _ := sender.Snapshot(); n != 1 {
		t.Fatalf("approval requests = %d, want 1", n)
	}
}

// TestNewFactoryRememberedDenyBlocksWithoutAsking verifies the deny side of
// scope persistence end to end.
func TestNewFactoryRememberedDenyBlocksWithoutAsking(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	df := scopedApprovalFactory(t, "session", HomeConfig{})
	sender := &capturingApprovalSender{store: df.approvalStore, approve: false}
	df.approvalStore.SetSender(sender)

	tool := &countingPipeTool{name: "Bash"}
	res, err := df.GetToolPipeline().ExecuteOne(context.Background(), &pipeline.Call{
		ID:        "c1",
		Name:      "Bash",
		Tool:      tool,
		SessionID: "sess-deny",
		Args:      map[string]any{"command": "rm -rf build"},
	})
	if err != nil {
		t.Fatalf("ExecuteOne: %v", err)
	}
	if !res.IsError {
		t.Fatalf("denied call must fail, got %q", res.Text())
	}
	if tool.CallCount() != 0 {
		t.Fatalf("denied tool executed %d times", tool.CallCount())
	}

	tool2 := &countingPipeTool{name: "Bash"}
	res, err = df.GetToolPipeline().ExecuteOne(context.Background(), &pipeline.Call{
		ID:        "c2",
		Name:      "Bash",
		Tool:      tool2,
		SessionID: "sess-deny",
		Args:      map[string]any{"command": "rm -rf build"},
	})
	if err != nil {
		t.Fatalf("second ExecuteOne: %v", err)
	}
	if !res.IsError || !strings.Contains(res.Text(), "remembered deny") {
		t.Fatalf("second call = %q (isError=%v), want remembered deny", res.Text(), res.IsError)
	}
	if tool2.CallCount() != 0 {
		t.Fatalf("remembered deny still executed the tool")
	}
	if n, _, _, _, _ := sender.Snapshot(); n != 1 {
		t.Fatalf("approval requests = %d, want 1 (remembered deny)", n)
	}
}

// TestApprovalRulePatterns documents the remembered-key shape per tool.
func TestApprovalRulePatterns(t *testing.T) {
	cases := []struct {
		name string
		args map[string]any
		want string
	}{
		{"Bash", map[string]any{"command": "  git   push   origin main "}, "git push"},
		{"Bash", map[string]any{"command": "ls"}, "ls"},
		{"Bash", map[string]any{}, "*"},
		{"execute_command", map[string]any{"command": "git push"}, "git push"},
		{"Write", map[string]any{"path": "./a/../b.txt"}, "b.txt"},
		{"Edit", map[string]any{"file_path": "/tmp/x.go"}, "/tmp/x.go"},
		{"Read", map[string]any{"path": "notes.md"}, "notes.md"},
		{"question", map[string]any{"question": "go?"}, "*"},
	}
	for _, tc := range cases {
		got := approvalRule(&pipeline.Call{Name: tc.name, Args: tc.args})
		if got != tc.want {
			t.Fatalf("approvalRule(%s, %v) = %q, want %q", tc.name, tc.args, got, tc.want)
		}
	}
	if got := approvalRule(nil); got != "*" {
		t.Fatalf("approvalRule(nil) = %q, want *", got)
	}
}

// TestExtraReadRootsDoNotGrantWrite 回归：extraRoots 只放行读工具。写工具
// （Write/Edit）即使目标落在 extraRoots 下也必须走审批——否则把技能目录或
// 工具落盘目录加进 AllowedReadRoots 就等于给了模型写权限。
func TestExtraReadRootsDoNotGrantWrite(t *testing.T) {
	store := NewApprovalStore(30 * time.Millisecond)
	store.SetSender(&noopSender{})
	skills := t.TempDir()
	inner := &fakeWriteTool{}
	tool := NewExternalPathApprovalTool(inner, t.TempDir(), "s", store, skills)

	// 写工具落在 extraRoots 下：必须走审批（无人答复 -> 超时失败）。
	target := filepath.Join(skills, "SKILL.md")
	if _, err := tool.Execute(context.Background(), map[string]interface{}{
		"file_path": target, "content": "x",
	}); err == nil {
		t.Fatal("Write under an extra read root must still require approval")
	}

	// 读工具落在同一目录：免审批。
	readTool := NewExternalPathApprovalTool(&fakeReadTool{}, t.TempDir(), "s", store, skills)
	if _, err := readTool.Execute(context.Background(), map[string]interface{}{
		"file_path": target,
	}); err != nil {
		t.Fatalf("Read under an extra read root must stay exempt: %v", err)
	}
}

type fakeWriteTool struct{}

func (f *fakeWriteTool) Name() string                   { return "Write" }
func (f *fakeWriteTool) Description() string            { return "fake write" }
func (f *fakeWriteTool) Schema() map[string]interface{} { return nil }
func (f *fakeWriteTool) Metadata() types.ToolMetadata   { return types.ToolMetadata{} }
func (f *fakeWriteTool) Execute(context.Context, map[string]interface{}) (interface{}, error) {
	return "ok", nil
}

type fakeReadTool struct{}

func (f *fakeReadTool) Name() string                   { return "Read" }
func (f *fakeReadTool) Description() string            { return "fake read" }
func (f *fakeReadTool) Schema() map[string]interface{} { return nil }
func (f *fakeReadTool) Metadata() types.ToolMetadata   { return types.ToolMetadata{} }
func (f *fakeReadTool) Execute(context.Context, map[string]interface{}) (interface{}, error) {
	return "ok", nil
}
