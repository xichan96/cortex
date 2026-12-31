package pipeline

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/xichan96/cortex/agent/types"
)

// spillFactor is how far over budget output must be before it is written to
// disk instead of kept (middle-truncated) in the context. Mirrors
// types.TruncateToolResult's heuristic. Hosts override it per pipeline through
// Truncation.SpillThresholdFactor: with the 120KB default budget the plain
// factor of 8 means only 960KB+ results ever reach disk.
const spillFactor = 8

// DirSpillWriter writes oversized output to Dir using the call ID as filename.
// Hosts that need a different layout inject their own SpillWriter instead.
type DirSpillWriter struct {
	Dir string
}

// Spill implements SpillWriter.
func (w DirSpillWriter) Spill(_ context.Context, c *Call, content string) (string, error) {
	if w.Dir == "" {
		return "", errors.New("dir spill writer: empty dir")
	}
	if err := os.MkdirAll(w.Dir, 0o750); err != nil {
		return "", err
	}
	name := spillFileName(c)
	path := filepath.Join(w.Dir, name+".txt")
	if err := os.WriteFile(path, []byte(content), 0o640); err != nil {
		return "", err
	}
	if abs, err := filepath.Abs(path); err == nil {
		return abs, nil
	}
	return path, nil
}

func spillFileName(c *Call) string {
	name := ""
	if c != nil {
		name = sanitizeFileName(c.ID)
		if name == "" {
			name = sanitizeFileName(c.Name)
		}
	}
	if name == "" {
		name = fmt.Sprintf("call_%d", time.Now().UnixNano())
	}
	return name
}

// sanitizeFileName keeps path-safe bytes and caps the length.
func sanitizeFileName(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
		if b.Len() >= 96 {
			break
		}
	}
	return b.String()
}

// sanitize is the single truncation entry point. It applies the per-tool or
// default budget to every text part, spills far-over-budget output through the
// injected writer, and otherwise reuses types.TruncateToolResult (header,
// omission marker, and UTF-8 safety all counted inside the budget).
func (p *Pipeline) sanitize(ctx context.Context, c *Call, r *Result) {
	if r == nil || len(r.Content) == 0 {
		return
	}
	budget := p.trunc.DefaultMaxBytes
	if c != nil && c.Tool != nil {
		if m := c.Tool.Metadata().MaxTruncationLength; m > 0 {
			budget = m
		}
	}
	if budget <= 0 {
		budget = types.MaxTruncationLength
	}

	parts := make([]types.MessagePart, 0, len(r.Content))
	for _, part := range r.Content {
		textPart, ok := part.(types.TextPart)
		if !ok || len(textPart.Text) <= budget {
			parts = append(parts, part)
			continue
		}
		text := textPart.Text
		header := p.outputHeader(c, r, text)

		if p.shouldSpill(c, len(text), budget) {
			if path, err := p.trunc.Spill.Spill(ctx, c, text); err == nil && path != "" {
				header.SavedPath = path
				display := p.spillDisplay(text, header, path, budget)
				parts = append(parts, types.TextPart{Text: display})
				continue
			}
			// Spill failed: fall through to in-context truncation.
		}

		display, _ := types.TruncateToolResult(text, budget, "", header)
		parts = append(parts, types.TextPart{Text: display})
	}
	r.Content = parts
}

// shouldSpill reports whether oversized output should be written to disk.
// A tool listed in SkipTools is never spilled, and a negative threshold
// factor disables spilling entirely.
func (p *Pipeline) shouldSpill(c *Call, length, budget int) bool {
	if p == nil || p.trunc.Spill == nil {
		return false
	}
	factor := p.spillThresholdFactor()
	if factor <= 0 || length <= budget*factor {
		return false
	}
	if c == nil {
		return true
	}
	for _, name := range p.trunc.SkipTools {
		if strings.EqualFold(strings.TrimSpace(name), c.Name) {
			return false
		}
	}
	return true
}

// spillDisplay renders what the model sees for a spilled result. With
// RetainHeadTail the context keeps a head/tail preview of the original output
// plus an omission notice naming the omitted byte count and the file path;
// otherwise only the header and a path hint are kept.
func (p *Pipeline) spillDisplay(text string, header types.OutputHeader, path string, budget int) string {
	if !p.trunc.RetainHeadTail {
		display := types.BuildOutputHeader(header) +
			"\nFull output saved to: " + path + " — use Read/Grep to view.\n"
		if len(display) > budget {
			// The path hint must survive even a tiny budget; TruncateMiddle
			// counts its marker inside the budget.
			display, _ = types.TruncateMiddle(display, budget)
		}
		return display
	}
	hd := types.BuildOutputHeader(header)
	notice := spillNotice(len(text), path)
	if p.trunc.NoticeFormatter != nil {
		notice = p.trunc.NoticeFormatter(len(text), path)
	}
	bodyBudget := budget - len(hd) - len(notice)
	if bodyBudget <= 0 {
		// Not enough room for a preview: keep the header and the notice, which
		// still carries the path so the model can read the full output.
		display := hd + notice
		if len(display) > budget {
			display, _ = types.TruncateMiddle(display, budget)
		}
		return display
	}
	head, tail := splitHeadTail(text, bodyBudget)
	display := hd + head + notice + tail
	if len(display) > budget {
		display, _ = types.TruncateMiddle(display, budget)
	}
	return display
}

// spillNotice is the default omission notice appended between the head and
// tail preview of a spilled tool result.
func spillNotice(originalBytes int, path string) string {
	omitted := originalBytes
	return fmt.Sprintf("\n…[%d bytes omitted; full output saved to: %s — use Read/Grep to view]…\n", omitted, path)
}

// splitHeadTail splits s into a head and a tail whose combined length is at
// most budget bytes, keeping both UTF-8 safe. The head gets the larger share
// (60%) because the start of a tool result usually carries the summary.
func splitHeadTail(s string, budget int) (head, tail string) {
	if budget <= 0 {
		return "", ""
	}
	if len(s) <= budget {
		return s, ""
	}
	headBudget := budget * 3 / 5
	tailBudget := budget - headBudget
	return truncateUTF8Head(s, headBudget), truncateUTF8Tail(s, tailBudget)
}

// truncateUTF8Head returns the longest prefix of s that is at most n bytes and
// does not split a rune.
func truncateUTF8Head(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if n >= len(s) {
		return s
	}
	for n > 0 && n < len(s) && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// truncateUTF8Tail returns the longest suffix of s that is at most n bytes and
// does not split a rune.
func truncateUTF8Tail(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if n >= len(s) {
		return s
	}
	start := len(s) - n
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	return s[start:]
}

// spillThresholdFactor resolves the effective multiplier for the spill
// decision. Zero keeps the historical factor of 8; a negative value disables
// spilling entirely.
func (p *Pipeline) spillThresholdFactor() int {
	switch {
	case p == nil:
		return spillFactor
	case p.trunc.SpillThresholdFactor < 0:
		return 0
	case p.trunc.SpillThresholdFactor == 0:
		return spillFactor
	default:
		return p.trunc.SpillThresholdFactor
	}
}

func (p *Pipeline) outputHeader(c *Call, r *Result, text string) types.OutputHeader {
	if p.trunc.Header != nil {
		h := p.trunc.Header(c, r)
		if h.ChunkID == "" && c != nil {
			h.ChunkID = c.ID
		}
		return h
	}
	h := types.OutputHeader{
		OriginalBytes:  len(text),
		OriginalTokens: types.RoughTokenEstimate(text),
	}
	// Sub-millisecond durations round to "0s" in the rendered header; omit them
	// rather than print a misleading zero.
	if r.Duration >= time.Millisecond {
		h.WallTime = r.Duration
	}
	if c != nil {
		h.ChunkID = c.ID
	}
	if text != "" {
		h.TotalLines = strings.Count(text, "\n") + 1
	}
	return h
}
