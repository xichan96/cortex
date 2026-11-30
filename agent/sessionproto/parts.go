package sessionproto

import (
	"encoding/base64"
	"encoding/json"
	"strings"

	"github.com/xichan96/cortex/agent/types"
	cortexsession "github.com/xichan96/cortex/dino/session"
)

// MaxToolOutputRunes is the protocol-level tool result truncation length.
const MaxToolOutputRunes = 8192

// Thinking markers. Thinking is streamed as a text part with an invisible
// prefix so it can be stripped from the authoritative body while preserving
// the part slot during streaming.
const (
	TextPartMarker     = "text"
	ThinkingPartMarker = "thinking"
	ThinkingPrefix     = "\x00thinking\x00"
)

// IsThinkingPart reports whether a text part carries thinking content.
func IsThinkingPart(part AgentMessagePart) bool {
	return part.Type == AgentPartTypeText && strings.HasPrefix(part.Content, ThinkingPrefix)
}

// StripThinkingParts removes thinking parts and renumbers the remaining parts.
// Authoritative bodies (persist/export/fork) use this.
func StripThinkingParts(parts []AgentMessagePart) []AgentMessagePart {
	out := make([]AgentMessagePart, 0, len(parts))
	for _, part := range parts {
		if IsThinkingPart(part) {
			continue
		}
		part.Idx = len(out)
		out = append(out, part)
	}
	return out
}

// BlankThinkingParts keeps part slots but clears thinking content. Streaming
// snapshots use this so later delta part indices stay aligned.
func BlankThinkingParts(parts []AgentMessagePart) []AgentMessagePart {
	out := make([]AgentMessagePart, len(parts))
	copy(out, parts)
	for i := range out {
		if IsThinkingPart(out[i]) {
			out[i].Content = ""
		}
		out[i].Idx = i
	}
	return out
}

// MustMarshalParts serializes parts; empty/broken values degrade to [].
func MustMarshalParts(parts []AgentMessagePart) string {
	if len(parts) == 0 {
		return "[]"
	}
	encoded, err := json.Marshal(parts)
	if err != nil {
		return "[]"
	}
	return string(encoded)
}

// UnrollParts parses stored parts JSON and strips thinking parts.
func UnrollParts(raw string) []AgentMessagePart {
	parts := make([]AgentMessagePart, 0)
	if raw == "" {
		return parts
	}
	if err := json.Unmarshal([]byte(raw), &parts); err != nil || parts == nil {
		return make([]AgentMessagePart, 0)
	}
	return StripThinkingParts(parts)
}

// ContentOfParts concatenates the text parts of a message.
func ContentOfParts(parts []AgentMessagePart) string {
	var b strings.Builder
	for _, part := range parts {
		if part.Type == AgentPartTypeText {
			b.WriteString(part.Content)
		}
	}
	return b.String()
}

// IsEmptyRound reports whether a round produced neither visible text nor tool
// calls. Empty rounds are stored as failed placeholders so the UI does not show
// a blank bubble.
func IsEmptyRound(parts []AgentMessagePart) bool {
	for _, part := range parts {
		if part.Type == AgentPartTypeToolCall {
			return false
		}
		if strings.TrimSpace(part.Content) != "" {
			return false
		}
	}
	return true
}

// TruncateToolOutput caps a tool result at MaxToolOutputRunes.
func TruncateToolOutput(s string) string {
	runes := []rune(s)
	if len(runes) <= MaxToolOutputRunes {
		return s
	}
	return string(runes[:MaxToolOutputRunes]) + "\n…(truncated)"
}

// FailurePlaceholder builds a readable explanation for an empty failed round.
// It contains no user content, only the reason, last tool and stop cause.
func FailurePlaceholder(reason, lastTool, stopCause string) string {
	var b strings.Builder
	switch stopCause {
	case "doom_loop":
		b.WriteString("模型连续重复同一工具调用，已中止本轮（常见于工具权限被拒后反复重试）。")
	case "max_iterations":
		b.WriteString("本轮达到最大工具迭代次数，已中止。")
	default:
		switch reason {
		case AgentFailReasonTimeout:
			b.WriteString("本轮执行超时，未收到完成事件。")
		case AgentFailReasonDisconnected:
			b.WriteString("本轮连接中断。")
		case AgentFailReasonRateLimited:
			b.WriteString("上游模型限流，本轮未完成。")
		case AgentFailReasonContextOverflow:
			b.WriteString("上下文超出模型窗口，本轮未完成。")
		case AgentFailReasonToolError:
			b.WriteString("工具执行出错，本轮未完成。")
		case AgentFailReasonRefused:
			b.WriteString("模型拒绝了本轮请求。")
		default:
			b.WriteString("本轮执行失败。")
		}
	}
	if lastTool != "" {
		b.WriteString(" 最后工具：")
		b.WriteString(lastTool)
		b.WriteString("。")
	}
	if stopCause != "" {
		b.WriteString(" 停止原因：")
		b.WriteString(stopCause)
		b.WriteString("。")
	}
	b.WriteString(" 可以重试；若反复出现，请查看服务端日志。")
	return b.String()
}

// FailReason maps a dino session error to a protocol failure reason.
func FailReason(ev *cortexsession.Event) string {
	if ev == nil {
		return AgentFailReasonUnknown
	}
	text := strings.ToLower(ev.Error + " " + ev.Content + " " + ev.StopCause)
	switch {
	case strings.Contains(text, "rate limit") || strings.Contains(text, "429"):
		return AgentFailReasonRateLimited
	case strings.Contains(text, "timeout") || strings.Contains(text, "deadline"):
		return AgentFailReasonTimeout
	case strings.Contains(text, "cancel"):
		return AgentFailReasonDisconnected
	case strings.Contains(text, "context") && (strings.Contains(text, "length") || strings.Contains(text, "window")):
		return AgentFailReasonContextOverflow
	case strings.Contains(text, "budget") && strings.Contains(text, "token"):
		return AgentFailReasonContextOverflow
	case strings.Contains(text, "tool"):
		return AgentFailReasonToolError
	case strings.Contains(text, "refus"):
		return AgentFailReasonRefused
	default:
		return AgentFailReasonUnknown
	}
}

// ProtocolPartsToCortex converts protocol parts to dino input parts. Only text
// and inline image data URLs are mapped; tool_call/card parts are server-side
// and are never user input.
func ProtocolPartsToCortex(parts []AgentMessagePart) []types.MessagePart {
	out := make([]types.MessagePart, 0, len(parts))
	for _, part := range parts {
		switch part.Type {
		case AgentPartTypeText:
			if part.Content != "" {
				out = append(out, types.TextPart{Text: part.Content})
			}
		case AgentPartTypeImage:
			if data, mime, ok := ParseImageDataURL(part.Content); ok {
				out = append(out, types.ImageDataPart{Data: data, MIMEType: mime})
			}
		}
	}
	return out
}

// ParseImageDataURL parses `data:image/<mime>;base64,<payload>`. Only inline
// base64 is accepted because the upstream model cannot reach internal object
// storage URLs.
func ParseImageDataURL(raw string) ([]byte, string, bool) {
	const prefix = "data:"
	const b64Suffix = ";base64"
	if !strings.HasPrefix(raw, prefix) {
		return nil, "", false
	}
	comma := strings.IndexByte(raw, ',')
	if comma < 0 {
		return nil, "", false
	}
	meta := raw[len(prefix):comma]
	if !strings.HasSuffix(meta, b64Suffix) {
		return nil, "", false
	}
	mime := strings.TrimSuffix(meta, b64Suffix)
	if !strings.HasPrefix(mime, "image/") {
		return nil, "", false
	}
	data, err := base64.StdEncoding.DecodeString(raw[comma+1:])
	if err != nil || len(data) == 0 {
		return nil, "", false
	}
	return data, mime, true
}
