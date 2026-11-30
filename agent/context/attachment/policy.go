package attachment

import "context"

// PathPolicy supplies the host's filesystem and ownership rules.
//
//   - Roots returns the directories a file attachment may live in, in
//     preference order (typically the conversation workspace first, then the
//     shared workspace root).
//   - Authorize checks that a user may act on a conversation. Nil means the
//     caller has already checked ownership.
//   - PathAllowed is the optional stricter "is this path attachable" rule —
//     for example, "the conversation must have read or written it" or "it is
//     in this conversation's own upload directory". When nil, Roots-based
//     containment plus existence is used.
type PathPolicy struct {
	Roots       func(ctx context.Context, convID string) []string
	Authorize   func(ctx context.Context, userID, convID string) error
	PathAllowed func(ctx context.Context, convID, ref string) bool
}

// RootsFor returns the configured roots, or nil when unset.
func (p PathPolicy) RootsFor(ctx context.Context, convID string) []string {
	if p.Roots == nil {
		return nil
	}
	return p.Roots(ctx, convID)
}

// CheckAccess runs the ownership callback when one is configured.
func (p PathPolicy) CheckAccess(ctx context.Context, userID, convID string) error {
	if p.Authorize == nil {
		return nil
	}
	return p.Authorize(ctx, userID, convID)
}

// FileAllowed reports whether ref may be attached for convID.
func (p PathPolicy) FileAllowed(ctx context.Context, convID, ref string) bool {
	if p.PathAllowed != nil {
		return p.PathAllowed(ctx, convID, ref)
	}
	roots := p.RootsFor(ctx, convID)
	return PathAllowedInRoots(roots, ref)
}

// Validator applies normalization and host boundaries to one attachment.
type Validator struct {
	Policy PathPolicy
	// Loader validates image references. When nil, references are rejected.
	Loader ReferenceLoader
}

// Validate returns the normalized attachment or an error.
//
// File and reference attachments are checked at attach time so a bad item
// never reaches persistence and only surfaces on the next turn. The loader's
// error is returned unwrapped so the host can translate it into its own error
// code; normalization and path failures use ErrInvalid.
func (v Validator) Validate(
	ctx context.Context,
	userID, convID string,
	item Attachment,
) (Attachment, error) {
	if err := v.Policy.CheckAccess(ctx, userID, convID); err != nil {
		return item, err
	}
	item, ok := Normalize(item)
	if !ok {
		return item, ErrInvalid
	}
	switch item.Kind {
	case KindReference:
		if v.Loader == nil {
			return item, ErrReferenceInvalid
		}
		if _, err := v.Loader(ctx, convID, item.Ref); err != nil {
			return item, err
		}
	case KindFile:
		if !v.Policy.FileAllowed(ctx, convID, item.Ref) {
			return item, ErrInvalid
		}
	}
	return item, nil
}
