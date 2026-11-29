package dino

import (
	"context"

	"github.com/xichan96/cortex/agent/types"
)

// SessionToolSchemaProvider augments one tool's JSON schema for a session. It
// is the per-session counterpart of a tool's own Schema and lets hosts expose
// extra optional arguments without replacing the tool implementation.
//
// It runs once per session per tool during CreateSession, after the session's
// wrappers (path approval, result limiter, loop detection) have been applied,
// so the returned schema is exactly what the model sees. Returning nil keeps
// the inner schema unchanged.
//
// The schema argument is the live schema of a shared tool and may be reused by
// other sessions. Implementations must not mutate it; return a copy instead.
// The provider may be called concurrently for different sessions and must be
// safe for that. A nil provider (or not using WithSessionToolSchema) keeps the
// v1.28 behavior exactly.
type SessionToolSchemaProvider func(sessionID, toolName string, schema map[string]any) map[string]any

// WithSessionToolSchema installs a per-session tool schema provider. Passing
// nil disables augmentation for every session.
func WithSessionToolSchema(provider SessionToolSchemaProvider) FactoryOption {
	return func(f *dinoFactory) {
		f.sessionToolSchema = provider
	}
}

// sessionSchemaTool overrides only the schema: name, description, execution
// and metadata stay those of the wrapped tool. The pipeline validates model
// arguments against this schema, so added properties must be handled by the
// tool's executor (or stripped before delegating).
type sessionSchemaTool struct {
	inner  types.Tool
	schema map[string]any
}

func (t *sessionSchemaTool) Name() string        { return t.inner.Name() }
func (t *sessionSchemaTool) Description() string { return t.inner.Description() }
func (t *sessionSchemaTool) Schema() map[string]any {
	return t.schema
}
func (t *sessionSchemaTool) Execute(ctx context.Context, input map[string]interface{}) (interface{}, error) {
	return t.inner.Execute(ctx, input)
}
func (t *sessionSchemaTool) Metadata() types.ToolMetadata { return t.inner.Metadata() }

// applySessionToolSchema wraps tool with the host provider's schema. It is a
// no-op when no provider is installed or the provider returns nil.
func (f *dinoFactory) applySessionToolSchema(sessionID string, tool types.Tool) types.Tool {
	if f == nil || f.sessionToolSchema == nil || tool == nil {
		return tool
	}
	schema := f.sessionToolSchema(sessionID, tool.Name(), tool.Schema())
	if schema == nil {
		return tool
	}
	return &sessionSchemaTool{inner: tool, schema: schema}
}
