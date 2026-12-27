package engine

import (
	"context"
	"errors"

	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/pkg/logger"
)

// ==================== Configuration Access ====================

// applyMemoryConfigLocked applies config-driven settings to the memory
// provider attached at construction (for example the history window). It is
// called once by the constructor, before the engine is shared.
func (ae *AgentEngine) applyMemoryConfigLocked() {
	if ae.memory == nil || ae.config == nil || ae.config.MaxHistoryMessages <= 0 {
		return
	}
	if provider, ok := ae.memory.(interface{ SetMaxHistoryMessages(int) }); ok {
		provider.SetMaxHistoryMessages(ae.config.MaxHistoryMessages)
	}
}

// GetMemory returns the memory provider installed through Options.Memory.
func (ae *AgentEngine) GetMemory() types.MemoryProvider {
	ae.mu.RLock()
	defer ae.mu.RUnlock()
	return ae.memory
}

// ErrMemoryNotConfigured is returned by CompactMemory when no memory provider
// is attached to the engine.
var ErrMemoryNotConfigured = errors.New("engine: memory provider is not configured")

// compactReporter is the optional capability a memory provider may implement to
// report details CompressMemory's error return cannot express. Providers that do
// not implement it still compact; the result just carries zero values for the
// fields it cannot report.
type compactReporter interface {
	// LastCompactUsedLLM reports whether the newest summary was produced by the
	// LLM (false when the deterministic fallback was used, or nothing has been
	// compressed yet).
	LastCompactUsedLLM() bool
	// CompactSummary returns the summary currently in effect. It exists apart
	// from GetSummary because some adapters suppress GetSummary to control
	// prompt injection.
	CompactSummary(ctx context.Context) (string, error)
}

// Summary returns the compaction summary currently in effect ("" when none).
func (ae *AgentEngine) Summary(ctx context.Context) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ae.mu.RLock()
	mem := ae.memory
	ae.mu.RUnlock()
	if mem == nil {
		return "", nil
	}
	if r, ok := mem.(compactReporter); ok {
		return r.CompactSummary(ctx)
	}
	if r, ok := mem.(interface {
		GetSummary(context.Context) (string, error)
	}); ok {
		return r.GetSummary(ctx)
	}
	return "", nil
}

// ClearSummary drops the compaction summary while keeping the stored messages,
// and resets the engine's per-turn summary cache so it is regenerated rather
// than reused.
func (ae *AgentEngine) ClearSummary(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	ae.mu.RLock()
	mem := ae.memory
	ae.mu.RUnlock()
	if mem == nil {
		return nil
	}
	if c, ok := mem.(interface {
		ClearSummary(context.Context) error
	}); ok {
		if err := c.ClearSummary(ctx); err != nil {
			return err
		}
	}
	ae.compactionCache.Reset()
	return nil
}

// CompactResult describes what one CompactMemory call did.
//
// Counts are best effort: they are read from the provider before and after
// compression. When the provider exposes neither StoredMessageCount nor a
// working GetChatHistory, Kept stays 0 and Compacted cannot be derived.
type CompactResult struct {
	// Compacted is how many messages were folded into the summary
	// (before - after). 0 means either nothing was compacted (message count at
	// or below the retention window) or the counts could not be read.
	Compacted int `json:"compacted"`
	// Kept is the number of messages still stored after compaction. 0 when the
	// provider does not report a count.
	Kept int `json:"kept"`
	// SummaryLen is the length in bytes of the summary in effect after
	// compaction. 0 when the provider exposes no summary.
	SummaryLen int `json:"summary_len"`
	// UsedLLM is true when the provider reports that the newest summary came
	// from the LLM rather than the deterministic fallback. It stays false for
	// providers that cannot report this.
	UsedLLM bool `json:"used_llm"`
}

// CompactMemory compacts the conversation memory on demand (the manual /compact
// entry point). It runs the same provider compression the engine schedules
// automatically and serializes with it on memoryCompressMu, so an in-flight
// automatic compression completes first and the two never run concurrently.
//
// Unlike the automatic path, CompactMemory does not gate on
// EnableMemoryCompress/threshold: the caller asked for it. The provider still
// decides whether there is anything to compact (typically a no-op when the
// stored message count is at or below KeepRecentCount).
func (ae *AgentEngine) CompactMemory(ctx context.Context) (*CompactResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	ae.mu.RLock()
	mem := ae.memory
	llm := ae.model
	config := ae.config
	ae.mu.RUnlock()

	if mem == nil {
		return nil, ErrMemoryNotConfigured
	}

	ae.memoryCompressMu.Lock()
	defer ae.memoryCompressMu.Unlock()

	before, hadBefore := ae.storedMessageCount(ctx, mem)

	if err := mem.CompressMemory(ctx, llm, compressKeepWindow(config)); err != nil {
		return nil, err
	}

	return ae.buildCompactResult(ctx, mem, before, hadBefore), nil
}

// buildCompactResult reads the post-compression counts/summary. before/hadBefore
// come from the pre-compression storedMessageCount.
func (ae *AgentEngine) buildCompactResult(ctx context.Context, mem types.MemoryProvider, before int, hadBefore bool) *CompactResult {
	after, hadAfter := ae.storedMessageCount(ctx, mem)

	result := &CompactResult{}
	if hadAfter {
		result.Kept = after
	}
	if hadBefore && hadAfter && before > after {
		result.Compacted = before - after
	}

	if reporter, ok := mem.(compactReporter); ok {
		result.UsedLLM = reporter.LastCompactUsedLLM()
		if summary, err := reporter.CompactSummary(ctx); err == nil {
			result.SummaryLen = len(summary)
		}
	} else if reader, ok := mem.(interface {
		GetSummary(context.Context) (string, error)
	}); ok {
		if summary, err := reader.GetSummary(ctx); err == nil {
			result.SummaryLen = len(summary)
		}
	}
	return result
}

// storedMessageCount reads the raw stored message count, preferring
// StoredMessageCount over GetChatHistory: the latter may include an injected
// summary message (Hybrid appends one) and would skew the before/after delta.
func (ae *AgentEngine) storedMessageCount(ctx context.Context, mem types.MemoryProvider) (int, bool) {
	if ctr, ok := mem.(interface {
		StoredMessageCount(context.Context) (int, error)
	}); ok {
		if n, err := ctr.StoredMessageCount(ctx); err == nil {
			return n, true
		}
	}
	if history, err := mem.GetChatHistory(ctx); err == nil {
		return len(history), true
	}
	return 0, false
}

// compressKeepWindow is the retention window passed to CompressMemory. It is
// shared by the automatic and manual paths so they cannot drift.
func compressKeepWindow(config *types.AgentConfig) int {
	keepWindow := 50
	if config == nil {
		return keepWindow
	}
	if config.MemoryCompressThreshold > 0 {
		keepWindow = config.MemoryCompressThreshold
	} else if config.MaxHistoryMessages > 0 {
		keepWindow = config.MaxHistoryMessages
	}
	return keepWindow
}

// propagateConfigLocked applies engine-level config to the LLM provider that
// supports it. Must be called with ae.mu held (or before the engine is shared).
//
// R4 (review): session/factory never calls a config setter, so NewAgentEngine
// must call this or the session default path never enables prompt caching.
func (ae *AgentEngine) propagateConfigLocked() {
	// Propagate logger to model if supported
	if provider, ok := ae.model.(interface{ SetLogger(*logger.Logger) }); ok {
		provider.SetLogger(logger.GetLogger())
	}

	// Propagate prompt caching to providers that implement the configurer.
	// We merge only the Enabled flag onto the provider's existing options so
	// sub-field overrides (e.g. session's PromptCachingConfig) are preserved.
	if pc, ok := ae.model.(types.PromptCacheConfigurer); ok {
		opts := pc.PromptCacheOptions()
		opts.Enabled = ae.config != nil && ae.config.PromptCaching
		pc.SetPromptCacheOptions(opts)
	}
}

// GetCompactionOptions returns the current compaction options under the read
// lock (nil when disabled). The Enabled/CacheAnchorTokens switches live on
// types.AgentConfig; the SummaryGenerator lives only here. Exported so the
// constructor (session/factory) and tests can verify the wiring.
func (ae *AgentEngine) GetCompactionOptions() *CompactionOptions {
	ae.mu.RLock()
	defer ae.mu.RUnlock()
	return ae.compaction
}

// getCompactionOptions returns the current compaction options under the read
// lock (internal, unexported).
func (ae *AgentEngine) getCompactionOptions() *CompactionOptions {
	ae.mu.RLock()
	defer ae.mu.RUnlock()
	return ae.compaction
}
