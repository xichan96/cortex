package engine

import (
	"context"

	"github.com/xichan96/cortex/agent/engine/internal/compact"
	"github.com/xichan96/cortex/agent/types"
)

// CompactionOptions carries the prefix-preserving compaction behavior
// (P3.1 · prompt caching Step 4). The engine only reads the fields; the
// summary generator is wired at construction time so agent/engine never
// imports session (review BLOCKER B1).
//
// SummaryGenerator is the P3.4 hook: replace deterministic compaction with an
// LLM summary. The closure is injected by the constructor (session/factory
// passes chatstore.DeterministicCompact). nil means "drop the middle and keep
// head+tail" — the budget-safe fallback (B1).
//
// The Enabled / CacheAnchorTokens switches live on types.AgentConfig (REC-4c:
// fields go through config, the function goes through injection); the engine
// gates the three-phase path on config.CompactionPrefix and reads the anchor
// budget from config.CacheAnchorTokens.
type CompactionOptions struct {
	SummaryGenerator func(existingSummary string, mid []types.Message) string

	// LLMSummaryGenerator is the optional LLM-backed counterpart. When set the
	// three-phase trim prefers it over SummaryGenerator: it receives the turn
	// context and the middle that is about to be replaced. A non-nil error or a
	// blank result degrades to SummaryGenerator, so the strict budget and
	// message-shape contract never depends on the model succeeding.
	//
	// It is injected by the host (session/factory wraps chatstore.LLMSummaryAdapter)
	// so agent/engine still never imports session. The engine caches the generated
	// summary together with the history prefix it covers: repeated
	// prepareMessages calls reuse it while the uncovered tail still fits, which
	// keeps the prompt-cache prefix stable and bounds LLM cost to one call per
	// "middle outgrew the tail budget" event.
	LLMSummaryGenerator func(ctx context.Context, existingSummary string, mid []types.Message) (string, error)
}

// compactionSummaryCache is the per-engine summary cache. The implementation
// lives in internal/compact; the alias keeps the engine field unexported.
type compactionSummaryCache = compact.SummaryCache

// Trim/compaction constants re-exported for tests and engine callers.
const (
	maxKeptImages           = compact.MaxKeptImages
	omittedImagePlaceholder = compact.OmittedImagePlaceholder
)

// toCompactOptions narrows the public options to the internal package's form.
func toCompactOptions(opts *CompactionOptions) *compact.Options {
	if opts == nil {
		return nil
	}
	return &compact.Options{
		SummaryGenerator:    opts.SummaryGenerator,
		LLMSummaryGenerator: opts.LLMSummaryGenerator,
	}
}

// trimHistoryToTokenBudget keeps today's behavior (legacy tail-only trim).
func trimHistoryToTokenBudget(history []types.Message, maxBudgetTokens int, config *types.AgentConfig, previousRequests []types.ToolCallData, input types.AgentInput) []types.Message {
	return compact.TrimToTokenBudget(history, maxBudgetTokens, config, previousRequests, input)
}

// trimHistoryToTokenBudgetCompaction is the context-free three-phase trim.
func trimHistoryToTokenBudgetCompaction(history []types.Message, maxBudgetTokens int, config *types.AgentConfig, compaction *CompactionOptions, existingSummary string, previousRequests []types.ToolCallData, input types.AgentInput) ([]types.Message, bool) {
	return compact.TrimToBudgetCompaction(history, maxBudgetTokens, config, toCompactOptions(compaction), existingSummary, previousRequests, input)
}

// trimHistoryToTokenBudgetCompactionCtx is the three-phase trim with the turn
// context and the per-engine summary cache.
func trimHistoryToTokenBudgetCompactionCtx(ctx context.Context, history []types.Message, maxBudgetTokens int, config *types.AgentConfig, compaction *CompactionOptions, existingSummary string, previousRequests []types.ToolCallData, input types.AgentInput, cache *compactionSummaryCache) ([]types.Message, bool) {
	return compact.TrimToBudgetCompactionCtx(ctx, history, maxBudgetTokens, config, toCompactOptions(compaction), existingSummary, previousRequests, input, cache)
}

// summaryMessage builds an assistant-role summary message with the compaction
// marker.
func summaryMessage(content string) types.Message {
	return compact.SummaryMessage(content)
}

// safeTailBoundary moves a slice boundary past leading tool results.
func safeTailBoundary(history []types.Message, start int) int {
	return compact.SafeTailBoundary(history, start)
}

// trimOlderImageParts replaces all but the most recent image parts.
func trimOlderImageParts(messages []types.Message, keep int) []types.Message {
	return compact.TrimOlderImageParts(messages, keep)
}

// msgSumTokens totals RoughTokensForMessage across a message slice.
func msgSumTokens(msgs []types.Message) int {
	return compact.MsgSumTokens(msgs)
}
