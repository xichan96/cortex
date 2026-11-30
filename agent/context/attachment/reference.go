package attachment

import (
	"context"
	"errors"

	"github.com/xichan96/cortex/agent/types"
)

var (
	// ErrInvalid marks an attachment that fails normalization or path rules.
	ErrInvalid = errors.New("agent/context/attachment: invalid attachment")
	// ErrReferenceInvalid marks a reference whose message/part is missing or
	// is not an attachable image. Loaders should return it for all such cases.
	ErrReferenceInvalid = errors.New("agent/context/attachment: reference is not an attachable image")
	// ErrReferenceTooLarge marks an image data URL above the per-image limit.
	ErrReferenceTooLarge = errors.New("agent/context/attachment: reference image exceeds size limit")
)

// Image is the resolved payload of one reference. Size is the length of the
// original data URL, because the byte budget is charged in transport units.
type Image struct {
	Data     []byte
	MIMEType string
	Size     int
}

// ReferenceLoader resolves `messageID#partIdx` to an image. The host owns
// storage and visibility rules (for example, only chat-origin rows are
// attachable); the mechanism only maps errors and enforces the budget.
type ReferenceLoader func(ctx context.Context, convID, ref string) (Image, error)

// ReferenceReasons localizes the failure notes embedded in the preamble. Zero
// values fall back to neutral English.
type ReferenceReasons struct {
	ReadFailed string
	TooLarge   string
	OverBudget string
	Invalid    string
}

func (r ReferenceReasons) withDefaults() ReferenceReasons {
	if r.ReadFailed == "" {
		r.ReadFailed = "the reference cannot be read"
	}
	if r.TooLarge == "" {
		r.TooLarge = "the image exceeds the per-image size limit"
	}
	if r.OverBudget == "" {
		r.OverBudget = "exceeds this turn's image budget"
	}
	if r.Invalid == "" {
		r.Invalid = "the reference is no longer valid"
	}
	return r
}

// ReferencePlanner turns attached references into model image parts.
type ReferencePlanner struct {
	Loader ReferenceLoader
	// Reasons localizes failure notes; empty fields use defaults.
	Reasons ReferenceReasons
	// Label renders the short tag placed before each image so the model can
	// tell which reference an image belongs to. Nil uses a neutral default.
	Label func(title string) string
}

// Parts selects references newest-first, stopping when the shared image
// budget is exhausted, then restores connection order in the output.
//
// The returned map records every reference that was not injected (ref →
// reason); references absent from the map were attached successfully.
func (p *ReferencePlanner) Parts(
	ctx context.Context,
	convID string,
	items []Attachment,
	budget ImageBudget,
) ([]types.MessagePart, map[string]string) {
	reasons := p.reasons()
	failures := make(map[string]string)
	if p == nil || p.Loader == nil {
		for _, item := range items {
			if item.Kind == KindReference {
				failures[item.Ref] = reasons.ReadFailed
			}
		}
		return nil, failures
	}

	type picked struct {
		item Attachment
		part types.MessagePart
	}
	var picks []picked
	for i := len(items) - 1; i >= 0; i-- {
		item := items[i]
		if item.Kind != KindReference {
			continue
		}
		if budget.Empty() {
			failures[item.Ref] = reasons.OverBudget
			continue
		}
		image, err := p.Loader(ctx, convID, item.Ref)
		if err != nil {
			if errors.Is(err, ErrReferenceTooLarge) {
				failures[item.Ref] = reasons.TooLarge
			} else {
				failures[item.Ref] = reasons.Invalid
			}
			continue
		}
		next, ok := budget.Take(image.Size)
		if !ok {
			failures[item.Ref] = reasons.OverBudget
			continue
		}
		budget = next
		picks = append(picks, picked{
			item: item,
			part: types.ImageDataPart{Data: image.Data, MIMEType: image.MIMEType},
		})
	}

	out := make([]types.MessagePart, 0, len(picks)*2)
	for i := len(picks) - 1; i >= 0; i-- {
		label := FirstNonEmpty(picks[i].item.Title, picks[i].item.Ref)
		out = append(out, types.TextPart{Text: p.label(label)})
		out = append(out, picks[i].part)
	}
	return out, failures
}

func (p *ReferencePlanner) reasons() ReferenceReasons {
	if p == nil {
		return ReferenceReasons{}.withDefaults()
	}
	return p.Reasons.withDefaults()
}

func (p *ReferencePlanner) label(title string) string {
	if p != nil && p.Label != nil {
		return p.Label(title)
	}
	return "\n【Reference image: " + title + "】\n"
}
