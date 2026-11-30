// Package fork copies a conversation into a new branch at an optional anchor
// message. It is the mechanism layer of Dojo's conversation forking: the host
// supplies a narrow Store, and this package owns the copying rules.
//
// Two kinds of rows share the source conversation:
//
//   - protocol rows (OriginChat) are the UI history, ordered by a per-session
//     Seq starting at 1;
//   - memory rows (OriginMemory) are the model's replayed context, ordered by
//     the order they were written (their Seq lives in a disjoint range).
//
// Fork copies a prefix of both kinds, reallocating Seq in each kind's own range
// through Store.AppendProtocol / Store.AppendMemory. It never touches the
// source conversation.
package fork

import (
	"errors"
	"time"
)

// Row origins. A storage adapter must map its origin column to these values;
// protocol and memory rows are fetched and appended through different Store
// methods, so the origin is implied by the method as well.
const (
	OriginChat   = "chat"
	OriginMemory = "memory"
)

// Message states. Only the values relevant to forking are spelled out here;
// hosts may store additional states and pass them through untouched.
const (
	StateStreaming = "streaming"
	StateFinal     = "final"
	StateFailed    = "failed"
	StateCancelled = "cancelled"
	StateRecalled  = "recalled"

	// StateOK is the legacy spelling of StateFinal used by old rows.
	StateOK = "ok"
)

// Session states. A branch is always created active.
const StateActive = "active"

// Title rules shared with the conversation API.
const (
	// MaxTitleRunes is the persisted title limit, counted in runes.
	MaxTitleRunes = 200
	// DefaultTitle is used when the source title is empty.
	DefaultTitle = "未命名会话"
	// BranchTitleSuffix is appended to the source title of a default-named
	// branch.
	BranchTitleSuffix = "（分支）"
)

var (
	// ErrConversationNotFound means the source session is missing or is not
	// owned by the caller.
	ErrConversationNotFound = errors.New("fork: conversation not found")
	// ErrMessageNotFound means the anchor is missing or is not a protocol row.
	ErrMessageNotFound = errors.New("fork: anchor message not found")
	// ErrMessageInvalid means the anchor exists but cannot be forked (for
	// example it is still streaming).
	ErrMessageInvalid = errors.New("fork: anchor message is not forkable")
	// ErrTitleTooLong means the requested title exceeds MaxTitleRunes.
	ErrTitleTooLong = errors.New("fork: title too long")
	// ErrNilStore means Fork was called without a Store.
	ErrNilStore = errors.New("fork: nil store")
)

// Session is the generic session shape needed by forking. A host maps its own
// persistence model to this struct (and back) in Store.
type Session struct {
	ID           string
	OwnerID      string
	Title        string
	Model        string
	SystemPrompt string
	State        string
	LastReadSeq  int64
}

// Message is the generic conversation row needed by forking.
//
// Parts and ToolCalls are opaque JSON strings: fork copies them verbatim so
// tool-call chains and multimodal part coordinates stay unchanged. ClientMsgID
// is deliberately absent: a branch is not a retry target, so idempotency keys
// are not inherited.
type Message struct {
	ID        string
	SessionID string
	Seq       int64
	Origin    string
	Role      string
	Content   string
	ToolCalls string
	Parts     string
	State     string
	Reason    string
	Name      string
	CreatedAt time.Time
	// ReplyTo and RegenerateOf point at earlier protocol rows. Fork rewrites
	// them to the copied message IDs; references outside the copied prefix are
	// cleared.
	ReplyTo      string
	RegenerateOf string
}

// Request describes a fork operation.
type Request struct {
	// OwnerID and SessionID identify the source conversation. The Store must
	// enforce ownership.
	OwnerID   string
	SessionID string
	// AnchorMessageID optionally cuts the branch after this protocol row. Empty
	// means copy the whole conversation.
	AnchorMessageID string
	// Title optionally overrides the branch title. Empty derives
	// "<source title>（分支）".
	Title string
}

// Result reports what the branch contains.
type Result struct {
	// Session is the newly created branch. Its ID is the branch conversation
	// ID.
	Session *Session
	// ProtocolCopied is the number of UI rows copied.
	ProtocolCopied int
	// MemoryCopied is the number of persisted context rows copied.
	MemoryCopied int
	// UserContextAppended reports whether an anchor user message was also
	// written as a synthetic context row (see Fork).
	UserContextAppended bool
	// LastSeq is the highest protocol Seq appended to the branch (0 when no
	// protocol rows were copied).
	LastSeq int64
}

// NormalizeState maps the legacy "ok" spelling (and an empty value) to the
// protocol's final state. Hosts should apply the same normalization when
// reading rows.
func NormalizeState(raw string) string {
	if raw == "" || raw == StateOK {
		return StateFinal
	}
	return raw
}

// NormalizeOrigin maps an empty origin to chat, matching legacy rows.
func NormalizeOrigin(raw string) string {
	if raw == "" {
		return OriginChat
	}
	return raw
}
