// Package context is the facade for per-turn context assembly: it pulls the
// conversation's attached items from the host, renders the preamble, plans
// reference images under a shared budget, expands explicit skill commands and
// validates attachments at attach time.
//
// Host capabilities arrive through narrow interfaces (AttachmentProvider,
// SkillProvider, ExecutionPlaneProvider, InstructionsProvider) and callbacks
// (attachment.PathPolicy, attachment.ReferenceLoader). The package contains
// no product copy, product tools or product storage types.
package context

import (
	"context"
	"strings"

	"github.com/xichan96/cortex/agent/context/attachment"
	"github.com/xichan96/cortex/agent/context/preamble"
	"github.com/xichan96/cortex/agent/types"
)

// Default image limits shared by the user's own message and context
// references for one turn.
const (
	DefaultMaxImages     = 4
	DefaultMaxImageBytes = 8 << 20
)

// AttachmentProvider loads the conversation's currently attached items.
// Returning an error means "no attachments"; a broken session row must not
// fail the turn.
type AttachmentProvider interface {
	ContextAttachments(ctx context.Context, convID string) ([]attachment.Attachment, error)
}

// SkillProvider is the skill lookup/expansion capability.
type SkillProvider = preamble.SkillProvider

// ExecutionPlaneProvider returns the host's live execution-plane note for a
// conversation. An empty string omits the note; hosts in a legacy mode return
// empty so behavior is unchanged.
type ExecutionPlaneProvider interface {
	ExecutionPlaneNote(ctx context.Context, convID string) string
}

// InstructionsProvider returns the host-maintained workspace instructions
// block (for example an AGENTS.md). An empty string omits it.
type InstructionsProvider interface {
	WorkspaceInstructions(ctx context.Context, convID string) string
}

// Options wires the facade to the host.
type Options struct {
	Attachments    AttachmentProvider
	Skills         SkillProvider
	ExecutionPlane ExecutionPlaneProvider
	Instructions   InstructionsProvider

	// Paths supplies filesystem roots, ownership checks and the optional
	// observed-path rule.
	Paths attachment.PathPolicy
	// References validates and loads image references. Nil rejects references.
	References attachment.ReferenceLoader

	// Renderer localizes preamble wording; the zero value is neutral English.
	Renderer preamble.Renderer
	// ReadOptions localizes file-read notes and tunes read limits.
	ReadOptions attachment.ReadOptions
	// ReferenceReasons localizes reference-failure notes.
	ReferenceReasons attachment.ReferenceReasons

	MaxPreambleRunes int
	MaxSkillBytes    int
	MaxImages        int
	MaxImageBytes    int

	// ObserveSkill, when set, receives one record per attempted explicit
	// skill expansion (hosts use it for usage metrics and tool grants).
	ObserveSkill func(ctx context.Context, info preamble.ExpandInfo)
}

// Builder is the assembled facade. It is stateless per conversation and safe
// for concurrent use.
type Builder struct {
	opts     Options
	preamble preamble.Builder
	refs     attachment.ReferencePlanner
	expand   preamble.Expander
	validate attachment.Validator
}

// New assembles a Builder. Nil capabilities are treated as absent: attachments
// load as empty, skills never resolve, execution/instruction notes are empty.
func New(opts Options) *Builder {
	if opts.MaxImages <= 0 {
		opts.MaxImages = DefaultMaxImages
	}
	if opts.MaxImageBytes <= 0 {
		opts.MaxImageBytes = DefaultMaxImageBytes
	}
	return &Builder{
		opts: opts,
		preamble: preamble.Builder{
			Renderer:    opts.Renderer,
			Skills:      opts.Skills,
			ReadOptions: opts.ReadOptions,
		},
		refs: attachment.ReferencePlanner{
			Loader:  opts.References,
			Reasons: opts.ReferenceReasons,
		},
		expand: preamble.Expander{
			Provider: opts.Skills,
			MaxBytes: opts.MaxSkillBytes,
			Observe:  opts.ObserveSkill,
		},
		validate: attachment.Validator{
			Policy: opts.Paths,
			Loader: opts.References,
		},
	}
}

// LoadAttachments returns the conversation's attached items, swallowing load
// errors into an empty list.
func (b *Builder) LoadAttachments(ctx context.Context, convID string) []attachment.Attachment {
	if b == nil || b.opts.Attachments == nil {
		return nil
	}
	items, err := b.opts.Attachments.ContextAttachments(ctx, convID)
	if err != nil {
		return nil
	}
	return items
}

// Preamble renders the per-turn preamble. Prefix sections (workspace
// instructions, then the execution-plane note) lead, followed by the attached
// items. An empty item list returns just the prefix.
//
// Only the model input is affected: callers should keep the protocol message
// as the user's original text.
func (b *Builder) Preamble(
	ctx context.Context,
	convID string,
	items []attachment.Attachment,
	refFailures map[string]string,
) string {
	if b == nil {
		return ""
	}
	var roots []string
	if len(items) > 0 {
		roots = b.opts.Paths.RootsFor(ctx, convID)
	}
	return b.preamble.Build(ctx, preamble.Request{
		Prefix:      b.prefix(ctx, convID),
		Items:       items,
		Roots:       roots,
		RefFailures: refFailures,
		MaxRunes:    b.opts.MaxPreambleRunes,
	})
}

func (b *Builder) prefix(ctx context.Context, convID string) string {
	var out strings.Builder
	if b.opts.Instructions != nil {
		out.WriteString(b.opts.Instructions.WorkspaceInstructions(ctx, convID))
	}
	if b.opts.ExecutionPlane != nil {
		if note := b.opts.ExecutionPlane.ExecutionPlaneNote(ctx, convID); note != "" {
			out.WriteString(note)
			out.WriteString("\n\n")
		}
	}
	return out.String()
}

// ReferenceParts selects and injects reference images under budget, returning
// the model parts and a ref → failure-reason map.
func (b *Builder) ReferenceParts(
	ctx context.Context,
	convID string,
	items []attachment.Attachment,
	budget attachment.ImageBudget,
) ([]types.MessagePart, map[string]string) {
	if b == nil {
		return nil, map[string]string{}
	}
	return b.refs.Parts(ctx, convID, items, budget)
}

// RemainingImageBudget subtracts the sizes of images already in the user's
// message from the turn budget.
func (b *Builder) RemainingImageBudget(userImageSizes []int) attachment.ImageBudget {
	if b == nil {
		return attachment.ImageBudget{}
	}
	return attachment.RemainingImageBudget(userImageSizes, b.opts.MaxImages, b.opts.MaxImageBytes)
}

// ExpandSkillCommand expands a leading `/skill:name args` in the first text
// part. Non-command input is returned unchanged.
func (b *Builder) ExpandSkillCommand(ctx context.Context, parts []types.MessagePart) preamble.Expansion {
	if b == nil {
		return preamble.Expansion{Parts: parts}
	}
	return b.expand.Expand(ctx, parts)
}

// Validate authorizes, normalizes and boundary-checks one attachment before
// it is persisted.
func (b *Builder) Validate(
	ctx context.Context,
	userID, convID string,
	item attachment.Attachment,
) (attachment.Attachment, error) {
	if b == nil {
		return item, attachment.ErrInvalid
	}
	return b.validate.Validate(ctx, userID, convID, item)
}
