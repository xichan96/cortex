package recall

import (
	"strings"
	"unicode/utf8"

	"github.com/xichan96/cortex/agent/memory"
)

// HitCount returns how many items a formatted block actually injected.
//
// Every injected item line starts with "\n- id=", while the omission marker
// does not, so this is more accurate than counting the raw candidates.
func HitCount(block string) int {
	return strings.Count(block, "\n- id=")
}

func formatRecallBlock(items []memory.Item, cfg memory.RecallConfig) string {
	return formatBlock(recallHeader, items, cfg)
}

func formatTeamRecallBlock(items []memory.Item, cfg memory.RecallConfig) string {
	return formatBlock(teamRecallHeader, items, cfg)
}

// formatBlock renders "header + one line per item + blank line".
//
// Each line carries id and category so the model's "[memory:<id>]" citation
// matches the management view. Bodies are compacted to one line and limited
// in length so a single multi-line item cannot blow up the block.
func formatBlock(header string, items []memory.Item, cfg memory.RecallConfig) string {
	var b strings.Builder
	seen := make(map[string]struct{}, len(items))
	written := 0
	usedRunes := 0
	for _, item := range items {
		id := strings.TrimSpace(item.ID)
		content := compactMemoryText(item.Value)
		if id == "" || content == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		category := compactMemoryText(item.Key)
		if category == "" {
			category = "default"
		}
		line := "- id=" + id + " category=" + category + "：" +
			truncateRunesEllipsis(content, cfg.ContentRunes) + "\n"
		lineRunes := utf8.RuneCountInString(line)
		// Reserve room for the header and the trailing blank line.
		if usedRunes+lineRunes > cfg.MaxBlockRunes {
			if written == 0 {
				// A single item already exceeds the budget (abnormally long
				// id/category): skip it and try the next one.
				continue
			}
			b.WriteString("- （更多相关记忆已省略）\n")
			break
		}
		b.WriteString(line)
		written++
		usedRunes += lineRunes
	}
	if written == 0 {
		return ""
	}
	return header + "\n" + b.String() + "\n"
}

// compactMemoryText collapses all whitespace runs into single spaces.
func compactMemoryText(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// truncateRunesEllipsis truncates and appends an ellipsis so the model knows
// the body is incomplete.
func truncateRunesEllipsis(s string, n int) string {
	if n <= 0 || utf8.RuneCountInString(s) <= n {
		return s
	}
	return truncateRunes(s, n) + "…"
}
