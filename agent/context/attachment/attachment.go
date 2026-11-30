// Package attachment parses and validates context attachments — files,
// skills, research snippets and image references — and turns references into
// model input parts under an explicit image budget.
//
// The package is host-neutral: filesystem roots, ownership checks and the
// "did this conversation actually touch this path" rule all arrive through
// callbacks (see PathPolicy), never through product globals.
package attachment

import (
	"encoding/json"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Kind is the attachment category.
type Kind string

const (
	KindFile      Kind = "file"
	KindSkill     Kind = "skill"
	KindResearch  Kind = "research"
	KindReference Kind = "reference"
)

// Valid reports whether k is a known attachment kind.
func (k Kind) Valid() bool {
	switch k {
	case KindFile, KindSkill, KindResearch, KindReference:
		return true
	default:
		return false
	}
}

// Limits mirror the context-assembly budget. Hosts may tighten them at the
// call site but should not silently exceed them: every value is part of the
// persisted attachment shape and the prompt budget.
const (
	MaxAttachments             = 24
	MaxContentRunes            = 4000
	MaxRefRunes                = 512
	MaxTitleRunes              = 200
	MaxReferenceMessageIDRunes = 64
	MaxReferencePartIdxDigits  = 4
)

// Attachment is one piece of context attached to a conversation.
type Attachment struct {
	Kind    Kind   `json:"kind"`
	Ref     string `json:"ref"`
	Title   string `json:"title,omitempty"`
	Content string `json:"content,omitempty"`
}

// Parse decodes a persisted attachment list. Malformed or empty input yields
// an empty (non-nil) slice: a broken conversation row must not fail a turn.
func Parse(raw string) []Attachment {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return []Attachment{}
	}
	var items []Attachment
	if err := json.Unmarshal([]byte(raw), &items); err != nil || items == nil {
		return []Attachment{}
	}
	return items
}

// Normalize trims and validates one attachment before it is persisted.
//
// Content is host-supplied only for research snippets: files are read from the
// workspace later, references resolve to persisted image parts, and skills are
// loaded from SKILL.md. Clearing the other content fields keeps a client from
// smuggling an arbitrary blob into the conversation row.
func Normalize(item Attachment) (Attachment, bool) {
	item.Kind = Kind(strings.TrimSpace(string(item.Kind)))
	item.Ref = strings.TrimSpace(item.Ref)
	item.Title = strings.TrimSpace(item.Title)
	item.Content = strings.TrimSpace(item.Content)
	if !item.Kind.Valid() || item.Ref == "" {
		return item, false
	}
	if utf8.RuneCountInString(item.Ref) > MaxRefRunes || HasControlRunes(item.Ref) {
		return item, false
	}
	if utf8.RuneCountInString(item.Title) > MaxTitleRunes {
		item.Title = TruncateRunes(item.Title, MaxTitleRunes)
	}

	switch item.Kind {
	case KindReference:
		if _, _, ok := ParseReferenceRef(item.Ref); !ok {
			return item, false
		}
		item.Content = ""
	case KindFile:
		if !ValidPathRef(item.Ref) {
			return item, false
		}
		item.Content = ""
	case KindSkill:
		item.Content = ""
	}

	if utf8.RuneCountInString(item.Content) > MaxContentRunes {
		item.Content = TruncateRunes(item.Content, MaxContentRunes)
	}
	return item, true
}

// ParseReferenceRef parses `messageID#partIdx`.
//
// partIdx is the 0-based index of the message's parts array. Persisted rows
// renumber parts by array position, so using the position (rather than the
// part's own idx field) keeps old rows resolvable even when idx is missing.
func ParseReferenceRef(ref string) (messageID string, partIdx int, ok bool) {
	ref = strings.TrimSpace(ref)
	hash := strings.LastIndexByte(ref, '#')
	if hash <= 0 || hash == len(ref)-1 {
		return "", 0, false
	}
	messageID = ref[:hash]
	idxText := ref[hash+1:]
	if messageID == "" || utf8.RuneCountInString(messageID) > MaxReferenceMessageIDRunes {
		return "", 0, false
	}
	for _, r := range messageID {
		if !(r >= 'a' && r <= 'z') && !(r >= 'A' && r <= 'Z') &&
			!(r >= '0' && r <= '9') && r != '-' && r != '_' {
			return "", 0, false
		}
	}
	if len(idxText) == 0 || len(idxText) > MaxReferencePartIdxDigits {
		return "", 0, false
	}
	for _, r := range idxText {
		if r < '0' || r > '9' {
			return "", 0, false
		}
	}
	partIdx, err := strconv.Atoi(idxText)
	if err != nil || partIdx < 0 {
		return "", 0, false
	}
	return messageID, partIdx, true
}

// ValidPathRef is the filesystem-independent screening for a file attachment.
// It is not a glob: wildcards are neither real files nor predictable to read.
// The real root/allowlist check happens in PathPolicy.
func ValidPathRef(ref string) bool {
	ref = strings.TrimSpace(ref)
	if ref == "" || HasControlRunes(ref) {
		return false
	}
	return !strings.ContainsAny(ref, "*?[{}]")
}

// HasControlRunes reports whether value contains an ASCII control character.
func HasControlRunes(value string) bool {
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

// TruncateRunes cuts s to at most n runes, never splitting a multi-byte
// character. n <= 0 means no truncation.
func TruncateRunes(s string, n int) string {
	if n <= 0 || utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// FirstNonEmpty returns the first value with non-space content.
func FirstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}
