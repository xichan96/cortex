package sessionproto

import (
	"encoding/base64"
	"strings"
	"testing"

	cortexsession "github.com/xichan96/cortex/dino/session"
)

func TestPartsHelpers(t *testing.T) {
	parts := []AgentMessagePart{
		{Idx: 0, Type: AgentPartTypeText, Content: "hello"},
		{Idx: 1, Type: AgentPartTypeToolCall, Content: "Bash"},
	}
	if got := ContentOfParts(parts); got != "hello" {
		t.Fatalf("content = %q", got)
	}
	if IsEmptyRound(parts) {
		t.Fatal("round with a tool call must not be empty")
	}
	if !IsEmptyRound([]AgentMessagePart{{Type: AgentPartTypeText, Content: " "}}) {
		t.Fatal("blank text must be empty")
	}

	long := strings.Repeat("你", MaxToolOutputRunes+10)
	got := TruncateToolOutput(long)
	if !strings.HasSuffix(got, "(truncated)") ||
		!strings.HasPrefix(got, strings.Repeat("你", MaxToolOutputRunes)) {
		t.Fatalf("truncate result len = %d", len([]rune(got)))
	}

	for _, cause := range []string{"doom_loop", "max_iterations"} {
		if msg := FailurePlaceholder(AgentFailReasonUnknown, "Bash", cause); !strings.Contains(msg, cause) {
			t.Fatalf("placeholder(%s) = %q", cause, msg)
		}
	}
	if got := FailurePlaceholder(AgentFailReasonTimeout, "Read", ""); !strings.Contains(got, "执行超时") || !strings.Contains(got, "Read") {
		t.Fatalf("timeout placeholder = %q", got)
	}

	ev := &cortexsession.Event{Error: "rate limit 429"}
	if got := FailReason(ev); got != AgentFailReasonRateLimited {
		t.Fatalf("fail reason = %q", got)
	}
	if got := FailReason(&cortexsession.Event{Error: "tool error"}); got != AgentFailReasonToolError {
		t.Fatalf("tool reason = %q", got)
	}
}

func TestThinkingParts(t *testing.T) {
	parts := []AgentMessagePart{
		{Idx: 0, Type: AgentPartTypeText, Content: ThinkingPrefix + "think"},
		{Idx: 1, Type: AgentPartTypeText, Content: "answer"},
	}
	if !IsThinkingPart(parts[0]) || IsThinkingPart(parts[1]) {
		t.Fatal("thinking detection")
	}
	stripped := StripThinkingParts(parts)
	if len(stripped) != 1 || stripped[0].Content != "answer" || stripped[0].Idx != 0 {
		t.Fatalf("stripped = %+v", stripped)
	}
	blanked := BlankThinkingParts(parts)
	if len(blanked) != 2 || blanked[0].Content != "" || blanked[1].Content != "answer" {
		t.Fatalf("blanked = %+v", blanked)
	}
	raw := MustMarshalParts(parts)
	if raw == "[]" {
		t.Fatal("marshal failed")
	}
	if got := UnrollParts(raw); len(got) != 1 || got[0].Content != "answer" {
		t.Fatalf("unroll = %+v", got)
	}
	if got := UnrollParts("not-json"); len(got) != 0 {
		t.Fatalf("bad json = %+v", got)
	}
}

func TestImageDataURL(t *testing.T) {
	payload := base64.StdEncoding.EncodeToString([]byte("png"))
	raw := "data:image/png;base64," + payload
	data, mime, ok := ParseImageDataURL(raw)
	if !ok || mime != "image/png" || string(data) != "png" {
		t.Fatalf("parse = %q/%q/%v", data, mime, ok)
	}
	if _, _, ok := ParseImageDataURL("data:text/plain;base64,eA=="); ok {
		t.Fatal("non-image data URL must be rejected")
	}
	parts := ProtocolPartsToCortex([]AgentMessagePart{
		{Type: AgentPartTypeText, Content: "hi"},
		{Type: AgentPartTypeImage, Content: raw},
	})
	if len(parts) != 2 {
		t.Fatalf("cortex parts = %d", len(parts))
	}
}
