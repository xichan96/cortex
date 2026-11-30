package fork

import "context"

// Store is the narrow persistence surface Fork needs. Hosts implement it over
// their own conversation tables; this package never imports host models.
//
// Contract notes:
//
//   - GetProtocolRows returns only OriginChat rows, ordered by Seq ascending.
//   - GetMemoryRows returns only OriginMemory rows, in write order (Seq
//     ascending). Message IDs must be stable, unique, and monotonically
//     ordered within a session across both origins; the anchor boundary
//     compares a memory row's ID with a protocol row's ID. Fixed-width
//     snowflake/UUIDv7-style IDs satisfy this.
//   - CreateSession persists a new session and returns its ID, which Fork also
//     writes back to Session.ID.
//   - AppendProtocol / AppendMemory assign a fresh ID and a Seq in that
//     origin's range, set Message.Origin, and return the assigned Seq. IDs must
//     keep increasing within the branch just like the source rows, because the
//     next fork of this branch uses the same ordering assumption. Seq ranges
//     for protocol and memory rows must not overlap (hosts may use disjoint
//     bases), and soft-deleted rows should keep consuming Seq.
//   - SoftDelete removes the branch session and all of its rows. Fork uses it
//     as best-effort cleanup after a partial failure.
//   - SetLastRead advances the branch read position. Its error is ignored by
//     Fork: a missing unread marker must not fail the fork itself.
type Store interface {
	GetSession(ctx context.Context, ownerID, sessionID string) (*Session, error)
	GetProtocolRows(ctx context.Context, sessionID string) ([]Message, error)
	GetMemoryRows(ctx context.Context, sessionID string) ([]Message, error)
	CreateSession(ctx context.Context, session *Session) (string, error)
	AppendProtocol(ctx context.Context, sessionID string, msg *Message) (int64, error)
	AppendMemory(ctx context.Context, sessionID string, msg *Message) (int64, error)
	SoftDelete(ctx context.Context, sessionID string) error
	SetLastRead(ctx context.Context, sessionID string, seq int64) error
}
