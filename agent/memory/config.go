package memory

import "time"

// Defaults for RecallConfig. They mirror the budgets used by Dojo's recall
// algorithm so hosts can adopt the engine without re-tuning behaviour.
const (
	// DefaultLimit is the maximum number of user items injected per turn.
	DefaultLimit = 5
	// DefaultTeamLimit is the maximum number of team items injected per turn.
	DefaultTeamLimit = 3
	// DefaultMinQueryRunes is the shortest query (in runes) worth searching.
	DefaultMinQueryRunes = 2
	// DefaultMaxQueryRunes caps the query collected from user text.
	DefaultMaxQueryRunes = 1000
	// DefaultContentRunes caps one item's injected body.
	DefaultContentRunes = 280
	// DefaultMaxBlockRunes caps the whole recall block (all sections).
	DefaultMaxBlockRunes = 4000
	// DefaultTimeout is the budget shared by user and team recall.
	DefaultTimeout = 1500 * time.Millisecond
	// DefaultMaxSearchTerms is how many query terms may hit the provider,
	// including the whole query.
	DefaultMaxSearchTerms = 4
	// DefaultTeamMaxSearchTerms is the same cap for team recall.
	DefaultTeamMaxSearchTerms = 2
	// MaxCandidateTerms is the hard cap on terms produced by QueryTerms.
	MaxCandidateTerms = 8
)

// RecallConfig tunes the recall engine and its budget.
//
// The zero value is meaningful: Normalize replaces every non-positive field
// with its default. Use DefaultRecallConfig and override the fields you care
// about.
type RecallConfig struct {
	// Limit is the user-item injection limit.
	Limit int
	// TeamLimit is the team-item injection limit.
	TeamLimit int
	// MinQueryRunes suppresses recall for very short input ("好", "?").
	MinQueryRunes int
	// MaxQueryRunes caps BuildQuery output.
	MaxQueryRunes int
	// ContentRunes caps one formatted item body.
	ContentRunes int
	// MaxBlockRunes caps the formatted recall block.
	MaxBlockRunes int
	// Timeout is the wall-clock budget for one recall attempt. User and team
	// sections share it; once it expires the engine degrades to an empty block.
	Timeout time.Duration
	// MaxSearchTerms caps provider calls, including the whole query.
	MaxSearchTerms int
	// TeamMaxSearchTerms caps provider calls for the team section.
	TeamMaxSearchTerms int
}

// DefaultRecallConfig returns the production defaults.
func DefaultRecallConfig() RecallConfig {
	return RecallConfig{
		Limit:              DefaultLimit,
		TeamLimit:          DefaultTeamLimit,
		MinQueryRunes:      DefaultMinQueryRunes,
		MaxQueryRunes:      DefaultMaxQueryRunes,
		ContentRunes:       DefaultContentRunes,
		MaxBlockRunes:      DefaultMaxBlockRunes,
		Timeout:            DefaultTimeout,
		MaxSearchTerms:     DefaultMaxSearchTerms,
		TeamMaxSearchTerms: DefaultTeamMaxSearchTerms,
	}
}

// Normalize returns a copy with non-positive fields replaced by defaults.
func (c RecallConfig) Normalize() RecallConfig {
	if c.Limit <= 0 {
		c.Limit = DefaultLimit
	}
	if c.TeamLimit <= 0 {
		c.TeamLimit = DefaultTeamLimit
	}
	if c.MinQueryRunes <= 0 {
		c.MinQueryRunes = DefaultMinQueryRunes
	}
	if c.MaxQueryRunes <= 0 {
		c.MaxQueryRunes = DefaultMaxQueryRunes
	}
	if c.ContentRunes <= 0 {
		c.ContentRunes = DefaultContentRunes
	}
	if c.MaxBlockRunes <= 0 {
		c.MaxBlockRunes = DefaultMaxBlockRunes
	}
	if c.Timeout <= 0 {
		c.Timeout = DefaultTimeout
	}
	if c.MaxSearchTerms <= 0 {
		c.MaxSearchTerms = DefaultMaxSearchTerms
	}
	if c.TeamMaxSearchTerms <= 0 {
		c.TeamMaxSearchTerms = DefaultTeamMaxSearchTerms
	}
	return c
}
