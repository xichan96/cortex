package agentapi

import (
	"context"
	"net/http"
	"time"

	"github.com/gorilla/websocket"

	"github.com/xichan96/cortex/agent/types"
	cortexsession "github.com/xichan96/cortex/dino/session"
	"github.com/xichan96/cortex/dino/session/proto"
)

// Authorizer resolves the caller identity from an HTTP request. Hosts with
// their own middleware can skip it and put the user id in the request context
// with WithUserID.
type Authorizer interface {
	Authorize(ctx context.Context, r *http.Request) (userID string, err error)
}

// AuthorizerFunc adapts a function.
type AuthorizerFunc func(ctx context.Context, r *http.Request) (string, error)

func (f AuthorizerFunc) Authorize(ctx context.Context, r *http.Request) (string, error) {
	return f(ctx, r)
}

// RuntimeFactory is the LLM/agent injection point. The host decides the model,
// provider, tools and system prompt; cortex owns the conversation protocol.
type RuntimeFactory interface {
	NewSession(ctx context.Context, cfg SessionConfig) (SessionRuntime, error)
}

// WSHost is the generic protocol connection host (implemented by the app).
// WSUpgrader is optional; hosts with browser-specific origin rules can supply it.

// SessionConfig is passed to RuntimeFactory when a conversation needs its dino
// session created.
type SessionConfig struct {
	Conversation *Conversation
	UserID       string
	SystemPrompt string
}

// SessionRuntime is one live dino session.
type SessionRuntime interface {
	ID() string
	Send(ctx context.Context, parts []sessionproto.AgentMessagePart) (clientMsgID string, err error)
	Cancel(ctx context.Context) error
	Events() <-chan *cortexsession.Event
	Close(ctx context.Context) error
}

// Extensions are optional product hooks. A plain chat host can leave them nil.
type Extensions interface {
	// Tools returns host-specific tools for this conversation.
	Tools(ctx context.Context, conv *Conversation) []types.Tool
	// OnUsage is called after a turn with normalized usage.
	OnUsage(ctx context.Context, conv *Conversation, usage Usage)
}

// TurnExtension is an optional product hook around one turn. PrepareTurn may
// acquire a quota slot and return a release callback; the manager calls it on
// every terminal path. SendParts is what the runtime receives (the protocol
// row keeps the original parts).
type TurnExtension interface {
	PrepareTurn(ctx context.Context, conv *Conversation, userID string, parts []sessionproto.AgentMessagePart) (sendParts []sessionproto.AgentMessagePart, release func(), err error)
	// OnTurnStart runs after the assistant placeholder exists, before the
	// runtime is fed, so hosts can bind request attribution to the turn id.
	OnTurnStart(ctx context.Context, conv *Conversation, userID, messageID string)
	OnTurnEnd(ctx context.Context, conv *Conversation, userID, messageID, state, reason string)
}

// ApprovalSettingsExtension lets a host report live approval settings. When
// implemented it overrides Options.SuppressApprovalUI/ApprovalScope per round.
type ApprovalSettingsExtension interface {
	ApprovalSettings() (suppressUI bool, scope string)
}

// ActionExtension lets a host handle protocol actions that need its own
// conversation manager (regenerate and recall create/rewrite product rows).
type ActionExtension interface {
	Regenerate(ctx context.Context, userID, convID, messageID string) error
	Recall(ctx context.Context, userID, convID, messageID string) error
}

// Usage is the transport-neutral usage passed to Extensions.
type Usage struct {
	Tokens           int64
	PromptTokens     int64
	CompletionTokens int64
	CachedTokens     int64
	CacheWriteTokens int64
	ReasoningTokens  int64
	Cost             float64
	Currency         string
}

// SystemPromptFunc builds the system prompt for a conversation. It is called
// on every session creation; returning "" leaves the prompt to the runtime.
type SystemPromptFunc func(ctx context.Context, conv *Conversation) string

// Options configures a sessionapi Handler.
type Options struct {
	Store        ConversationStore
	Runtime      RuntimeFactory
	Authorize    Authorizer
	SystemPrompt SystemPromptFunc
	Extensions   Extensions
	// WSHost enables GET /ws?v=1. A nil host returns 501 for that route.
	WSHost     sessionproto.WSHost
	WSUpgrader *websocket.Upgrader
	// RoundIdleTimeout finalizes a live round that produced no events for this
	// long. Zero uses 12 minutes.
	// SuppressApprovalUI mirrors Dojo's auto mode: policy decisions are made
	// by the host and should not produce approval.request cards.
	SuppressApprovalUI bool
	ApprovalScope      string
	RoundIdleTimeout   time.Duration
	// BasePath is only used by hosts that mount the handler themselves; it is
	// not stripped by the handler.
	BasePath string
}

type userIDKey struct{}

// WithUserID stores an authenticated user id in a request context. Hosts that
// authenticate outside sessionapi use this instead of Authorizer.
func WithUserID(ctx context.Context, userID string) context.Context {
	return context.WithValue(ctx, userIDKey{}, userID)
}

// UserIDFromContext returns the id stored by WithUserID.
func UserIDFromContext(ctx context.Context) string {
	if v, ok := ctx.Value(userIDKey{}).(string); ok {
		return v
	}
	return ""
}
