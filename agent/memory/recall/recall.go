// Package recall turns a user turn into a compact "relevant long-term
// memory" block.
//
// Pipeline:
//
//	whole query -> latin words -> Chinese bigrams
//	     |               |              |
//	     +------ provider substring search (bounded by the recall budget)
//	                    |
//	       merge by ID -> rerank -> format with citation IDs
//
// The whole-string search runs first and short-circuits on a hit: keyword
// queries keep exact substring precision. Natural-language queries miss the
// whole string, so the engine fans out to a few terms, merges candidates by
// ID, and reranks them by term coverage plus secondary signals. Every failure
// (provider error, cancellation, timeout) degrades to an empty block; recall
// is an enhancement and must never fail a turn.
package recall

import (
	"context"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/xichan96/cortex/agent/memory"
)

// Recaller executes the recall pipeline for one host.
type Recaller struct {
	provider memory.Provider
	cfg      memory.RecallConfig
}

// New builds a Recaller. cfg is normalized, so the zero value works.
func New(provider memory.Provider, cfg memory.RecallConfig) *Recaller {
	return &Recaller{provider: provider, cfg: cfg.Normalize()}
}

// Recall returns the formatted memory block for one user turn, or "" when
// there is nothing to inject (short/empty query, no user ID, no hits, or a
// provider error/timeout). The configured timeout is applied here and shared
// by the user and team sections.
func (r *Recaller) Recall(ctx context.Context, userID, query string) string {
	if r == nil || r.provider == nil {
		return ""
	}
	userID = strings.TrimSpace(userID)
	query = strings.TrimSpace(query)
	if userID == "" || utf8.RuneCountInString(query) < r.cfg.MinQueryRunes {
		return ""
	}

	recallCtx, cancel := context.WithTimeout(ctx, r.cfg.Timeout)
	defer cancel()

	block := buildRecallBlock(recallCtx, r.provider, r.cfg, userID, query)
	// Team memory is appended after the user's own items and shares the same
	// budget: if the user section consumed the timeout, this is skipped.
	if team := buildTeamRecallBlock(recallCtx, r.provider, r.cfg, query); team != "" {
		block += team
	}
	return block
}

// buildRecallBlock runs the user-focused pipeline.
func buildRecallBlock(
	ctx context.Context,
	provider memory.Provider,
	cfg memory.RecallConfig,
	userID, query string,
) string {
	userID = strings.TrimSpace(userID)
	query = strings.TrimSpace(query)
	if provider == nil || userID == "" || utf8.RuneCountInString(query) < cfg.MinQueryRunes {
		return ""
	}
	terms := QueryTerms(query)
	if len(terms) == 0 {
		return ""
	}
	if len(terms) > cfg.MaxSearchTerms {
		terms = terms[:cfg.MaxSearchTerms]
	}
	// Already cancelled/timed out: do not issue a single query.
	if ctx.Err() != nil {
		return ""
	}

	// 1. Whole-string short circuit. A keyword query (the whole query is a
	//    substring of an item) keeps the old, most precise semantics.
	wholeItems, wholeErr := provider.Search(ctx, userID, terms[0], cfg.Limit)
	if wholeErr == nil && len(wholeItems) > 0 {
		if len(wholeItems) > cfg.Limit {
			wholeItems = wholeItems[:cfg.Limit]
		}
		if block := formatRecallBlock(wholeItems, cfg); block != "" {
			return block
		}
	}
	// Timed out during the whole-string query: skip the fan-out.
	if ctx.Err() != nil {
		return ""
	}

	// 2. Multi-term recall. The whole string is known to miss (or fail), so
	//    only the remaining candidate terms participate.
	merged := make(map[string]*mergedRecallItem)
	ranked := make([]*mergedRecallItem, 0, cfg.MaxSearchTerms*cfg.Limit)
	nextOrder := 0
	searched := 0
	for _, term := range terms[1:] {
		if ctx.Err() != nil {
			break
		}
		items, err := provider.Search(ctx, userID, term, cfg.Limit)
		if err != nil {
			// A single failing term is skipped; other terms may still hit.
			continue
		}
		searched++
		cjkTerm := termHasHanRune(term)
		for _, item := range items {
			id := strings.TrimSpace(item.ID)
			if id == "" {
				continue
			}
			item.ID = id
			entry := merged[id]
			if entry == nil {
				entry = &mergedRecallItem{item: item, firstSeen: nextOrder}
				nextOrder++
				merged[id] = entry
				ranked = append(ranked, entry)
			}
			entry.termHits++
			if cjkTerm {
				entry.cjkHits++
			} else {
				entry.latinHits++
			}
			if termMatchesKeyOrTags(item, term) {
				entry.keyTagHits++
			}
		}
	}
	if searched == 0 || len(ranked) == 0 {
		return ""
	}

	// Recency is relative to the newest candidate, not to the wall clock, so
	// the same input ranks the same way regardless of when it runs.
	var newest time.Time
	for _, entry := range ranked {
		if entry.item.UpdatedAt.After(newest) {
			newest = entry.item.UpdatedAt
		}
	}
	queryLower := strings.ToLower(query)
	for _, entry := range ranked {
		entry.score = recallItemScore(entry, queryLower, newest)
	}

	sortRanked(ranked)
	if len(ranked) > cfg.Limit {
		ranked = ranked[:cfg.Limit]
	}
	items := make([]memory.Item, 0, len(ranked))
	for _, entry := range ranked {
		items = append(items, entry.item)
	}
	return formatRecallBlock(items, cfg)
}

// buildTeamRecallBlock searches team-shared knowledge and formats it as a
// separate "[团队记忆]" section.
//
// Differences from the user pipeline: no reranking, a smaller item cap, and
// a whole-string hit short-circuits immediately because team libraries are
// normally tiny.
func buildTeamRecallBlock(ctx context.Context, provider memory.Provider, cfg memory.RecallConfig, query string) string {
	query = strings.TrimSpace(query)
	if provider == nil || utf8.RuneCountInString(query) < cfg.MinQueryRunes {
		return ""
	}
	terms := QueryTerms(query)
	if len(terms) == 0 {
		return ""
	}
	if len(terms) > cfg.TeamMaxSearchTerms {
		terms = terms[:cfg.TeamMaxSearchTerms]
	}

	merged := make(map[string]memory.Item, cfg.TeamLimit)
	order := make([]string, 0, cfg.TeamLimit)
	for i, term := range terms {
		if ctx.Err() != nil {
			break
		}
		items, err := provider.TeamRecall(ctx, term, cfg.TeamLimit)
		if err != nil {
			continue
		}
		for _, item := range items {
			id := strings.TrimSpace(item.ID)
			if id == "" {
				continue
			}
			item.ID = id
			if _, ok := merged[id]; !ok {
				order = append(order, id)
			}
			merged[id] = item
		}
		// A whole-query hit is enough; don't spend another LIKE.
		if i == 0 && len(order) > 0 {
			break
		}
	}
	if len(order) == 0 {
		return ""
	}
	if len(order) > cfg.TeamLimit {
		order = order[:cfg.TeamLimit]
	}
	items := make([]memory.Item, 0, len(order))
	for _, id := range order {
		items = append(items, merged[id])
	}
	return formatTeamRecallBlock(items, cfg)
}
