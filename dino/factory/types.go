package factory

import (
	"strings"
	"time"
)

// Message is a stored conversation message: a role plus typed parts.
type Message struct {
	ID       string           `json:"id"`
	Role     MessageRole      `json:"role"`
	Parts    []Part           `json:"parts"`
	Metadata *MessageMetadata `json:"metadata,omitempty"`
}

// MessageRole identifies the author of a Message.
type MessageRole string

// Message roles.
const (
	RoleUser      MessageRole = "user"
	RoleAssistant MessageRole = "assistant"
)

// MessageMetadata carries per-message bookkeeping such as timing, usage, and
// tool state.
type MessageMetadata struct {
	Time      MessageTime         `json:"time"`
	Error     *MessageError       `json:"error,omitempty"`
	SessionID string              `json:"session_id"`
	Tool      map[string]ToolMeta `json:"tool,omitempty"`
	Assistant *AssistantMeta      `json:"assistant,omitempty"`
	Snapshot  string              `json:"snapshot,omitempty"`
}

// MessageTime holds creation and completion timestamps in Unix milliseconds.
type MessageTime struct {
	Created   int64 `json:"created"`
	Completed int64 `json:"completed,omitempty"`
}

// MessageError records the error that terminated a message.
type MessageError struct {
	Name    string `json:"name"`
	Message string `json:"message"`
}

// ToolMeta stores display and timing metadata for one tool call.
type ToolMeta struct {
	Title    string                 `json:"title"`
	Snapshot string                 `json:"snapshot,omitempty"`
	Time     ToolMetaTime           `json:"time"`
	Extra    map[string]interface{} `json:"extra,omitempty"`
}

// ToolMetaTime holds tool start and end timestamps in Unix milliseconds.
type ToolMetaTime struct {
	Start int64 `json:"start"`
	End   int64 `json:"end,omitempty"`
}

// AssistantMeta records which model produced an assistant message and what it
// cost.
type AssistantMeta struct {
	System   []string      `json:"system"`
	ModelID  string        `json:"model_id"`
	Provider string        `json:"provider"`
	Path     AssistantPath `json:"path"`
	Cost     float64       `json:"cost"`
	Summary  bool          `json:"summary,omitempty"`
	Tokens   TokenInfo     `json:"tokens"`
}

// AssistantPath records the workspace paths the assistant ran in.
type AssistantPath struct {
	CWD  string `json:"cwd"`
	Root string `json:"root"`
}

// TokenInfo is the token usage breakdown for one message.
type TokenInfo struct {
	Input     int        `json:"input"`
	Output    int        `json:"output"`
	Reasoning int        `json:"reasoning"`
	Cache     TokenCache `json:"cache"`
}

// TokenCache is the prompt-cache read/write token split.
type TokenCache struct {
	Read  int `json:"read"`
	Write int `json:"write"`
}

// Part is one content block of a Message. The interface is closed: only the
// part types declared in this package implement it.
type Part interface {
	isPart()
}

// TextPart is a plain text block.
type TextPart struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

func (p TextPart) isPart() {}

// ReasoningPart is a model reasoning block.
type ReasoningPart struct {
	Type             string                 `json:"type"`
	Text             string                 `json:"text"`
	ProviderMetadata map[string]interface{} `json:"provider_metadata,omitempty"`
}

func (p ReasoningPart) isPart() {}

// ToolInvocationPart is a tool call block.
type ToolInvocationPart struct {
	Type           string         `json:"type"`
	ToolInvocation ToolInvocation `json:"tool_invocation"`
}

func (p ToolInvocationPart) isPart() {}

// SourceURLPart is a citation to an external URL.
type SourceURLPart struct {
	Type             string                 `json:"type"`
	SourceID         string                 `json:"source_id"`
	URL              string                 `json:"url"`
	Title            string                 `json:"title,omitempty"`
	ProviderMetadata map[string]interface{} `json:"provider_metadata,omitempty"`
}

func (p SourceURLPart) isPart() {}

// FilePart is an attached file reference.
type FilePart struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type"`
	Filename  string `json:"filename,omitempty"`
	URL       string `json:"url"`
}

func (p FilePart) isPart() {}

// StepStartPart marks the start of one agent step.
type StepStartPart struct {
	Type string `json:"type"`
}

func (p StepStartPart) isPart() {}

// ToolInvocation is the payload of a ToolInvocationPart.
type ToolInvocation struct {
	State      ToolInvocationState    `json:"state"`
	Step       int                    `json:"step,omitempty"`
	ToolCallID string                 `json:"tool_call_id"`
	ToolName   string                 `json:"tool_name"`
	Args       map[string]interface{} `json:"args,omitempty"`
	Result     string                 `json:"result,omitempty"`
}

// ToolInvocationState is the lifecycle state of a tool invocation.
type ToolInvocationState string

// Tool invocation states.
const (
	ToolStateCall        ToolInvocationState = "call"
	ToolStatePartialCall ToolInvocationState = "partial-call"
	ToolStateResult      ToolInvocationState = "result"
)

// NewMessage returns an empty message with creation time set to now.
func NewMessage(id string, role MessageRole, sessionID string) *Message {
	return &Message{
		ID:    id,
		Role:  role,
		Parts: make([]Part, 0),
		Metadata: &MessageMetadata{
			Time: MessageTime{
				Created: time.Now().UnixMilli(),
			},
			SessionID: sessionID,
		},
	}
}

func (m *Message) AddText(text string) {
	m.Parts = append(m.Parts, TextPart{
		Type: "text",
		Text: text,
	})
}

func (m *Message) AddReasoning(text string) {
	m.Parts = append(m.Parts, ReasoningPart{
		Type: "reasoning",
		Text: text,
	})
}

func (m *Message) AddToolCall(toolCallID, toolName string, args map[string]interface{}) {
	m.Parts = append(m.Parts, ToolInvocationPart{
		Type: "tool-invocation",
		ToolInvocation: ToolInvocation{
			State:      ToolStateCall,
			ToolCallID: toolCallID,
			ToolName:   toolName,
			Args:       args,
		},
	})
}

func (m *Message) AddToolResult(toolCallID, toolName, result string) {
	m.Parts = append(m.Parts, ToolInvocationPart{
		Type: "tool-invocation",
		ToolInvocation: ToolInvocation{
			State:      ToolStateResult,
			ToolCallID: toolCallID,
			ToolName:   toolName,
			Result:     result,
		},
	})
}

func (m *Message) Complete() {
	if m.Metadata != nil {
		m.Metadata.Time.Completed = time.Now().UnixMilli()
	}
}

func (m *Message) GetText() string {
	var sb strings.Builder
	for _, p := range m.Parts {
		if tp, ok := p.(TextPart); ok {
			sb.WriteString(tp.Text)
		}
	}
	return sb.String()
}

func (m *Message) GetToolCalls() []ToolInvocation {
	var result []ToolInvocation
	for _, p := range m.Parts {
		if tp, ok := p.(ToolInvocationPart); ok {
			if tp.ToolInvocation.State == ToolStateCall {
				result = append(result, tp.ToolInvocation)
			}
		}
	}
	return result
}

func (m *Message) GetToolResults() []ToolInvocation {
	var result []ToolInvocation
	for _, p := range m.Parts {
		if tp, ok := p.(ToolInvocationPart); ok {
			if tp.ToolInvocation.State == ToolStateResult {
				result = append(result, tp.ToolInvocation)
			}
		}
	}
	return result
}

func (m *Message) GetReasoning() string {
	var sb strings.Builder
	for _, p := range m.Parts {
		if rp, ok := p.(ReasoningPart); ok {
			sb.WriteString(rp.Text)
		}
	}
	return sb.String()
}
