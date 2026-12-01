package conversation

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	agentconv "github.com/xichan96/cortex/agent/conversation"
	sessionproto "github.com/xichan96/cortex/dino/session/proto"
)

func ptr(s string) *string { return &s }

func sampleProto() sessionproto.AgentMessage {
	return sessionproto.AgentMessage{
		ID: "m2", ConvID: "c1", Seq: 2,
		Sender:      sessionproto.AgentPrincipal{Type: sessionproto.AgentPrincipalAgent, ID: "a"},
		ClientMsgID: "cm2",
		Parts: []sessionproto.AgentMessagePart{
			{Idx: 0, Type: sessionproto.AgentPartTypeText, Content: "working"},
			{Idx: 1, Type: sessionproto.AgentPartTypeToolCall, Content: "Bash", Args: ptr(`{"command":"ls"}`), Result: ptr(`ok`), Status: ptr("completed")},
		},
		State:     sessionproto.AgentMessageStateCancelled,
		Reason:    ptr("stopped"),
		ReplyTo:   ptr("m1"),
		CreatedAt: 1000, UpdatedAt: 2000,
		Usage: &sessionproto.AgentMessageUsage{
			Tokens: 9, PromptTokens: 4, CompletionTokens: 5, Cost: 0.1, Currency: "USD",
		},
	}
}

func TestMessageMapsAllFields(t *testing.T) {
	got := Message(sampleProto())
	if got.ID != "m2" || got.ConvID != "c1" || got.Seq != 2 ||
		got.Sender.Type != agentconv.PrincipalAgent || got.Sender.ID != "a" ||
		got.ClientMsgID != "cm2" || got.State != agentconv.MessageStateCancelled {
		t.Fatalf("message = %+v", got)
	}
	if got.Reason == nil || *got.Reason != "stopped" || got.ReplyTo == nil || *got.ReplyTo != "m1" {
		t.Fatalf("pointer fields = %+v", got)
	}
	if got.CreatedAt != 1000 || got.UpdatedAt != 2000 {
		t.Fatalf("times = %+v", got)
	}
	if got.Usage == nil || got.Usage.Tokens != 9 || got.Usage.Cost != 0.1 || got.Usage.Currency != "USD" {
		t.Fatalf("usage = %+v", got.Usage)
	}
	if len(got.Parts) != 2 {
		t.Fatalf("parts = %+v", got.Parts)
	}
	tool := got.Parts[1]
	if tool.Idx != 1 || tool.Type != agentconv.PartTypeToolCall || tool.Content != "Bash" ||
		tool.Args == nil || *tool.Args != `{"command":"ls"}` ||
		tool.Result == nil || *tool.Result != "ok" ||
		tool.Status == nil || *tool.Status != "completed" {
		t.Fatalf("tool part = %+v", tool)
	}
}

func TestMessagesNilAndEmpty(t *testing.T) {
	if Messages(nil) != nil {
		t.Fatal("nil messages must map to nil")
	}
	if Parts(nil) != nil {
		t.Fatal("nil parts must map to nil")
	}
	if SnapshotMessages(nil) != nil {
		t.Fatal("nil snapshot messages must map to nil")
	}
	if got := Messages(nil); len(got) != 0 {
		t.Fatalf("len = %d", len(got))
	}
}

func TestSnapshotRoleMapping(t *testing.T) {
	tests := []struct {
		name string
		msg  sessionproto.AgentMessage
		want string
	}{
		{
			name: "user",
			msg:  sessionproto.AgentMessage{Sender: sessionproto.AgentPrincipal{Type: sessionproto.AgentPrincipalUser}},
			want: "user",
		},
		{
			name: "agent",
			msg:  sessionproto.AgentMessage{Sender: sessionproto.AgentPrincipal{Type: sessionproto.AgentPrincipalAgent}},
			want: "assistant",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := SnapshotMessage(tc.msg).Role; got != tc.want {
				t.Fatalf("role = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestExportAndSnapshotUseNeutralView(t *testing.T) {
	msgs := []sessionproto.AgentMessage{sampleProto()}
	view := Messages(msgs)

	conv := agentconv.ExportConversation{ID: "c1", Title: "t", Model: "m"}
	if body := string(agentconv.RenderMarkdown(conv, view)); !strings.Contains(body, "working") ||
		!strings.Contains(body, "工具调用：`Bash`") || !strings.Contains(body, "（已停止）") {
		t.Fatalf("markdown = %s", body)
	}
	raw, err := agentconv.RenderJSON(conv, view)
	if err != nil {
		t.Fatalf("RenderJSON: %v", err)
	}
	var out struct {
		Messages []map[string]any `json:"messages"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(out.Messages) != 1 || out.Messages[0]["conv_id"] != "c1" {
		t.Fatalf("exported json = %+v", out.Messages)
	}

	snap := agentconv.BuildContextSnapshot(agentconv.ContextSnapshotInput{
		TurnMessages: SnapshotMessages(msgs),
	})
	if snap.Usage.MessageCount != 1 || len(snap.Research) != 0 {
		t.Fatalf("snapshot = %+v", snap)
	}
}

func TestSnapshotMessagesPreserveCreatedAt(t *testing.T) {
	msg := sampleProto()
	msg.CreatedAt = time.Now().UnixMilli()
	got := SnapshotMessages([]sessionproto.AgentMessage{msg})[0]
	if got.ID != msg.ID || got.CreatedAt != msg.CreatedAt || len(got.Parts) != len(msg.Parts) {
		t.Fatalf("snapshot message = %+v", got)
	}
}
