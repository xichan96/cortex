package conversation

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	proto "github.com/xichan96/cortex/dino/session/proto"
)

func sampleExport() (ExportConversation, []proto.AgentMessage) {
	conv := ExportConversation{
		ID: "c1", Title: "排查/日志", Model: "m1",
		CreatedAt: time.Date(2026, 11, 30, 10, 0, 0, 0, time.Local),
		UpdatedAt: time.Date(2026, 11, 30, 10, 5, 0, 0, time.Local),
	}
	msgs := []proto.AgentMessage{
		{
			ID: "m1", Seq: 1, Sender: proto.AgentPrincipal{Type: proto.AgentPrincipalUser, ID: "u"},
			Parts: []proto.AgentMessagePart{{Idx: 0, Type: proto.AgentPartTypeText, Content: "hello"}},
			State: proto.AgentMessageStateFinal, CreatedAt: conv.CreatedAt.UnixMilli(),
		},
		{
			ID: "m2", Seq: 2, Sender: proto.AgentPrincipal{Type: proto.AgentPrincipalAgent, ID: "agent"},
			Parts: []proto.AgentMessagePart{
				{Idx: 0, Type: proto.AgentPartTypeText, Content: "working"},
				{Idx: 1, Type: proto.AgentPartTypeToolCall, Content: "Bash", Status: strPtrExport("completed"), Args: strPtrExport("{\"command\":\"ls\n-la\"}")},
				{Idx: 2, Type: proto.AgentPartTypeImage, Content: "data:image/png;base64,xx"},
			},
			State: proto.AgentMessageStateCancelled, CreatedAt: conv.UpdatedAt.UnixMilli(),
		},
	}
	return conv, msgs
}

func strPtrExport(s string) *string { return &s }

func TestRenderMarkdown(t *testing.T) {
	conv, msgs := sampleExport()
	body := string(RenderMarkdown(conv, msgs))
	for _, want := range []string{
		"# 排查/日志", "会话 ID：`c1`", "## 1. 用户", "hello",
		"## 2. 助手", "（已停止）", "工具调用：`Bash`", "completed",
		"参数：`{\"command\":\"ls -la\"}`", "（图片已省略）",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("markdown missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "base64") {
		t.Fatal("markdown must not include image data")
	}
}

func TestRenderJSON(t *testing.T) {
	conv, msgs := sampleExport()
	body, err := RenderJSON(conv, msgs)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Conversation struct {
			ID           string `json:"id"`
			MessageCount int    `json:"message_count"`
		} `json:"conversation"`
		Messages []proto.AgentMessage `json:"messages"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	if out.Conversation.ID != "c1" || out.Conversation.MessageCount != 2 || len(out.Messages) != 2 {
		t.Fatalf("json = %+v", out)
	}
	if out.Messages[1].Parts[1].Args == nil {
		t.Fatal("tool args must survive JSON export")
	}
}

func TestExportFilenameAndDisposition(t *testing.T) {
	name := DisplayName("排查/日志.", "c1", "md")
	if name != "排查_日志.md" {
		t.Fatalf("name = %q", name)
	}
	if got := DisplayName("", "c1", "json"); got != "conversation-c1.json" {
		t.Fatalf("fallback = %q", got)
	}
	cd := ContentDisposition(name, "c1", "md")
	if !strings.Contains(cd, "filename=\"conversation-c1.md\"") ||
		!strings.Contains(cd, "filename*=UTF-8''%E6%8E%92%E6%9F%A5_%E6%97%A5%E5%BF%97.md") {
		t.Fatalf("content disposition = %q", cd)
	}
}
