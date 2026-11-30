package preamble

import "github.com/xichan96/cortex/agent/types"

// BuildRoundInput orders the model-visible round input as:
//
//	preamble, user parts, extra parts
//
// The preamble must be a TextPart, not AgentInput.Text: when Parts is non-empty
// the engine ignores Text, and user messages always carry at least one text
// part, so a preamble stored in Text would be silently dropped.
//
// emptyText is used only when the combined part list is empty, preserving the
// plain-text fallback path for text-only hosts.
func BuildRoundInput(
	parts []types.MessagePart,
	extra []types.MessagePart,
	preamble, emptyText string,
) types.AgentInput {
	combined := make([]types.MessagePart, 0, len(parts)+len(extra)+1)
	if preamble != "" {
		combined = append(combined, types.TextPart{Text: preamble})
	}
	combined = append(combined, parts...)
	combined = append(combined, extra...)

	input := types.NewAgentInputWithParts(combined)
	if len(combined) == 0 {
		input.Text = emptyText
	}
	return input
}
