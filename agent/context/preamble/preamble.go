package preamble

import (
	"context"
	"strings"
	"unicode/utf8"

	"github.com/xichan96/cortex/agent/context/attachment"
)

// DefaultMaxRunes caps the preamble. File contents are already capped
// individually; this guards the sum of many attachments.
const DefaultMaxRunes = 12000

// Builder renders the attached-context section. It holds no per-conversation
// state and is safe for concurrent use.
type Builder struct {
	Renderer Renderer
	// Skills supplies the existence check for the skill item note. Nil makes
	// every skill item render as unavailable.
	Skills      SkillProvider
	ReadOptions attachment.ReadOptions
}

// Request is one preamble assembly.
type Request struct {
	// Prefix is host-owned leading text: workspace instructions followed by
	// the execution-plane note. It is emitted verbatim before the attachments.
	Prefix string
	Items  []attachment.Attachment
	Roots  []string
	// RefFailures maps a reference ref to why its image was not attached.
	RefFailures map[string]string
	// MaxRunes overrides DefaultMaxRunes when positive.
	MaxRunes int
}

// Build renders the preamble. An empty item list returns Prefix unchanged so
// callers can skip the section entirely.
func (b *Builder) Build(ctx context.Context, req Request) string {
	render := Renderer{}
	if b != nil {
		render = b.Renderer
	}
	render = render.withDefaults()
	maxRunes := req.MaxRunes
	if maxRunes <= 0 {
		maxRunes = DefaultMaxRunes
	}

	var out strings.Builder
	out.WriteString(req.Prefix)
	if len(req.Items) == 0 {
		return out.String()
	}

	out.WriteString(render.Header)
	for _, item := range req.Items {
		// Rune-count the builder output exactly as the stream is assembled;
		// once over budget, stop and say so.
		if utf8.RuneCountInString(out.String()) > maxRunes {
			out.WriteString(render.Truncated)
			break
		}
		switch item.Kind {
		case attachment.KindFile:
			out.WriteString(render.FileHeading(item.Ref))
			content := attachment.ReadPathWith(b.readOptions(), req.Roots, item.Ref)
			if content == "" {
				out.WriteString(render.FileUnavailable)
			} else {
				out.WriteString(content)
				out.WriteString("\n")
			}
		case attachment.KindSkill:
			name := attachment.FirstNonEmpty(item.Title, item.Ref)
			out.WriteString(render.SkillHeading(name))
			if b != nil && b.Skills != nil {
				if _, ok := b.Skills.LookupSkill(ctx, name); ok {
					out.WriteString(render.SkillAvailable)
					continue
				}
			}
			out.WriteString(render.SkillUnavailable)
		case attachment.KindResearch:
			out.WriteString(render.ResearchHeading(attachment.FirstNonEmpty(item.Title, item.Ref)))
			if item.Content != "" {
				out.WriteString(item.Content)
				out.WriteString("\n")
			}
		case attachment.KindReference:
			out.WriteString(render.ReferenceHeading(attachment.FirstNonEmpty(item.Title, item.Ref)))
			if reason := req.RefFailures[item.Ref]; reason != "" {
				out.WriteString(render.ReferenceFailed(reason))
			} else {
				out.WriteString(render.ReferenceAttached)
			}
		}
	}
	out.WriteString(render.Footer)
	return out.String()
}

func (b *Builder) readOptions() attachment.ReadOptions {
	if b == nil {
		return attachment.ReadOptions{}
	}
	return b.ReadOptions
}
