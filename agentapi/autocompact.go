package agentapi

import (
	"context"
	"sync"
	"time"

	cortextypes "github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/dino/session"
)

// DefaultAutoCompactThresholdTokens is the token threshold used when the host
// leaves ThresholdTokens unset. It leaves room for the system prompt, tool
// schemas and the incoming turn on common 128K–200K windows.
const DefaultAutoCompactThresholdTokens = 100000

// DefaultAutoCompactCooldown is the minimum gap between two real compaction
// attempts for one conversation.
const DefaultAutoCompactCooldown = 5 * time.Minute

// AutoCompactConfig controls per-turn context compaction. A host that does not
// set Enabled keeps the historical behavior (no automatic compaction).
type AutoCompactConfig struct {
	Enabled         bool
	ThresholdTokens int
	// Cooldown only applies after a compaction was actually attempted; checks
	// below the threshold stay cheap and do not delay the next large turn.
	Cooldown time.Duration
	// ContextWindow returns the model window for a conversation. 0 means
	// unknown; the threshold is then used as-is. When known, the effective
	// threshold is capped at 90% of the window so small-window models do not
	// overflow before the fixed threshold is reached.
	ContextWindow func(convID string) int
}

// AutoCompactSession is what AutoCompactor needs from a session. The concrete
// dino *session.Session implements it.
type AutoCompactSession interface {
	Context() context.Context
	GetMemory() cortextypes.MemoryProvider
	Compact(ctx context.Context) (*session.CompactResult, error)
	NotifyCompaction(reason string, result session.CompactResult)
}

// AutoCompactOutcome describes one check. Result is non-nil only when a
// compaction was attempted.
type AutoCompactOutcome struct {
	TokensBefore int
	Threshold    int
	Attempted    bool
	Result       *session.CompactResult
}

type autoCompactState struct {
	checking    bool
	lastAttempt time.Time
}

// AutoCompactor is the host-independent part of token-threshold auto
// compaction: threshold resolution, per-conversation claim/cooldown, history
// estimation and the compaction event. Persistence and model lookup stay in
// the host (via AutoCompactSession / ContextWindow).
type AutoCompactor struct {
	cfg AutoCompactConfig

	mu     sync.Mutex
	states map[string]*autoCompactState
}

// NewAutoCompactor returns a compactor, or nil when disabled.
func NewAutoCompactor(cfg AutoCompactConfig) *AutoCompactor {
	if !cfg.Enabled {
		return nil
	}
	if cfg.ThresholdTokens <= 0 {
		cfg.ThresholdTokens = DefaultAutoCompactThresholdTokens
	}
	if cfg.Cooldown <= 0 {
		cfg.Cooldown = DefaultAutoCompactCooldown
	}
	return &AutoCompactor{cfg: cfg, states: make(map[string]*autoCompactState)}
}

// Threshold returns the effective threshold for a conversation.
func (a *AutoCompactor) Threshold(convID string) int {
	if a == nil {
		return 0
	}
	threshold := a.cfg.ThresholdTokens
	if a.cfg.ContextWindow != nil {
		if window := a.cfg.ContextWindow(convID); window > 0 {
			if cap := window * 9 / 10; cap > 0 && threshold > cap {
				threshold = cap
			}
		}
	}
	return threshold
}

// CompactIfNeeded estimates the history and compacts it when the effective
// threshold is reached. Calls for the same conversation are serialized and a
// real attempt sets the cooldown. Errors are returned to the caller but never
// abort the turn: automatic compaction is an enhancement.
func (a *AutoCompactor) CompactIfNeeded(convID string, sess AutoCompactSession) (AutoCompactOutcome, error) {
	var out AutoCompactOutcome
	if a == nil || sess == nil {
		return out, nil
	}
	out.Threshold = a.Threshold(convID)
	if !a.claim(convID) {
		return out, nil
	}
	attempted := false
	defer func() { a.finish(convID, attempted) }()

	tokens, ok := HistoryTokens(sess)
	if !ok {
		return out, nil
	}
	out.TokensBefore = tokens
	if tokens < out.Threshold {
		return out, nil
	}

	attempted = true
	out.Attempted = true
	// Always use the session context: a shared memory provider routes history
	// by the session id carried in it, not by the request context.
	result, err := sess.Compact(sess.Context())
	if err != nil {
		return out, err
	}
	out.Result = result
	if result != nil && (result.Compacted > 0 || result.SummaryLen > 0) {
		sess.NotifyCompaction("auto", *result)
	}
	return out, nil
}

func (a *AutoCompactor) claim(convID string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	st := a.states[convID]
	if st == nil {
		st = &autoCompactState{}
		a.states[convID] = st
	}
	if st.checking {
		return false
	}
	if a.cfg.Cooldown > 0 && !st.lastAttempt.IsZero() && time.Since(st.lastAttempt) < a.cfg.Cooldown {
		return false
	}
	st.checking = true
	return true
}

func (a *AutoCompactor) finish(convID string, attempted bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if st := a.states[convID]; st != nil {
		st.checking = false
		if attempted {
			st.lastAttempt = time.Now()
		}
	}
}

// HistoryTokens estimates the token count of the history the model will see.
// It uses the memory provider (not the raw message table) so a compacted
// summary is counted the same way as a normal history replay. Context window
// errors are treated as "unknown" and skip compaction for this turn.
func HistoryTokens(sess AutoCompactSession) (int, bool) {
	if sess == nil {
		return 0, false
	}
	mem := sess.GetMemory()
	if mem == nil {
		return 0, false
	}
	history, err := mem.GetChatHistory(sess.Context())
	if err != nil {
		return 0, false
	}
	total := 0
	for _, msg := range history {
		total += cortextypes.RoughTokensForMessage(msg)
	}
	return total, true
}

// EstimateHistoryTokens is the pure token-count part of HistoryTokens, useful
// for hosts and tests.
func EstimateHistoryTokens(history []cortextypes.Message) int {
	total := 0
	for _, msg := range history {
		total += cortextypes.RoughTokensForMessage(msg)
	}
	return total
}
