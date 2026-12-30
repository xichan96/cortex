package factory

import (
	"context"

	agentskills "github.com/xichan96/cortex/agent/skills"
	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/session/permission"
)

// SessionToolPolicy is a per-session replacement for the tool-name lists in
// Config.Tools (Allowed / ApprovalRequired / Denied). It is intentionally
// limited to tool names: prompt, skills, and MCP selection stay factory-wide in
// this round.
//
// The three lists are interpreted exactly like Config.Tools:
//
//	Denied           -> permission.ActionDeny
//	ApprovalRequired -> permission.ActionAsk
//	Allowed          -> permission.ActionAllow
//
// Deny wins over ask, and ask wins over allow. When Allowed is non-empty every
// tool not listed (directly or through Denied/ApprovalRequired) is denied, so
// the policy can act as a whitelist. When Allowed is empty no whitelist
// wildcard is added; evaluation then reaches permission.DefaultRuleset's first
// rule, a "*" allow, so an empty policy is unrestricted. This mirrors
// Config.Tools' existing "empty Allowed = unrestricted" semantics.
//
// A policy is a replacement, not an intersection: it replaces Config.Tools and
// Config.Permission for that session. The host is responsible for building a
// correct policy; in particular the factory does not clamp a policy to the
// configured Denied list. A nil *SessionToolPolicy means "use Config".
type SessionToolPolicy struct {
	Allowed          []string
	ApprovalRequired []string
	Denied           []string
}

// SessionToolPolicyProvider resolves the policy for one session. Returning nil
// keeps the factory-wide Config.Tools / Config.Permission behavior for that
// session.
//
// The provider is called for every session creation and, lazily, by the
// pipeline approval authorizer. It may be called concurrently by several
// sessions, so implementations must be safe for concurrent use. It is never
// invoked while the factory or authorizer holds an internal lock: it may call
// back into the factory.
type SessionToolPolicyProvider func(sessionID string) *SessionToolPolicy

// WithSessionToolPolicy installs a per-session tool policy provider. Passing
// nil (or not using the option) keeps the existing Config.Tools /
// Config.Permission behavior unchanged.
//
// The resolved policy drives every tool-name gate for that session:
//
//   - the CreateSession visibility filter (direct, long-term-memory, injected,
//     and tool_search tools);
//   - Deferred tool pre-wrapping (denied Deferred tools are not registered for
//     discovery);
//   - session tools injected through WithSessionTools;
//   - the pipeline approval authorizer, which resolves the evaluator by
//     pipeline.Call.SessionID instead of using the construction-time snapshot.
func WithSessionToolPolicy(provider SessionToolPolicyProvider) Option {
	return func(f *sessionFactory) {
		f.sessionToolPolicy = provider
		// The approval authorizer is built during construction, before options
		// run; keep its resolver in sync. A nil provider restores the
		// construction-time Config snapshot.
		if f.approvalAuthorizer != nil {
			f.approvalAuthorizer.setSessionToolPolicy(provider)
		}
	}
}

// ruleset builds the tool-name ruleset for this policy using the same rule
// order and wildcard semantics as permission.FromAllowDenyAsk +
// permission.DefaultRuleset in sessionFactory.permissionRuleset.
func (p *SessionToolPolicy) ruleset() permission.Ruleset {
	if p == nil {
		return nil
	}
	base := permission.FromAllowDenyAsk(p.Denied, p.ApprovalRequired, p.Allowed)
	if len(p.Allowed) > 0 {
		// A non-empty Allowed list is a whitelist. Session defaults explicitly
		// allow edit/todoread/todowrite, and specific rules beat the trailing
		// "*" deny; merging them would silently widen the host's whitelist.
		return base
	}
	return permission.Merge(base, permission.SessionRuleset())
}

// resolveSessionToolPolicy invokes the host provider outside any factory lock.
// It must be called before f.mu is acquired so host code can re-enter the
// factory without deadlocking.
func (f *sessionFactory) resolveSessionToolPolicy(sessionID string) *SessionToolPolicy {
	if f == nil || f.sessionToolPolicy == nil {
		return nil
	}
	return f.sessionToolPolicy(sessionID)
}

// newSessionEvaluator returns the evaluator for a resolved policy. A nil policy
// falls back to the factory-wide ruleset, so the nil path allocates exactly the
// same evaluator as before this feature.
func (f *sessionFactory) newSessionEvaluator(policy *SessionToolPolicy) *permission.Evaluator {
	if policy != nil {
		return permission.NewEvaluator(policy.ruleset())
	}
	return permission.NewEvaluator(f.permissionRuleset())
}

// SessionSystemPromptProvider resolves a per-session base system prompt. It is
// the single-factory replacement for giving every role (for example a host's
// user/task/admin configurations) its own Config.SystemPrompt.
//
// The provider is resolved once per CreateSession call, before the factory lock
// is taken. It is host code and may be called concurrently for different
// sessions, and it may call back into the factory (for example to read skills
// or config) without deadlocking.
//
// Returning ok=false keeps the factory-wide base (Config.SystemPrompt, or the
// home SYSTEM.md prompt when one is configured); returning ok=true replaces
// that base. Everything else composeSystemPrompt appends still applies:
// APPEND_SYSTEM.md, context files, and the per-session WithExtraSystemPrompt.
// The skill catalog suffix is unaffected by this provider.
//
// A nil provider (or not using WithSessionSystemPrompt) restores the v1.27
// behavior exactly.
type SessionSystemPromptProvider func(sessionID string) (prompt string, ok bool)

// WithSessionSystemPrompt installs a per-session base system prompt provider.
// Passing nil keeps the factory-wide base for every session.
func WithSessionSystemPrompt(provider SessionSystemPromptProvider) Option {
	return func(f *sessionFactory) {
		f.sessionSystemPrompt = provider
	}
}

// SessionSkillFilter decides whether one indexed skill is visible to a session.
// Unlike Config.Skills.Filter (which excludes entries at index construction and
// therefore for the whole factory), this filter is layered on top of the index
// and evaluated per request:
//
//   - the model-visible skill catalog in the system prompt is rendered from the
//     filtered view;
//   - the "skill" tool treats a filtered skill as if it did not exist
//     (lookup/load return the same "not found" error as an unknown name).
//
// Returning false hides the skill; returning true leaves it visible exactly as
// without a filter. A nil filter (or not using WithSessionSkillFilter) restores
// the v1.27 behavior.
//
// An empty session id means "no filtering": the filter is never invoked. This
// keeps paths that have no session context (host-side catalog rendering, token
// estimation) compatible with the unfiltered index. The "skill" tool always
// runs with a session id in normal engine execution.
type SessionSkillFilter func(sessionID string, entry *agentskills.Entry) bool

// WithSessionSkillFilter installs a per-session skill visibility filter. It
// must be installed before sessions are created; the filter itself may be
// called concurrently by several sessions and must be safe for that.
func WithSessionSkillFilter(filter SessionSkillFilter) Option {
	return func(f *sessionFactory) {
		f.sessionSkillFilter = filter
		// The skill tool is built during construction, before options run; keep
		// the shared instance in sync so loads are filtered too.
		if f.skillTool != nil {
			f.skillTool.SetSessionFilter(filter)
		}
	}
}

// resolveSessionSystemPrompt invokes the host provider outside any factory
// lock. It must be called before f.mu is acquired so host code can re-enter
// the factory without deadlocking.
func (f *sessionFactory) resolveSessionSystemPrompt(sessionID string) (string, bool) {
	if f == nil || f.sessionSystemPrompt == nil {
		return "", false
	}
	return f.sessionSystemPrompt(sessionID)
}

// skillVisibleToSession reports whether entry is visible to sessionID. An
// empty session id or a nil filter means visible (v1.27 behavior).
func (f *sessionFactory) skillVisibleToSession(sessionID string, entry *agentskills.Entry) bool {
	if f == nil || f.sessionSkillFilter == nil || sessionID == "" {
		return true
	}
	return f.sessionSkillFilter(sessionID, entry)
}

// advertisableSkillsForSession returns Advertisable() narrowed by the session
// filter. Advertisable already returns a fresh slice, so callers never alias
// the index regardless of whether a filter is active.
//
// There is deliberately no per-session cache: the filter is evaluated against
// the live index on every call, so ReloadSkills needs no invalidation step and
// CloseSession has no per-session state to drop.
func (f *sessionFactory) advertisableSkillsForSession(sessionID string) []*agentskills.Entry {
	if f == nil || f.skillIndex == nil {
		return nil
	}
	entries := f.skillIndex.Advertisable()
	if f.sessionSkillFilter == nil || sessionID == "" {
		return entries
	}
	filtered := make([]*agentskills.Entry, 0, len(entries))
	for _, entry := range entries {
		if f.skillVisibleToSession(sessionID, entry) {
			filtered = append(filtered, entry)
		}
	}
	return filtered
}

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
func WithSessionToolSchema(provider SessionToolSchemaProvider) Option {
	return func(f *sessionFactory) {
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
func (f *sessionFactory) applySessionToolSchema(sessionID string, tool types.Tool) types.Tool {
	if f == nil || f.sessionToolSchema == nil || tool == nil {
		return tool
	}
	schema := f.sessionToolSchema(sessionID, tool.Name(), tool.Schema())
	if schema == nil {
		return tool
	}
	return &sessionSchemaTool{inner: tool, schema: schema}
}
