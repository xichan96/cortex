package recall

import (
	"math"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/xichan96/cortex/agent/memory"
)

// Rerank weights for candidates from the multi-term path.
//
// Term coverage is the primary signal. CJK bigrams outrank latin words
// because latin entity words (token, deploy) appear in many unrelated items,
// while a bigram like "部署" is more discriminative. The whole value
// containing the query is a strong signal; Key/Tags matches add a little;
// priority and recency only break near-ties.
const (
	scoreCJKTerm    = 2.0
	scoreLatinTerm  = 1.5
	scoreWholeValue = 5.0
	scoreKeyTag     = 1.0
	scorePriority   = 1.0
	scoreRecency    = 0.5
	recencyWindow   = 30 * 24 * time.Hour
	recencyDay      = 24 * time.Hour
)

// mergedRecallItem accumulates one candidate's features across term searches.
type mergedRecallItem struct {
	item       memory.Item
	termHits   int     // number of candidate terms that returned it
	cjkHits    int     // termHits that were CJK bigrams
	latinHits  int     // termHits that were latin words
	keyTagHits int     // terms that matched Key or Tags directly
	firstSeen  int     // index in first-seen order
	score      float64 // recallItemScore result
}

// sortRanked orders by score, then term coverage, then first-seen order.
// The final tie-break keeps results deterministic even though candidates are
// merged through a map.
func sortRanked(ranked []*mergedRecallItem) {
	sort.SliceStable(ranked, func(i, j int) bool {
		if ranked[i].score != ranked[j].score {
			return ranked[i].score > ranked[j].score
		}
		if ranked[i].termHits != ranked[j].termHits {
			return ranked[i].termHits > ranked[j].termHits
		}
		return ranked[i].firstSeen < ranked[j].firstSeen
	})
}

// recallItemScore returns the rerank score for one candidate.
func recallItemScore(entry *mergedRecallItem, queryLower string, newest time.Time) float64 {
	score := scoreCJKTerm*float64(entry.cjkHits) +
		scoreLatinTerm*float64(entry.latinHits)
	if queryLower != "" && strings.Contains(strings.ToLower(entry.item.Value), queryLower) {
		score += scoreWholeValue
	}
	score += scoreKeyTag * float64(entry.keyTagHits)
	priority := float64(entry.item.Priority) / 10
	if priority < 0 {
		priority = 0
	} else if priority > 1 {
		priority = 1
	}
	score += scorePriority * priority
	if !newest.IsZero() && !entry.item.UpdatedAt.IsZero() {
		age := newest.Sub(entry.item.UpdatedAt)
		if age < 0 {
			age = 0
		}
		// Whole days only: items written the same day rank as equally fresh
		// instead of being ordered by second-level write timestamps.
		ageDays := float64(age / recencyDay)
		halfLifeDays := float64(recencyWindow / recencyDay)
		score += scoreRecency * math.Pow(0.5, ageDays/halfLifeDays)
	}
	return score
}

// termMatchesKeyOrTags reports whether term is a case-insensitive substring
// of the item's Key or any Tag.
func termMatchesKeyOrTags(item memory.Item, term string) bool {
	term = strings.ToLower(strings.TrimSpace(term))
	if term == "" {
		return false
	}
	if strings.Contains(strings.ToLower(item.Key), term) {
		return true
	}
	for _, tag := range item.Tags {
		if strings.Contains(strings.ToLower(tag), term) {
			return true
		}
	}
	return false
}

// termHasHanRune reports whether term contains a Han character.
func termHasHanRune(term string) bool {
	for _, r := range term {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}
