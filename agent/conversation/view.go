package conversation

// Neutral conversation view.
//
// Export and snapshot only need the message/part fields below. Keeping them
// local lets agent/conversation stay at L2: hosts map their persistence or
// protocol rows into these types (session/conversation does this for
// session/session/proto) instead of forcing L2 to import L3 DTOs.
//
// The JSON tags intentionally mirror the session protocol shape so exported
// JSON is unchanged for existing consumers.

// Part types.
const (
	PartTypeText     = "text"
	PartTypeToolCall = "tool_call"
	PartTypeCard     = "card"
	PartTypeImage    = "image"
)

// Message sender types.
const (
	PrincipalUser  = "user"
	PrincipalAgent = "agent"
)

// Message states. Only the non-final states need a rendering suffix.
const (
	MessageStateStreaming = "streaming"
	MessageStateCancelled = "cancelled"
	MessageStateFailed    = "failed"
	MessageStateRecalled  = "recalled"
	MessageStateFinal     = "final"
)

// Principal is a message sender.
type Principal struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

// MessagePart is one part of a message.
type MessagePart struct {
	Idx     int     `json:"idx"`
	Type    string  `json:"type"`
	Content string  `json:"content"`
	Args    *string `json:"args,omitempty"`
	Result  *string `json:"result,omitempty"`
	Status  *string `json:"status,omitempty"`
}

// MessageUsage is the per-turn usage snapshot.
type MessageUsage struct {
	Tokens           int64   `json:"tokens"`
	PromptTokens     int64   `json:"prompt_tokens,omitempty"`
	CompletionTokens int64   `json:"completion_tokens,omitempty"`
	CachedTokens     int64   `json:"cached_tokens,omitempty"`
	CacheWriteTokens int64   `json:"cache_write_tokens,omitempty"`
	Cost             float64 `json:"cost,omitempty"`
	Currency         string  `json:"currency,omitempty"`
}

// Message is the conversation message view consumed by export/snapshot.
type Message struct {
	ID           string        `json:"id"`
	ConvID       string        `json:"conv_id"`
	Seq          int64         `json:"seq"`
	Sender       Principal     `json:"sender"`
	ClientMsgID  string        `json:"client_msg_id"`
	Parts        []MessagePart `json:"parts"`
	State        string        `json:"state"`
	ReplyTo      *string       `json:"reply_to,omitempty"`
	RegenerateOf *string       `json:"regenerate_of,omitempty"`
	Reason       *string       `json:"reason,omitempty"`
	Usage        *MessageUsage `json:"usage,omitempty"`
	CreatedAt    int64         `json:"created_at"`
	UpdatedAt    int64         `json:"updated_at"`
}

// contentOfParts concatenates text parts. Empty input yields "".
func contentOfParts(parts []MessagePart) string {
	var out string
	for _, part := range parts {
		if part.Type == PartTypeText {
			out += part.Content
		}
	}
	return out
}
