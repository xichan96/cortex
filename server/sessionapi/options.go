package sessionapi

import (
	"context"
	"net/http"

	"github.com/gorilla/websocket"

	"github.com/xichan96/cortex/agent/types"
	cortexsession "github.com/xichan96/cortex/dino/session"
	"github.com/xichan96/cortex/dino/sessionproto"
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
