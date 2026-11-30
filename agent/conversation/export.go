package conversation

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	proto "github.com/xichan96/cortex/dino/session/proto"
)

// Conversation export rendering. Hosts load their rows and map them to
// sessionproto.AgentMessage (the same shape used by WS/history); these helpers
// produce Markdown or JSON without knowing the persistence model.
const (
	ExportArgsMaxRunes     = 300
	ExportFilenameMaxRunes = 60
)

// ExportConversation is the conversation metadata shown at the top of an
// export. Times are rendered in local time.
type ExportConversation struct {
	ID           string
	Title        string
	Model        string
	SystemPrompt string
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// RenderMarkdown writes a human-readable transcript. Tool calls are quoted and
// their arguments collapsed to one line; images/cards are omitted.
func RenderMarkdown(conv ExportConversation, messages []proto.AgentMessage) []byte {
	var b strings.Builder
	title := strings.TrimSpace(conv.Title)
	if title == "" {
		title = "未命名会话"
	}
	fmt.Fprintf(&b, "# %s\n\n", title)
	fmt.Fprintf(&b, "- 会话 ID：`%s`\n", conv.ID)
	modelName := strings.TrimSpace(conv.Model)
	if modelName == "" {
		modelName = "默认模型"
	}
	fmt.Fprintf(&b, "- 模型：%s\n", modelName)
	fmt.Fprintf(&b, "- 创建时间：%s\n", exportTime(conv.CreatedAt))
	fmt.Fprintf(&b, "- 最后更新：%s\n", exportTime(conv.UpdatedAt))
	fmt.Fprintf(&b, "- 消息数：%d\n\n---\n", len(messages))
	if len(messages) == 0 {
		b.WriteString("\n（暂无消息）\n")
		return []byte(b.String())
	}
	for i, msg := range messages {
		renderMessageMarkdown(&b, i+1, msg)
	}
	return []byte(b.String())
}

func renderMessageMarkdown(b *strings.Builder, index int, msg proto.AgentMessage) {
	role := "助手"
	switch msg.Sender.Type {
	case proto.AgentPrincipalUser:
		role = "用户"
	case proto.AgentPrincipalAgent:
		role = "助手"
	}
	suffix := ""
	switch msg.State {
	case proto.AgentMessageStateFailed:
		suffix = "（生成失败）"
	case proto.AgentMessageStateRecalled:
		suffix = "（已撤回）"
	case proto.AgentMessageStateStreaming:
		suffix = "（生成中）"
	case proto.AgentMessageStateCancelled:
		suffix = "（已停止）"
	}
	created := time.UnixMilli(msg.CreatedAt)
	fmt.Fprintf(b, "\n## %d. %s · %s%s\n\n", index, role, exportTime(created), suffix)

	if len(msg.Parts) == 0 {
		if text := strings.TrimSpace(proto.ContentOfParts(msg.Parts)); text != "" {
			b.WriteString(text)
			b.WriteString("\n")
		}
		return
	}
	for _, part := range msg.Parts {
		switch part.Type {
		case proto.AgentPartTypeText:
			if text := strings.TrimSpace(part.Content); text != "" {
				b.WriteString(text)
				b.WriteString("\n\n")
			}
		case proto.AgentPartTypeImage:
			b.WriteString("> （图片已省略）\n\n")
		case proto.AgentPartTypeCard:
			b.WriteString("> （卡片内容已省略）\n\n")
		case proto.AgentPartTypeToolCall:
			name := strings.TrimSpace(part.Content)
			if name == "" {
				name = "unknown"
			}
			fmt.Fprintf(b, "> 🔧 工具调用：`%s`", InlineCode(name))
			if part.Status != nil && *part.Status != "" {
				fmt.Fprintf(b, " · %s", InlineCode(*part.Status))
			}
			b.WriteString("\n")
			if part.Args != nil {
				if args := SummarizeArgs(*part.Args, ExportArgsMaxRunes); args != "" {
					fmt.Fprintf(b, ">\n> 参数：`%s`\n", InlineCode(args))
				}
			}
			b.WriteString("\n")
		}
	}
}

// SummarizeArgs collapses JSON arguments to one truncated line.
func SummarizeArgs(raw string, maxRunes int) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	collapsed := strings.Join(strings.Fields(trimmed), " ")
	return TruncateRunes(collapsed, maxRunes)
}

// InlineCode makes content safe inside a Markdown inline code span.
func InlineCode(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		switch {
		case r == '`':
			b.WriteRune('｀')
		case r < 0x20 || r == 0x7f:
			b.WriteRune(' ')
		default:
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
}

type conversationExportJSON struct {
	Conversation conversationExportMeta `json:"conversation"`
	Messages     []proto.AgentMessage   `json:"messages"`
}

type conversationExportMeta struct {
	ID           string `json:"id"`
	Title        string `json:"title"`
	Model        string `json:"model"`
	SystemPrompt string `json:"system_prompt,omitempty"`
	CreatedAt    int64  `json:"created_at"`
	UpdatedAt    int64  `json:"updated_at"`
	MessageCount int    `json:"message_count"`
}

// RenderJSON emits metadata plus the full protocol message array.
func RenderJSON(conv ExportConversation, messages []proto.AgentMessage) ([]byte, error) {
	out := conversationExportJSON{
		Conversation: conversationExportMeta{
			ID: conv.ID, Title: conv.Title, Model: conv.Model,
			SystemPrompt: conv.SystemPrompt,
			CreatedAt:    conv.CreatedAt.UnixMilli(), UpdatedAt: conv.UpdatedAt.UnixMilli(),
			MessageCount: len(messages),
		},
		Messages: messages,
	}
	body, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(body, '\n'), nil
}

// DisplayName returns "<sanitized title>.<ext>" or conversation-<id>.<ext>.
func DisplayName(title, convID, ext string) string {
	base := SanitizeFilename(title)
	if base == "" {
		return fmt.Sprintf("conversation-%s.%s", convID, ext)
	}
	return fmt.Sprintf("%s.%s", base, ext)
}

// SanitizeFilename removes path separators, control characters and Windows
// illegal characters, preserving CJK. The HTTP header is handled separately.
func SanitizeFilename(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		switch {
		case r < 0x20 || r == 0x7f:
			continue
		case r == '/' || r == '\\' || r == '"' || r == '\'' ||
			r == '<' || r == '>' || r == '|' || r == '?' || r == '*' || r == ':':
			b.WriteRune('_')
		default:
			b.WriteRune(r)
		}
	}
	name := strings.Trim(strings.TrimSpace(b.String()), ".")
	return TruncateRunes(name, ExportFilenameMaxRunes)
}

// ContentDisposition builds an attachment header with an ASCII fallback and an
// RFC 5987 UTF-8 filename*.
func ContentDisposition(display, convID, ext string) string {
	ascii := fmt.Sprintf("conversation-%s.%s", convID, ext)
	return fmt.Sprintf("attachment; filename=%q; filename*=UTF-8''%s", ascii, RFC5987Encode(display))
}

// RFC5987Encode percent-encodes UTF-8 bytes using the attr-char set.
func RFC5987Encode(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			strings.ContainsRune("!#$&+-.^_`|~", rune(c)) {
			b.WriteByte(c)
			continue
		}
		fmt.Fprintf(&b, "%%%02X", c)
	}
	return b.String()
}

func exportTime(t time.Time) string { return t.Format("2006-01-02 15:04:05") }

// TruncateRunes truncates to max runes without splitting a character.
func TruncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}
