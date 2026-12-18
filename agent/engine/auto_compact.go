package engine

import (
	"context"
	"log/slog"
	"strings"

	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/pkg/logger"
)

// maybeAutoCompactMessages compacts the in-flight prompt messages between tool
// iterations when automatic context compaction is enabled and the estimated
// prompt tokens reach AutoCompactTriggerTokens. Leading system messages are
// preserved verbatim; the remaining conversation is trimmed back to
// MaxBudgetTokens (head cache anchor + summary + recent tail).
//
// The middleware pipeline never persists this local compaction: the caller's
// messages slice is replaced for subsequent LLM calls in the same turn, while
// the durable history is handled by the normal turn-end memory flow.
func (ae *AgentEngine) maybeAutoCompactMessages(ctx context.Context, messages []types.Message, iteration int) []types.Message {
	cfg := ae.getConfig()
	if cfg == nil || !cfg.AutoCompact {
		return messages
	}
	trigger := cfg.AutoCompactTriggerTokens
	if trigger <= 0 {
		trigger = cfg.MaxBudgetTokens
	}
	if trigger <= 0 {
		return messages
	}
	total := msgSumTokens(messages)
	if total < trigger {
		return messages
	}
	target := cfg.MaxBudgetTokens
	if target <= 0 || target >= trigger {
		target = trigger * 3 / 4
	}
	if target < 1024 {
		target = 1024
	}
	system, history := splitLeadingSystemMessages(messages)
	if len(history) <= 1 {
		return messages
	}
	systemTokens := msgSumTokens(system)
	histBudget := target - systemTokens
	if histBudget <= 0 {
		return messages
	}
	// The system messages are already split out, so estimate the history
	// budget without counting the system prompt a second time.
	cfgCopy := *cfg
	cfgCopy.SystemMessage = ""
	cfgCopy.SystemPromptProvider = nil
	cfgCopy.SystemPromptProviderWithSession = nil

	beforeCount := len(history)
	var trimmed []types.Message
	if cfg.CompactionPrefix {
		trimmed, _ = trimHistoryToTokenBudgetCompactionCtx(ctx, history, histBudget, &cfgCopy, ae.getCompactionOptions(), "", nil, types.AgentInput{}, &ae.compactionCache)
	} else {
		trimmed = trimHistoryToTokenBudget(history, histBudget, &cfgCopy, nil, types.AgentInput{})
	}
	if len(trimmed) == 0 {
		return messages
	}
	out := make([]types.Message, 0, len(system)+len(trimmed))
	out = append(out, system...)
	out = append(out, trimmed...)
	after := msgSumTokens(out)
	if after >= total {
		return messages
	}
	summaryLen := 0
	for _, m := range trimmed {
		if m.Role == "assistant" && strings.HasPrefix(m.Content, "[CONVERSATION COMPACTED") {
			summaryLen = len(m.Content)
		}
	}
	logger.Info("[auto-compact] mid-turn context compacted",
		slog.Int("iteration", iteration),
		slog.Int("before_tokens", total),
		slog.Int("after_tokens", after),
		slog.Int("trigger_tokens", trigger),
		slog.Int("target_tokens", target),
		slog.Int("before_messages", beforeCount),
		slog.Int("after_messages", len(trimmed)),
		slog.Int("summary_len", summaryLen))
	if obs := ae.getCompactionObserver(); obs != nil {
		compacted := beforeCount - len(trimmed)
		if compacted < 0 {
			compacted = 0
		}
		obs("auto_compact", CompactResult{
			Compacted:  compacted,
			Kept:       len(trimmed),
			SummaryLen: summaryLen,
			UsedLLM:    summaryLen > 0,
		})
	}
	return out
}

// splitLeadingSystemMessages separates the leading system prompt messages from
// the conversation so trim helpers (which add the configured system prompt
// themselves) do not double count or move the summary before the first user
// message.
func splitLeadingSystemMessages(messages []types.Message) (system, rest []types.Message) {
	i := 0
	for i < len(messages) && strings.EqualFold(messages[i].Role, "system") {
		i++
	}
	return messages[:i], messages[i:]
}

// valueOverrideContext takes cancellation/deadline from the embedded context
// and context values from the override context. It lets background work that
// outlives a turn (e.g. memory compression) keep the engine's lifecycle
// cancellation while still seeing the turn's request-scoped values such as the
// session id used by host memory providers.
type valueOverrideContext struct {
	context.Context
	values context.Context
}

func (c valueOverrideContext) Value(key any) any {
	if c.values != nil {
		if v := c.values.Value(key); v != nil {
			return v
		}
	}
	return c.Context.Value(key)
}

func contextWithValuesFrom(base, values context.Context) context.Context {
	if values == nil {
		return base
	}
	return valueOverrideContext{Context: base, values: values}
}

// getCompactionObserver returns the configured observer (nil when unset).
func (ae *AgentEngine) getCompactionObserver() func(reason string, result CompactResult) {
	ae.mu.RLock()
	defer ae.mu.RUnlock()
	return ae.compactionObserver
}
