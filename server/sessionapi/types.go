// Package sessionapi is the reusable conversation/message HTTP and WebSocket
// layer. It sits above dino: hosts inject persistence, an LLM runtime factory,
// system prompts and optional product extensions, while the wire contract and
// conversation state machine stay in cortex.
package sessionapi

import (
	"time"

	"github.com/xichan96/cortex/agent/sessionproto"
)

// Conversation is the host-visible conversation metadata. Product-only fields
// (workspace bindings, edge devices, ...) belong in Metadata or the host's own
// extension routes.
type Conversation struct {
	ID           string            `json:"id"`
	UserID       string            `json:"user_id"`
	Title        string            `json:"title"`
	Model        string            `json:"model,omitempty"`
	SystemPrompt string            `json:"system_prompt,omitempty"`
	Summary      string            `json:"summary,omitempty"`
	State        string            `json:"state,omitempty"`
	LastSeq      int64             `json:"last_seq"`
	LastReadSeq  int64             `json:"last_read_seq"`
	Metadata     map[string]string `json:"metadata,omitempty"`
	CreatedAt    time.Time         `json:"created_at"`
	UpdatedAt    time.Time         `json:"updated_at"`
}

// CreateConversation is the POST /conversations payload.
type CreateConversation struct {
	Title        string            `json:"title,omitempty"`
	Model        string            `json:"model,omitempty"`
	SystemPrompt string            `json:"system_prompt,omitempty"`
	Metadata     map[string]string `json:"metadata,omitempty"`
}

// UpdateConversation is the PUT /conversations/{id} patch. Nil fields are
// unchanged; empty strings are explicit clears.
type UpdateConversation struct {
	Title        *string            `json:"title,omitempty"`
	Model        *string            `json:"model,omitempty"`
	SystemPrompt *string            `json:"system_prompt,omitempty"`
	Metadata     *map[string]string `json:"metadata,omitempty"`
}

// MessagePage is the GET /conversations/{id}/messages result.
type MessagePage struct {
	Messages []*sessionproto.Message `json:"messages"`
	HasMore  bool                    `json:"has_more"`
	NextSeq  int64                   `json:"next_seq"`
}
