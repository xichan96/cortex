package preamble

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/xichan96/cortex/agent/types"
)

// DefaultMaxSkillBytes mirrors the skill tool's default body cap.
const DefaultMaxSkillBytes = 64 << 10

// Skill is the metadata the mechanism needs for an expandable skill.
type Skill struct {
	Name         string
	Path         string
	BaseDir      string
	AllowedTools []string
}

// SkillExpansion is a rendered skill body.
type SkillExpansion struct {
	Text      string
	Truncated bool
}

// SkillProvider resolves skills visible to the current caller and renders an
// explicit `/skill:name args` invocation. The host owns role filtering,
// discovery and body loading; the mechanism owns command parsing and part
// replacement.
type SkillProvider interface {
	LookupSkill(ctx context.Context, name string) (Skill, bool)
	ExpandSkill(ctx context.Context, name, args string, maxBytes int) (SkillExpansion, error)
}

// ExpandInfo describes one attempted expansion for host observability.
type ExpandInfo struct {
	Skill        string
	Path         string
	AllowedTools []string
	Duration     time.Duration
	Truncated    bool
	Err          error
}

// Expander detects `/skill:name args` in the first text part and expands it.
type Expander struct {
	Provider SkillProvider
	// MaxBytes caps the rendered body; <= 0 means DefaultMaxSkillBytes.
	MaxBytes int
	// Failure renders the "not executed" note. Nil uses a neutral default.
	Failure func(err error) string
	// Observe is called after every attempted expansion, including failures.
	Observe func(ctx context.Context, info ExpandInfo)
}

// Expansion is the result of Expand.
//
// Parts is the model-visible part list: the command text is replaced by args,
// or removed when args is empty. Extra carries the skill body (or the failure
// note) and is appended after the user parts when building the round input.
// Skill is the matched name, empty when the input was not a command.
type Expansion struct {
	Parts []types.MessagePart
	Extra []types.MessagePart
	Skill string
}

// Expand parses the first text part and expands an explicit skill command.
// The input slice is not mutated: on success Parts is a copy.
func (e *Expander) Expand(ctx context.Context, parts []types.MessagePart) Expansion {
	if e == nil || e.Provider == nil || len(parts) == 0 {
		return Expansion{Parts: parts}
	}

	pos := -1
	var text string
	for i, part := range parts {
		if t, ok := part.(types.TextPart); ok {
			pos, text = i, t.Text
			break
		}
	}
	if pos < 0 {
		return Expansion{Parts: parts}
	}
	trimmed := strings.TrimSpace(text)
	if !strings.HasPrefix(trimmed, "/skill:") {
		return Expansion{Parts: parts}
	}
	rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "/skill:"))
	if rest == "" {
		return Expansion{Parts: parts}
	}
	name, args := rest, ""
	if i := strings.IndexAny(rest, " \t\r\n"); i >= 0 {
		name, args = strings.TrimSpace(rest[:i]), strings.TrimSpace(rest[i:])
	}
	if name == "" {
		return Expansion{Parts: parts}
	}

	start := time.Now()
	meta, ok := e.Provider.LookupSkill(ctx, name)
	var expansion SkillExpansion
	var err error
	if ok {
		expansion, err = e.Provider.ExpandSkill(ctx, name, args, e.maxBytes())
	} else {
		err = fmt.Errorf("skill %q not found", name)
	}
	if e.Observe != nil {
		e.Observe(ctx, ExpandInfo{
			Skill:        name,
			Path:         meta.Path,
			AllowedTools: append([]string(nil), meta.AllowedTools...),
			Duration:     time.Since(start),
			Truncated:    err == nil && expansion.Truncated,
			Err:          err,
		})
	}
	if err != nil {
		return Expansion{
			Parts: parts,
			Extra: []types.MessagePart{types.TextPart{Text: e.failure(err)}},
			Skill: name,
		}
	}

	modelParts := append([]types.MessagePart(nil), parts...)
	if args == "" {
		modelParts = append(modelParts[:pos], modelParts[pos+1:]...)
	} else {
		modelParts[pos] = types.TextPart{Text: args}
	}
	return Expansion{
		Parts: modelParts,
		Extra: []types.MessagePart{types.TextPart{Text: expansion.Text}},
		Skill: name,
	}
}

func (e *Expander) maxBytes() int {
	if e.MaxBytes > 0 {
		return e.MaxBytes
	}
	return DefaultMaxSkillBytes
}

func (e *Expander) failure(err error) string {
	if e.Failure != nil {
		return e.Failure(err)
	}
	return fmt.Sprintf("（skill command not executed: %v）", err)
}
