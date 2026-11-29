package dino

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	agentskills "github.com/xichan96/cortex/agent/skills"
	dinoTools "github.com/xichan96/cortex/dino/tools"
	"github.com/xichan96/cortex/pkg/logger"
)

// skillIndexPrompt renders the metadata-only skill index injected into the
// system prompt. Bodies are never included; the model loads them through the
// "skill" tool (or by reading the advertised location).
//
// The provider is called on every LLM request (AgentConfig.SystemPromptProvider),
// so ReloadSkills is visible to active sessions on their next request without
// recreating them. Rendering is cheap (index metadata only).
func (f *dinoFactory) skillIndexPrompt() string {
	return f.skillIndexPromptForSession("")
}

// skillIndexPromptForSession is skillIndexPrompt narrowed by the per-session
// skill filter (WithSessionSkillFilter). An empty session id means no
// filtering, so skillIndexPrompt and callers without session context keep the
// unfiltered v1.27 output.
func (f *dinoFactory) skillIndexPromptForSession(sessionID string) string {
	catalog, _ := f.renderSkillCatalogForSession(sessionID)
	if strings.TrimSpace(catalog) == "" {
		return ""
	}
	return skillIndexInstructions + "\n\n" + catalog + "\n\n" + skillMissingInstruction
}

// skillMissingInstruction 放在目录之后：模型先看完候选列表，再看到「点名技能
// 不在列表时立即报告」，比只看前置规则更不容易去工作区搜索。
const skillMissingInstruction = `缺失技能：点名技能不在上面的列表时立即报告（如 UNAVAILABLE），不要用 Glob/Grep/Read 搜索。 Named skill missing: report immediately; do not search.`

// skillIndexInstructions 是目录之前的简短路由规则。Codex/Pi 的目录都带
// 「匹配就先加载 / 缺失就直说」的约束；dino 之前只有 name+description，
// 模型在技能缺失时会去遍历工作区，增加无谓工具调用。
const skillIndexInstructions = `Skill usage: when a task matches a skill description, load it with the "skill" tool before acting. Follow the loaded body directly; do not Glob/Grep/Read only to verify the skill, an output path, or an existing file unless the body says so. Skill-body paths are relative to the skill directory; write files the user asks for to the workspace root.`

// renderSkillCatalog renders the current catalog and its degradation stats.
func (f *dinoFactory) renderSkillCatalog() (string, agentskills.CatalogStats) {
	return f.renderSkillCatalogForSession("")
}

// renderSkillCatalogForSession renders the catalog visible to one session.
// Rendering is cheap (metadata only) and is intentionally not cached: a cache
// would need invalidation on ReloadSkills and on session close for every
// filter, while the index is in-memory metadata.
func (f *dinoFactory) renderSkillCatalogForSession(sessionID string) (string, agentskills.CatalogStats) {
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
// to the returned entries (Dojo's UI already filters by role).
func (f *dinoFactory) SkillIndex() *agentskills.Index {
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
func (f *dinoFactory) ReloadSkills(ctx context.Context) error {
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
		logger.Warn("[DinoFactory] skill catalog degraded to fit the prompt budget",
			slog.String("stats", stats.String()))
	}
	return nil
}

// SkillAllowedTools returns the allowed-tools declared by one skill. The
// second result is false when the skill is unknown or unrestricted. This is
// the read side of allowed_tools pre-approval; see GrantSkillAllowedTools and
// RestrictToolNames for the enforcement/filtering alternatives.
func (f *dinoFactory) SkillAllowedTools(name string) ([]string, bool) {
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
func (f *dinoFactory) GrantSkillAllowedTools(sessionID, name string) bool {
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
func (f *dinoFactory) lookupSkill(name string) (*agentskills.Entry, bool) {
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
// dino's built-in behavior is pre-approval (Skills.PreApproveAllowedTools),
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
func warnUnknownSkillTools(registry *dinoTools.Registry, entries []*agentskills.Entry) {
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
