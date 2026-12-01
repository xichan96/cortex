package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/xichan96/cortex/agent/skills"
	"github.com/xichan96/cortex/agent/types"
)

// SkillInvocation is one skill-body load. Hosts wire an observer to record
// activation, truncation and latency without parsing tool output.
type SkillInvocation struct {
	Skill        string
	Path         string
	Kind         string // "tool"; explicit /skill:name expansion is host-emitted
	SessionID    string
	Duration     time.Duration
	Truncated    bool
	AllowedTools []string
	Err          error
}

// SkillObserver receives every skill invocation.
type SkillObserver func(SkillInvocation)

// LazySkillOptions configures the lazy skill tool.
type LazySkillOptions struct {
	// MaxBodyBytes caps the body; <= 0 means unlimited.
	MaxBodyBytes int
	// Observer receives one event per load.
	Observer SkillObserver
	// Grant records a successfully loaded skill's allowed-tools for a session.
	// nil disables pre-approval.
	Grant func(sessionID string, allowedTools []string)
	// SessionFilter, when non-nil, hides skills per session. A hidden skill is
	// reported exactly like an unknown one. An empty session id means no
	// filtering. The filter is read on every Execute and must be safe for
	// concurrent use.
	SessionFilter func(sessionID string, entry *skills.Entry) bool
}

// LazySkillTool is the lazy-loading variant of SkillTool. It holds only the
// skill index (metadata) and reads a skill body on demand from disk, so
// startup never pays for bodies of skills that are never used.
//
// The tool keeps the "skill" name and the skill_name/input parameters of
// SkillTool, so existing prompts and hosts keep working unchanged.
type LazySkillTool struct {
	index         *skills.Index
	maxBodyBytes  int
	observer      SkillObserver
	grant         func(sessionID string, allowedTools []string)
	sessionFilter func(sessionID string, entry *skills.Entry) bool
}

// NewLazySkillTool builds the skill tool backed by a metadata-only index.
// A nil index is tolerated: execution then reports that skills are
// unavailable instead of panicking. Bodies are returned in full.
func NewLazySkillTool(index *skills.Index) types.Tool {
	return NewLazySkillToolWithOptions(index, LazySkillOptions{})
}

// NewLazySkillToolWithLimit is NewLazySkillTool with a body cap. A positive
// maxBodyBytes truncates long bodies on a UTF-8 boundary and adds a notice
// pointing at the skill file; <= 0 keeps the unlimited legacy behavior.
func NewLazySkillToolWithLimit(index *skills.Index, maxBodyBytes int) types.Tool {
	return NewLazySkillToolWithOptions(index, LazySkillOptions{MaxBodyBytes: maxBodyBytes})
}

// NewLazySkillToolWithOptions builds the tool with an observer and/or grant
// callback. The concrete pointer is returned so the host can call
// SetObserver after factory options are applied.
func NewLazySkillToolWithOptions(index *skills.Index, opts LazySkillOptions) *LazySkillTool {
	return &LazySkillTool{
		index:         index,
		maxBodyBytes:  opts.MaxBodyBytes,
		observer:      opts.Observer,
		grant:         opts.Grant,
		sessionFilter: opts.SessionFilter,
	}
}

// SetObserver installs or replaces the invocation observer.
func (t *LazySkillTool) SetObserver(obs SkillObserver) {
	if t != nil {
		t.observer = obs
	}
}

// SetSessionFilter installs or removes the per-session visibility filter.
// Call it before the tool is used; the filter itself is read on every Execute.
func (t *LazySkillTool) SetSessionFilter(filter func(sessionID string, entry *skills.Entry) bool) {
	if t != nil {
		t.sessionFilter = filter
	}
}

func (t *LazySkillTool) Name() string {
	return "skill"
}

func (t *LazySkillTool) Description() string {
	return "Load a skill's instructions. Each skill contains specialized instructions; their bodies are read on demand. " +
		"Call this with the skill name before doing work the skill covers, then follow the returned instructions."
}

func (t *LazySkillTool) Schema() map[string]interface{} {
	return map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"skill_name": map[string]interface{}{
				"type":        "string",
				"description": "The name of the skill to use",
			},
			"input": map[string]interface{}{
				"type":        "string",
				"description": "Input for the skill task",
			},
		},
		"required": []string{"skill_name"},
	}
}

// Execute resolves the skill, loads its body from disk, and renders the
// expansion block. Unknown skills and unreadable/invalid files return a
// recoverable error so the model can correct itself instead of aborting the
// turn.
func (t *LazySkillTool) Execute(ctx context.Context, input map[string]interface{}) (interface{}, error) {
	start := time.Now()
	inv := SkillInvocation{
		Kind:      "tool",
		SessionID: types.SessionIDFromContext(ctx),
	}
	out, err := t.execute(ctx, input, &inv)
	inv.Duration = time.Since(start)
	inv.Err = err
	if t.observer != nil {
		t.observer(inv)
	}
	return out, err
}

// execute performs the load and fills inv for the observer.
func (t *LazySkillTool) execute(ctx context.Context, input map[string]interface{}, inv *SkillInvocation) (interface{}, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if t.index == nil {
		return nil, errors.New("skills are not available in this session")
	}

	skillName := firstString(input, "skill_name", "skillName", "name")
	if skillName == "" {
		return nil, errors.New("skill_name is required")
	}
	inv.Skill = skillName

	entry, ok := t.lookup(skillName, inv.SessionID)
	if !ok {
		return nil, fmt.Errorf("skill not found: %s (call the skill tool with a name advertised in <available_skills>)", skillName)
	}
	inv.Skill = entry.Name
	inv.Path = entry.Path
	inv.AllowedTools = entry.AllowedTools()

	body, truncated, err := t.index.LoadBodyLimited(entry.Name, t.maxBodyBytes)
	if err != nil {
		// Recoverable: the file may have been moved, deleted, or edited into an
		// invalid state. The model can retry after the host reloads skills.
		return nil, fmt.Errorf("skill %q could not be loaded: %w (the skill file may have changed; retry after skills are reloaded)", entry.Name, err)
	}
	inv.Truncated = truncated

	// Pre-approve only after a successful load: a failed or unknown skill must
	// not grant anything.
	if t.grant != nil && inv.SessionID != "" && len(inv.AllowedTools) > 0 {
		t.grant(inv.SessionID, inv.AllowedTools)
	}

	return FormatSkillExpansionLimited(entry, body, firstString(input, "input", "task", "query"), t.maxBodyBytes, truncated), nil
}

// lookup resolves a skill name (case-insensitively) and applies the session
// filter. A hidden skill is indistinguishable from an unknown one.
func (t *LazySkillTool) lookup(name, sessionID string) (*skills.Entry, bool) {
	entry, ok := t.resolve(name)
	if !ok || !t.visibleTo(sessionID, entry) {
		return nil, false
	}
	return entry, true
}

func (t *LazySkillTool) resolve(name string) (*skills.Entry, bool) {
	if entry, ok := t.index.Get(name); ok {
		return entry, true
	}
	// Skill names are case-insensitive for model convenience; discovery keeps
	// the canonical spelling.
	for _, entry := range t.index.All() {
		if strings.EqualFold(entry.Name, name) {
			return entry, true
		}
	}
	return nil, false
}

// visibleTo reports whether the session may use entry. An empty session id or
// a nil filter means visible (v1.27 behavior).
func (t *LazySkillTool) visibleTo(sessionID string, entry *skills.Entry) bool {
	if t.sessionFilter == nil || sessionID == "" || entry == nil {
		return true
	}
	return t.sessionFilter(sessionID, entry)
}

func (t *LazySkillTool) Metadata() types.ToolMetadata {
	return types.ToolMetadata{
		ToolType: "builtin",
		Priority: 5,
	}
}

// FormatSkillExpansion renders a skill body the way the model should see it:
// the skill name, the absolute location, the directory relative references
// resolve against, the declared constraints (both human-readable lines and a
// machine-readable Policy line), and finally the body (plus the caller's input
// appended as <args> when present).
func FormatSkillExpansion(entry *skills.Entry, body, input string) string {
	return FormatSkillExpansionLimited(entry, body, input, 0, false)
}

// FormatSkillExpansionLimited is FormatSkillExpansion with an explicit body
// truncation signal. When truncated is true it adds a notice with the cap and
// the location of the full file, so the model can read the remainder instead
// of assuming the instructions ended.
func FormatSkillExpansionLimited(entry *skills.Entry, body, input string, maxBodyBytes int, truncated bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Skill: %s\n", entry.Name)
	fmt.Fprintf(&b, "Location: %s\n", entry.Path)
	fmt.Fprintf(&b, "Skill directory (resolve relative paths from here): %s\n", entry.BaseDir)
	if truncated {
		fmt.Fprintf(&b, "Truncated: body capped at %d bytes; open Location for the full file\n", maxBodyBytes)
	}
	if tools := entry.AllowedTools(); len(tools) > 0 {
		fmt.Fprintf(&b, "Allowed tools: %s\n", strings.Join(tools, ", "))
	}
	if paths := entry.Paths(); len(paths) > 0 {
		fmt.Fprintf(&b, "Paths: %s\n", strings.Join(paths, ", "))
	}
	// The structured policy lets hosts and the model apply the constraints
	// without parsing the prose lines. It is additive: the body format below
	// and the skill_name/input parameters are unchanged.
	if policy := skills.FromEntry(entry); !policy.Empty() {
		if encoded, err := json.Marshal(policy); err == nil {
			fmt.Fprintf(&b, "Policy: %s\n", encoded)
		}
	}
	b.WriteString("\n")
	fmt.Fprintf(&b, "<skill name=%q location=%q>\n", entry.Name, entry.Path)
	b.WriteString(body)
	if !strings.HasSuffix(body, "\n") {
		b.WriteString("\n")
	}
	b.WriteString("</skill>")
	if input != "" {
		b.WriteString("\n<args>")
		b.WriteString(input)
		b.WriteString("</args>")
	}
	return b.String()
}
