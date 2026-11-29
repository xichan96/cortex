package dino

import agentskills "github.com/xichan96/cortex/agent/skills"

// SessionSystemPromptProvider resolves a per-session base system prompt. It is
// the single-factory replacement for giving every role (for example Dojo's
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
func WithSessionSystemPrompt(provider SessionSystemPromptProvider) FactoryOption {
	return func(f *dinoFactory) {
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
func WithSessionSkillFilter(filter SessionSkillFilter) FactoryOption {
	return func(f *dinoFactory) {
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
func (f *dinoFactory) resolveSessionSystemPrompt(sessionID string) (string, bool) {
	if f == nil || f.sessionSystemPrompt == nil {
		return "", false
	}
	return f.sessionSystemPrompt(sessionID)
}

// skillVisibleToSession reports whether entry is visible to sessionID. An
// empty session id or a nil filter means visible (v1.27 behavior).
func (f *dinoFactory) skillVisibleToSession(sessionID string, entry *agentskills.Entry) bool {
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
func (f *dinoFactory) advertisableSkillsForSession(sessionID string) []*agentskills.Entry {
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
