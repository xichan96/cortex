package factory

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	agentskills "github.com/xichan96/cortex/agent/skills"
	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/pkg/logger"
	sessionTools "github.com/xichan96/cortex/session/tools"
)

// skillIndexPrompt renders the metadata-only skill index injected into the
// system prompt. Bodies are never included; the model loads them through the
// "skill" tool (or by reading the advertised location).
//
// The provider is called on every LLM request (AgentConfig.SystemPromptProvider),
// so ReloadSkills is visible to active sessions on their next request without
// recreating them. Rendering is cheap (index metadata only).
func (f *sessionFactory) skillIndexPrompt() string {
	return f.skillIndexPromptForSession("")
}

// skillIndexPromptForSession is skillIndexPrompt narrowed by the per-session
// skill filter (WithSessionSkillFilter). An empty session id means no
// filtering, so skillIndexPrompt and callers without session context keep the
// unfiltered v1.27 output.
func (f *sessionFactory) skillIndexPromptForSession(sessionID string) string {
	catalog, _ := f.renderSkillCatalogForSession(sessionID)
	if strings.TrimSpace(catalog) == "" {
		return ""
	}
	return skillIndexInstructions + "\n\n" + catalog + "\n\n" + skillMissingInstruction
}

// skillMissingInstruction 放在目录之后：模型先看完候选列表，再看到「点名技能
// 不在列表时立即报告」，比只看前置规则更不容易去工作区搜索。
const skillMissingInstruction = `缺失技能：点名技能不在上面的列表时立即报告（如 UNAVAILABLE），不要用 Glob/Grep/Read 搜索。 Named skill missing: report immediately; do not search.`

// skillIndexInstructions 是目录之前的简短路由规则。技能目录要带
// 「匹配就先加载 / 缺失就直说」的约束；否则模型在技能缺失时会去遍历工作区，
// 增加无谓工具调用。
const skillIndexInstructions = `Skill usage: when a task matches a skill description, load it with the "skill" tool before acting. Follow the loaded body directly; do not Glob/Grep/Read only to verify the skill, an output path, or an existing file unless the body says so. Skill-body paths are relative to the skill directory; write files the user asks for to the workspace root.`

// renderSkillCatalog renders the current catalog and its degradation stats.
func (f *sessionFactory) renderSkillCatalog() (string, agentskills.CatalogStats) {
	return f.renderSkillCatalogForSession("")
}

// renderSkillCatalogForSession renders the catalog visible to one session.
// Rendering is cheap (metadata only) and is intentionally not cached: a cache
// would need invalidation on ReloadSkills and on session close for every
// filter, while the index is in-memory metadata.
func (f *sessionFactory) renderSkillCatalogForSession(sessionID string) (string, agentskills.CatalogStats) {
	if f.skillIndex == nil {
		return "", agentskills.CatalogStats{}
	}
	entries := f.advertisableSkillsForSession(sessionID)
	maxBytes := f.config.Skills.EffectiveCatalogMaxBytes()
	if maxBytes > 0 {
		// 路由指令也算在同一个 prompt 预算里；否则 8KB 配置实际会变成 8KB+指令。
		reserve := len(skillIndexInstructions) + len(skillMissingInstruction) + 4
		if maxBytes <= reserve {
			return "", agentskills.CatalogStats{Degraded: true, Total: len(entries)}
		}
		maxBytes -= reserve
	}
	return agentskills.RenderCatalog(entries, agentskills.CatalogOptions{
		MaxBytes: maxBytes,
	})
}

// SkillIndex returns the metadata-only skill index (nil when skills are not
// loaded). Hosts use it to list skills and their constraints (allowed-tools,
// paths) without reading bodies.
//
// It is the factory-wide, unfiltered view: WithSessionSkillFilter narrows the
// model catalog and the "skill" tool per session but cannot narrow this
// pointer. Hosts that need per-session visibility must apply their own filter
// to the returned entries (the host UI already filters by role).
func (f *sessionFactory) SkillIndex() *agentskills.Index {
	return f.skillIndex
}

// ReloadSkills re-scans the configured roots and replaces the skill index.
// Newly added skills become visible, deleted ones disappear, and changed
// bodies are picked up by LoadBody on the next call. It is a no-op when
// skills were not loaded.
//
// Per-session filters (WithSessionSkillFilter) are evaluated on every request
// against the replaced index, so there is no extra invalidation step: a newly
// discovered skill is filtered like any other on its first render. The
// degradation warning below is computed from the factory-wide catalog, not
// from any single session's filtered view.
func (f *sessionFactory) ReloadSkills(ctx context.Context) error {
	if f.skillIndex == nil {
		return nil
	}
	diags, err := f.skillIndex.Reload(ctx)
	logSkillDiagnostics(diags)
	if err != nil {
		return fmt.Errorf("reload skills: %w", err)
	}
	if f.tools != nil {
		warnUnknownSkillTools(f.tools, f.skillIndex.All())
	}
	if _, stats := f.renderSkillCatalog(); stats.Degraded {
		logger.Warn("[session] skill catalog degraded to fit the prompt budget",
			slog.String("stats", stats.String()))
	}
	return nil
}

// SkillAllowedTools returns the allowed-tools declared by one skill. The
// second result is false when the skill is unknown or unrestricted. This is
// the read side of allowed_tools pre-approval; see GrantSkillAllowedTools and
// RestrictToolNames for the enforcement/filtering alternatives.
func (f *sessionFactory) SkillAllowedTools(name string) ([]string, bool) {
	entry, ok := f.lookupSkill(name)
	if !ok {
		return nil, false
	}
	tools := entry.AllowedTools()
	return tools, len(tools) > 0
}

// GrantSkillAllowedTools records a skill's allowed-tools for one session. The
// model "skill" tool calls the same grant callback automatically; hosts that
// expand /skill:name themselves use this method instead.
func (f *sessionFactory) GrantSkillAllowedTools(sessionID, name string) bool {
	if f.skillGrants == nil || sessionID == "" {
		return false
	}
	entry, ok := f.lookupSkill(name)
	if !ok {
		return false
	}
	tools := entry.AllowedTools()
	if len(tools) == 0 {
		return false
	}
	f.skillGrants.Grant(sessionID, tools)
	return true
}

// lookupSkill resolves a name case-insensitively, matching the tool behavior.
func (f *sessionFactory) lookupSkill(name string) (*agentskills.Entry, bool) {
	if f.skillIndex == nil {
		return nil, false
	}
	if entry, ok := f.skillIndex.Get(name); ok {
		return entry, true
	}
	for _, entry := range f.skillIndex.All() {
		if strings.EqualFold(entry.Name, name) {
			return entry, true
		}
	}
	return nil, false
}

// RestrictToolNames returns the subset of available tool names permitted by a
// skill's allowed_tools declaration.
//
// An empty allowed list means "no restriction" and every available name is
// returned (as a copy). Names are matched exactly; allowed names that do not
// exist in available are ignored — they are reported at startup by
// warnUnknownSkillTools instead. The order of available is preserved.
//
// session's built-in behavior is pre-approval (Skills.PreApproveAllowedTools),
// not hard restriction. Hosts that want to limit the exposed tool set can use
// this helper; the engine does not apply it automatically.
func RestrictToolNames(available, allowed []string) []string {
	if len(allowed) == 0 {
		return append([]string(nil), available...)
	}
	permitted := make(map[string]struct{}, len(allowed))
	for _, name := range allowed {
		permitted[name] = struct{}{}
	}
	out := make([]string, 0, len(available))
	for _, name := range available {
		if _, ok := permitted[name]; ok {
			out = append(out, name)
		}
	}
	return out
}

// logSkillDiagnostics surfaces discovery diagnostics (name collisions,
// missing descriptions, unreadable files) at warning level.
func logSkillDiagnostics(diags []agentskills.Diagnostic) {
	for _, d := range diags {
		logger.Warn("skill diagnostic",
			slog.String("kind", d.Kind),
			slog.String("path", d.Path),
			slog.String("message", d.Message))
	}
}

// warnUnknownSkillTools warns about allowed-tools entries that name a tool the
// factory does not know. Design 6.5 requires an explicit warning rather than
// silently ignoring unknown declarations.
func warnUnknownSkillTools(registry *sessionTools.Registry, entries []*agentskills.Entry) {
	if registry == nil {
		return
	}
	for _, entry := range entries {
		for _, name := range entry.AllowedTools() {
			if _, err := registry.Get(name); err != nil {
				logger.Warn("skill declares unknown tool in allowed-tools",
					slog.String("skill", entry.Name),
					slog.String("tool", name))
			}
		}
	}
}

// PolicyForSkill resolves the constraint policy declared by a skill. The second
// result reports whether the skill exists; a nil index or an unknown name
// yields (zero policy, false). Lookup is exact first, then case-insensitive to
// match the lazy "skill" tool's name handling.
//
// PolicyForSkill is the read side of the round-scoped enforcement described in
// design 6.5. Wiring the resulting policy into the engine's tool list for the
// activation turn is intentionally outside this package's scope; hosts can use
// ApplySkillPolicy for that.
func PolicyForSkill(index *agentskills.Index, name string) (agentskills.SkillPolicy, bool) {
	if index == nil || strings.TrimSpace(name) == "" {
		return agentskills.SkillPolicy{}, false
	}
	if entry, ok := index.Get(name); ok {
		return agentskills.FromEntry(entry), true
	}
	for _, entry := range index.All() {
		if strings.EqualFold(entry.Name, name) {
			return agentskills.FromEntry(entry), true
		}
	}
	return agentskills.SkillPolicy{}, false
}

// ApplySkillPolicy narrows a tool list to the names permitted by a skill's
// allowed_tools declaration, preserving input order.
//
// An empty AllowedTools list means "no restriction": tools is returned as-is
// (the same slice, not a copy). Declared names that do not exist in tools are
// ignored; they are reported separately at startup by warnUnknownSkillTools so
// they are not silently dropped (design 6.5).
//
// The policy's Paths field does not affect the tool list; it governs which
// skills are advertisable (see agentskills.AdvertisableForPaths).
func ApplySkillPolicy(tools []types.Tool, policy agentskills.SkillPolicy) []types.Tool {
	if len(policy.AllowedTools) == 0 {
		return tools
	}

	permitted := make(map[string]struct{}, len(policy.AllowedTools))
	for _, name := range policy.AllowedTools {
		permitted[name] = struct{}{}
	}

	out := make([]types.Tool, 0, len(tools))
	for _, tool := range tools {
		if tool == nil {
			continue
		}
		if _, ok := permitted[tool.Name()]; ok {
			out = append(out, tool)
		}
	}
	return out
}

// skillGrantStore holds the tools a skill declared in allowed-tools, keyed by
// session. The approval authorizer consults it to skip the "ask" step for
// tools the currently loaded skill already declared.
//
// Grants are session-scoped: loading a skill once pre-approves its declared
// tools for the rest of that session. Only tools that would otherwise be
// "ask" are affected; deny rules still win in permissionAuthorizer.
//
// The store is only created when Skills.PreApproveAllowedTools is enabled.
type skillGrantStore struct {
	mu        sync.RWMutex
	bySession map[string]map[string]struct{}
}

func newSkillGrantStore() *skillGrantStore {
	return &skillGrantStore{bySession: make(map[string]map[string]struct{})}
}

// Grant records tools for a session. Empty session or tools are ignored.
func (s *skillGrantStore) Grant(sessionID string, tools []string) {
	if s == nil || sessionID == "" || len(tools) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	set := s.bySession[sessionID]
	if set == nil {
		set = make(map[string]struct{}, len(tools))
		s.bySession[sessionID] = set
	}
	for _, tool := range tools {
		if tool != "" {
			set[tool] = struct{}{}
		}
	}
}

// Allowed reports whether the tool was granted for the session.
func (s *skillGrantStore) Allowed(sessionID, tool string) bool {
	if s == nil || sessionID == "" || tool == "" {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, ok := s.bySession[sessionID][tool]
	return ok
}

// Reset drops all grants for one session (used when the session closes or the
// host wants to revoke skill-derived approvals).
func (s *skillGrantStore) Reset(sessionID string) {
	if s == nil || sessionID == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.bySession, sessionID)
}
