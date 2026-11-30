package sessionruntime

import "time"

// Tracked is one live session visible to the watchdog.
type Tracked interface {
	// RuntimeKey is the host's registry key (user conversation or task key).
	RuntimeKey() string
	// RuntimeState is the session's round state.
	RuntimeState() *State
}

// Stale is a round that has been idle longer than the threshold.
type Stale struct {
	Item           Tracked
	Key            string
	Round          Round
	Idle           time.Duration
	MessageID      string
	MessageSeq     int64
	ConversationID string
}

// Locked is a session whose mapper lock could not be acquired for two
// consecutive watchdog passes (the event pump is likely wedged).
type Locked struct {
	Item Tracked
	Key  string
}

// Collect scans live sessions for:
//
//   - keepIDs: message ids of rounds that are still active (the orphan-row
//     sweeper must not touch them);
//   - stale: rounds idle longer than limit;
//   - locked: sessions whose mapper lock was unavailable two passes in a row.
//
// Lock order is mapper.mu → state.mu: it takes the state pointer first and
// releases state.mu before calling Round.TryIdleFor.
func Collect(items []Tracked, now time.Time, limit time.Duration) (keepIDs []string, stale []Stale, locked []Locked) {
	for _, item := range items {
		if item == nil {
			continue
		}
		st := item.RuntimeState()
		if st == nil {
			continue
		}
		round, ok := st.TryCurrent()
		if !ok {
			// The pump holds the round-state lock (usually for a millisecond);
			// only two consecutive passes mean it is wedged.
			if st.NoteLockStrike() >= 2 {
				locked = append(locked, Locked{Item: item, Key: item.RuntimeKey()})
			}
			continue
		}
		if round == nil {
			st.ResetLockStrikes()
			continue
		}
		idle, idleOK := round.TryIdleFor(now)
		msgID, seq := st.RoundMessage()
		if msgID == "" && idleOK {
			// Old rounds may not have gone through onRoundStart; the lock is
			// available, so ask the mapper directly.
			msgID = round.MessageID()
		}
		if msgID != "" {
			keepIDs = append(keepIDs, msgID)
		}
		if !idleOK {
			// The pump holds mapper.mu (DB write/broadcast); short holds are
			// normal, two consecutive passes are not.
			if st.NoteLockStrike() >= 2 {
				locked = append(locked, Locked{Item: item, Key: item.RuntimeKey()})
			}
			continue
		}
		st.ResetLockStrikes()
		if idle > limit {
			stale = append(stale, Stale{
				Item: item, Key: item.RuntimeKey(), Round: round,
				Idle: idle, MessageID: msgID, MessageSeq: seq,
			})
		}
	}
	return keepIDs, stale, locked
}
