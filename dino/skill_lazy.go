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
	catalog, _ := f.renderSkillCatalog()
	return catalog
}

// renderSkillCatalog renders the current catalog and its degradation stats.
func (f *dinoFactory) renderSkillCatalog() (string, agentskills.CatalogStats) {
	if f.skillIndex == nil {
		return "", agentskills.CatalogStats{}
	}
	return agentskills.RenderCatalog(f.skillIndex.Advertisable(), agentskills.CatalogOptions{
		MaxBytes: f.config.Skills.EffectiveCatalogMaxBytes(),
	})
}

// SkillIndex returns the metadata-only skill index (nil when skills are not
// loaded). Hosts use it to list skills and their constraints (allowed-tools,
// paths) without reading bodies.
func (f *dinoFactory) SkillIndex() *agentskills.Index {
	return f.skillIndex
}

// ReloadSkills re-scans the configured roots and replaces the skill index.
// Newly added skills become visible, deleted ones disappear, and changed
// bodies are picked up by LoadBody on the next call. It is a no-op when
// skills were not loaded.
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
