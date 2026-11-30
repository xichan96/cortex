package memory

import (
	"context"
	"time"
)

// Item is one long-lived memory entry exposed to the recall engine.
//
// The shape is intentionally smaller than any storage record: recall only
// needs identity, category, text, tags, priority, and freshness. Hosts map
// their own rows onto Item before handing them back.
type Item struct {
	// ID uniquely identifies the item within the host store. Recall uses it
	// for de-duplication and for the "[memory:<id>]" citation the model emits.
	ID string
	// Key is the category/label shown next to the item (for example
	// "project"). Empty values are rendered as "default".
	Key string
	// Value is the memory body.
	Value string
	// Tags are optional free-form labels matched during candidate reranking.
	Tags []string
	// Priority is a host-defined 0..10 rank. Values outside the range are
	// clamped by the recall scorer.
	Priority int
	// UpdatedAt is used for recency tie-breaking. It may be zero.
	UpdatedAt time.Time
}

// Provider is the narrow host capability used by memory recall.
//
// Implementations are expected to be safe for concurrent use: recall may
// issue several Search calls for one user turn. All methods must honour ctx
// cancellation promptly so the recall budget cannot be overrun.
type Provider interface {
	// Search returns up to limit items belonging to userID whose text,
	// category, or tags contain query (case-insensitive substring match).
	// An empty query means "list", mirroring typical storage semantics.
	Search(ctx context.Context, userID, query string, limit int) ([]Item, error)

	// List returns up to limit items belonging to userID without filtering.
	// limit <= 0 means no explicit limit.
	List(ctx context.Context, userID string, limit int) ([]Item, error)

	// TeamRecall returns up to limit team-shared items matching query.
	// Team items are read-only for regular users and are not scoped to a
	// single user ID; the host decides how they are stored.
	TeamRecall(ctx context.Context, query string, limit int) ([]Item, error)

	// Instructions returns the user's standing personal instructions.
	// An empty string (with nil error) means the user has none.
	Instructions(ctx context.Context, userID string) (string, error)
}
