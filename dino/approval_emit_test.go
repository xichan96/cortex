package dino

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	agentfs "github.com/xichan96/cortex/agent/tools/builtin/fs"
	"github.com/xichan96/cortex/agent/types"
)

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
