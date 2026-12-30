package recall

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/xichan96/cortex/agent/memory"
)

const (
	recallHeader     = "[相关长期记忆]"
	teamRecallHeader = "[团队记忆]"
)

// BuildQuery joins the text parts of a user turn into one search query.
//
// Non-text parts (images, tool output) are the caller's responsibility to
// filter out. Blank parts are dropped, parts are separated by a newline, and
// the result is truncated to maxRunes.
func BuildQuery(texts []string, maxRunes int) string {
	var b strings.Builder
	for _, raw := range texts {
		text := strings.TrimSpace(raw)
		if text == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString(text)
	}
	return truncateRunes(strings.TrimSpace(b.String()), maxRunes)
}

// QueryTerms splits one user turn into substring-search candidates.
//
// Order is priority: the whole query first (exact substring wins), then latin
// words, then Chinese bigrams. The result is capped at memory.MaxCandidateTerms.
// It is a pure function; callers truncate further to their search budget.
//
// Limitation: there is no segmentation or synonym expansion. Chinese recall
// relies on 2-character bigrams, which can introduce noise from adjacent
// function words; the stop/filter list stays conservative so entity words are
// not dropped.
func QueryTerms(query string) []string {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil
	}
	terms := make([]string, 0, memory.MaxCandidateTerms)
	seen := make(map[string]struct{}, memory.MaxCandidateTerms)
	add := func(term string) {
		term = strings.TrimSpace(term)
		if term == "" || len(terms) >= memory.MaxCandidateTerms {
			return
		}
		// Search is case-insensitive, so differently-cased terms are the
		// same lookup.
		key := strings.ToLower(term)
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		terms = append(terms, term)
	}

	add(query)
	addLatinQueryTerms(query, add)
	addChineseQueryBigrams(query, add)
	return terms
}

// addLatinQueryTerms extracts ASCII alphanumeric words (plus in-word -, _, .),
// lowercases them, and drops stop words. Single-character words are skipped.
func addLatinQueryTerms(query string, add func(string)) {
	var b strings.Builder
	flush := func() {
		if b.Len() == 0 {
			return
		}
		// Keep -, _, . inside words (my-service-backup / v1.21.0) but trim
		// sentence punctuation so "deploy." is not searched verbatim.
		word := strings.Trim(b.String(), "-_.")
		b.Reset()
		if len(word) < 2 {
			return
		}
		word = strings.ToLower(word)
		if _, stop := latinStopWords[word]; stop {
			return
		}
		add(word)
	}
	for _, r := range query {
		if isASCIIWordRune(r) {
			b.WriteRune(r)
			continue
		}
		flush()
	}
	flush()
}

func isASCIIWordRune(r rune) bool {
	if r > unicode.MaxASCII {
		return false
	}
	switch {
	case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		return true
	case r == '-', r == '_', r == '.':
		return true
	default:
		return false
	}
}

// addChineseQueryBigrams adds 2-character bigrams from each run of Han
// characters. Within a run it first takes non-overlapping even-position
// bigrams, then odd-position ones. With a tight search budget this keeps
// entity bigrams like "部署" rather than being crowded out by overlapping
// noise such as "说部".
func addChineseQueryBigrams(query string, add func(string)) {
	runes := []rune(query)
	for i := 0; i < len(runes); {
		if !unicode.Is(unicode.Han, runes[i]) {
			i++
			continue
		}
		start := i
		for i < len(runes) && unicode.Is(unicode.Han, runes[i]) {
			i++
		}
		run := runes[start:i]
		if len(run) < 2 {
			continue
		}
		addBigram := func(j int) {
			bigram := string(run[j : j+2])
			if _, stop := chineseStopTerms[bigram]; stop {
				return
			}
			if containsChineseFilterRune(bigram) {
				return
			}
			add(bigram)
		}
		for j := 0; j+1 < len(run); j += 2 {
			addBigram(j)
		}
		for j := 1; j+1 < len(run); j += 2 {
			addBigram(j)
		}
	}
}

func containsChineseFilterRune(s string) bool {
	for _, r := range s {
		if strings.ContainsRune(chineseFilterRunes, r) {
			return true
		}
	}
	return false
}

// latinStopWords is a conservative list of English function words. Words
// that may appear in memory bodies (use, project) are deliberately kept.
var latinStopWords = map[string]struct{}{
	"a": {}, "an": {}, "and": {}, "are": {}, "as": {}, "at": {}, "be": {},
	"been": {}, "being": {}, "but": {}, "by": {}, "can": {}, "could": {},
	"did": {}, "do": {}, "does": {}, "for": {}, "from": {}, "had": {},
	"has": {}, "have": {}, "he": {}, "her": {}, "hers": {}, "him": {},
	"his": {}, "how": {}, "i": {}, "if": {}, "in": {}, "into": {}, "is": {},
	"it": {}, "its": {}, "me": {}, "my": {}, "no": {}, "not": {}, "of": {},
	"on": {}, "or": {}, "our": {}, "ours": {}, "please": {}, "she": {},
	"should": {}, "so": {}, "than": {}, "that": {}, "the": {}, "their": {},
	"theirs": {}, "them": {}, "then": {}, "there": {}, "these": {}, "they": {},
	"this": {}, "those": {}, "to": {}, "us": {}, "was": {}, "we": {},
	"were": {}, "what": {}, "when": {}, "where": {}, "which": {}, "who": {},
	"whom": {}, "whose": {}, "why": {}, "will": {}, "with": {}, "would": {},
	"you": {}, "your": {}, "yours": {},
}

// chineseStopTerms are high-frequency question words, pronouns, and fillers.
var chineseStopTerms = map[string]struct{}{
	"什么": {}, "怎么": {}, "怎样": {}, "如何": {}, "为何": {}, "哪些": {},
	"哪个": {}, "多少": {}, "是否": {}, "可以": {}, "应该": {}, "我们": {},
	"你们": {}, "他们": {}, "她们": {}, "上次": {}, "之前": {}, "一下": {},
	"这个": {}, "那个": {}, "这些": {}, "那些": {}, "还是": {}, "就是": {},
}

// chineseFilterRunes are function words, pronouns, and question markers. A
// bigram containing any of them is dropped so cross-boundary noise ("我上",
// "么检") does not consume a search slot.
const chineseFilterRunes = "的了是我你他她它吗呢吧啊呀嘛么什怎哦嗯"

// truncateRunes truncates by runes, never splitting a multi-byte character.
func truncateRunes(s string, n int) string {
	if n <= 0 || utf8.RuneCountInString(s) <= n {
		return s
	}
	runes := []rune(s)
	return string(runes[:n])
}
