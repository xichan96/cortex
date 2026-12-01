// Package sessionproto defines the persistent session-message layer used by
// the standalone cortex server. It is intentionally host-neutral: the wire
// protocol (message.new/delta/tool_call/finalize, ack, sync.gap) can be layered
// on top of this store by any transport.
//
// The store owns per-conversation protocol sequence numbers. Context/memory
// rows are a separate concern (session chatstore), exactly like Dojo's split
// between protocol rows and memory rows.
package sessionproto

import (
	"context"
	"errors"
	"time"
)

// ErrNotFound is returned when a message id or client id is unknown.
var ErrNotFound = errors.New("sessionproto: message not found")

// Message is one protocol-visible message row. Parts and Tools are JSON
// documents owned by the transport/event mapper.
type Message struct {
	ID             string     `json:"id"`
	ConversationID string     `json:"conversation_id"`
	Seq            int64      `json:"seq"`
	ClientMsgID    string     `json:"client_msg_id,omitempty"`
	Role           string     `json:"role"`
	Content        string     `json:"content"`
	Parts          string     `json:"parts"`
	Tools          string     `json:"tools,omitempty"`
	State          string     `json:"state"`
	Reason         string     `json:"reason,omitempty"`
	Usage          string     `json:"usage,omitempty"`
	ReplyTo        string     `json:"reply_to,omitempty"`
	RegenerateOf   string     `json:"regenerate_of,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
	DeletedAt      *time.Time `json:"deleted_at,omitempty"`
}

// Store is the persistence contract for protocol messages and their sequence
// numbers. Implementations must make Append idempotent per
// (conversation_id, client_msg_id) when client_msg_id is non-empty.
type Store interface {
	// Append assigns the conversation's next seq and inserts m. If m.ID is
	// empty a new id is generated. If m.ClientMsgID already exists, Append
	// returns the existing row in m and does not insert.
	Append(ctx context.Context, m *Message) error
	UpdateContent(ctx context.Context, id, content, parts string) error
	UpdateState(ctx context.Context, id, state, reason string) error
	UpdateUsage(ctx context.Context, id, usage string) error
	GetByID(ctx context.Context, id string) (*Message, error)
	GetByClientMsgID(ctx context.Context, conversationID, clientMsgID string) (*Message, error)
	// Since returns rows with seq > afterSeq in ascending order, at most limit.
	Since(ctx context.Context, conversationID string, afterSeq int64, limit int) ([]*Message, error)
	// NextSeq returns the seq that the next Append will receive.
	NextSeq(ctx context.Context, conversationID string) (int64, error)
	SoftDeleteAll(ctx context.Context, conversationID string) error
	Close() error
}
