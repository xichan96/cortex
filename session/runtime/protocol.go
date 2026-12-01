package sessionruntime

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// This file owns the transport-neutral session runtime contract. A Runtime is
// one session: it accepts prompts, steering and follow-ups, exposes an
// append-only entry log and publishes a totally ordered event stream.
// Implementations (currently session/client.SessionRuntime) adapt a concrete
// session; transports (agentapi HTTP/WS, JSONL, in-process SDK) are thin I/O
// adapters over this interface and must not duplicate agent logic.
//
// The round-slot state machine in state.go is a separate concern: it is the
// per-turn bookkeeping an L4 host (agentapi) uses around a session.

// Errors returned by Runtime implementations.
var (
	// ErrBusy means a prompt arrived while a run is active without an explicit
	// streaming behavior.
	ErrBusy = errors.New("runtime: session is busy")
	// ErrNotStreaming means a steering message was sent while no run is active.
	ErrNotStreaming = errors.New("runtime: no active run")
	// ErrClosed means the runtime has been closed.
	ErrClosed = errors.New("runtime: session is closed")
	// ErrEntryNotFound means an entry id (or a since/leaf cursor) is unknown.
	ErrEntryNotFound = errors.New("runtime: entry not found")
)

// Disposition reports what happened to a prompt.
type Disposition string

const (
	// DispositionStarted means the prompt started a run.
	DispositionStarted Disposition = "started"
	// DispositionQueued means the prompt was queued for later delivery.
	DispositionQueued Disposition = "queued"
	// DispositionHandled means a handler consumed the prompt; no run started.
	DispositionHandled Disposition = "handled"
)

// StreamingBehavior selects how a prompt arriving during a run is delivered.
type StreamingBehavior string

const (
	// BehaviorSteer injects the message after the current assistant turn and
	// its tool calls, before the next model request.
	BehaviorSteer StreamingBehavior = "steer"
	// BehaviorFollowUp delivers the message once the agent would stop, starting
	// a new round.
	BehaviorFollowUp StreamingBehavior = "followUp"
)

// Image is a transport-neutral image attachment. Exactly one of Data (base64)
// or URL is normally set.
type Image struct {
	Data     []byte `json:"data,omitempty"`
	URL      string `json:"url,omitempty"`
	MIMEType string `json:"mimeType,omitempty"`
	Detail   string `json:"detail,omitempty"`
}

// Message is one user or assistant message.
type Message struct {
	Role   string  `json:"role,omitempty"`
	Text   string  `json:"text"`
	Images []Image `json:"images,omitempty"`
	Source string  `json:"source,omitempty"`
}

// PromptInput is the payload of Prompt.
type PromptInput struct {
	Text              string            `json:"text"`
	Images            []Image           `json:"images,omitempty"`
	Source            string            `json:"source,omitempty"`
	StreamingBehavior StreamingBehavior `json:"streamingBehavior,omitempty"`
}

// StateSnapshot is a point-in-time view of a runtime. It is named distinctly
// from State (the round-slot state machine) to keep the two concerns apart in
// one package.
type StateSnapshot struct {
	SessionID        string `json:"session_id"`
	Model            string `json:"model,omitempty"`
	Thinking         string `json:"thinking,omitempty"`
	IsStreaming      bool   `json:"is_streaming"`
	PendingToolCalls int    `json:"pending_tool_calls"`
	Error            string `json:"error,omitempty"`
}

// EntryType identifies the kind of a transcript entry. The richer entry model
// lives in agent/transcript; the runtime contract only needs a stable minimal
// envelope.
type EntryType string

const (
	// EntryMessage is a user or assistant message.
	EntryMessage EntryType = "message"
	// EntryCustom is an extension-defined entry.
	EntryCustom EntryType = "custom"
	// EntryCompaction records a compaction checkpoint.
	EntryCompaction EntryType = "compaction"
	// EntrySessionInfo records session metadata changes such as a name.
	EntrySessionInfo EntryType = "session_info"
	// EntryModelChange records a model change.
	EntryModelChange EntryType = "model_change"
	// EntryThinking records a thinking-level change.
	EntryThinking EntryType = "thinking_level_change"
)

// Entry is one immutable node in the session's append-only entry tree.
type Entry struct {
	Type      EntryType       `json:"type"`
	ID        string          `json:"id"`
	ParentID  *string         `json:"parentId"`
	Timestamp time.Time       `json:"timestamp"`
	Message   *Message        `json:"message,omitempty"`
	Data      json.RawMessage `json:"data,omitempty"`
}

// EntryQuery selects entries. Since is an exclusive cursor; Leaf selects a
// branch tip (empty means the current active leaf for a single branch, or all
// entries in append order when the implementation keeps abandoned branches).
type EntryQuery struct {
	Since string `json:"since,omitempty"`
	Leaf  string `json:"leaf,omitempty"`
	Limit int    `json:"limit,omitempty"`
}

// EntriesResult is the response of Entries. Leaf always reports the selected
// (or current active) leaf so clients can detect branch movement in one call.
type EntriesResult struct {
	Entries []Entry `json:"entries"`
	Leaf    string  `json:"leaf"`
}

// Unsubscribe removes a subscription.
type Unsubscribe func()

// Runtime is the transport-neutral session interface.
type Runtime interface {
	// Prompt submits a new user turn. During an active run it returns
	// ErrBusy unless PromptInput.StreamingBehavior is set.
	Prompt(ctx context.Context, in PromptInput) (Disposition, error)
	// Steer queues a message for delivery inside the active run.
	Steer(ctx context.Context, m Message) error
	// FollowUp queues a message delivered once the agent would stop.
	FollowUp(ctx context.Context, m Message) error
	// Abort cancels the active run and waits for the session to settle.
	Abort(ctx context.Context) error
	// Subscribe registers an event callback. It returns a cancellation func.
	Subscribe(fn func(Event)) Unsubscribe
	// State returns a snapshot (safe to call at any time).
	State() StateSnapshot
	// Entries reads entries after Since on the branch selected by Leaf.
	Entries(ctx context.Context, q EntryQuery) (*EntriesResult, error)
	// Settled returns a channel closed when no automatic work remains.
	Settled() <-chan struct{}
	// Close stops the session and waits for it to settle.
	Close(ctx context.Context) error
}
