package compact

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/xichan96/cortex/agent/types"
)

func TestTrimHistoryTailOnlyForCompactionDropsOldImages(t *testing.T) {
	imgs := make([]types.MessagePart, 6)
	for i := range imgs {
		imgs[i] = types.ImageDataPart{Data: []byte{byte(i)}, MIMEType: "image/png"}
	}
	history := []types.Message{{Role: "user", Parts: imgs}}

	overBudget := MsgSumTokens(history) - 1
	out := trimHistoryTailOnlyForCompaction(history, overBudget)
	if len(out) != 1 || len(out[0].Parts) != 6 {
		t.Fatalf("unexpected shape: %d messages, %d parts", len(out), len(out[0].Parts))
	}
	// The trim keeps the last message even when it overflows, and the oldest
	// images beyond MaxKeptImages become placeholders.
	if _, ok := out[0].Parts[0].(types.TextPart); !ok {
		t.Fatalf("oldest image not replaced: %#v", out[0].Parts[0])
	}
	if _, ok := out[0].Parts[len(out[0].Parts)-1].(types.ImageDataPart); !ok {
		t.Fatalf("newest image must survive: %#v", out[0].Parts[len(out[0].Parts)-1])
	}

	// Within budget: no image placeholder rewrite at all.
	within := trimHistoryTailOnlyForCompaction(history, MsgSumTokens(history))
	for i, p := range within[0].Parts {
		if _, ok := p.(types.ImageDataPart); !ok {
			t.Fatalf("within-budget trim rewrote part %d: %#v", i, p)
		}
	}
}

func TestSafeTailBoundary_AllToolTail(t *testing.T) {
	history := []types.Message{
		{Role: "user", Content: "start"},
		{Role: "tool"},
		{Role: "tool"},
	}
	if got := SafeTailBoundary(history, 1); got != 0 {
		t.Fatalf("SafeTailBoundary = %d, want the preceding non-tool message (0)", got)
	}

	allTools := []types.Message{{Role: "tool"}, {Role: "tool"}}
	if got := SafeTailBoundary(allTools, 1); got != len(allTools)-1 {
		t.Fatalf("all-tool history = %d, want %d", got, len(allTools)-1)
	}
}

// llmFixture builds a history and the arguments that make the LLM phase
// summarize a genuine middle.
func llmFixture() (history []types.Message, anchorIdx, headTokens, rem int) {
	history = msgs(40)
	anchorIdx = 1
	headTokens = types.RoughTokensForMessage(history[0])
	rem = 120
	return
}

func TestTrimHistoryPhaseLLM_GeneratesAndCaches(t *testing.T) {
	history, anchorIdx, headTokens, rem := llmFixture()

	var calls int
	var sawExisting string
	comp := &Options{LLMSummaryGenerator: func(_ context.Context, existing string, mid []types.Message) (string, error) {
		calls++
		sawExisting = existing
		if len(mid) == 0 {
			t.Error("generator received an empty middle")
		}
		return "llm-summary", nil
	}}
	var cache SummaryCache

	out, ok := trimHistoryPhaseLLM(context.Background(), history, anchorIdx, headTokens, rem, comp, "", &cache)
	if !ok {
		t.Fatal("expected the LLM phase to produce output")
	}
	if calls != 1 || sawExisting != "" {
		t.Fatalf("calls = %d, existing = %q; want 1 and empty", calls, sawExisting)
	}
	if !hasMarker(out[1]) || !strings.Contains(out[1].Content, "llm-summary") {
		t.Fatalf("summary message missing or wrong: %#v", out[1])
	}
	if got := MsgSumTokens(out); got > rem {
		t.Fatalf("output over budget: %d > %d", got, rem)
	}

	// Second call with an unchanged history/prompt reuses the cache verbatim.
	out2, ok2 := trimHistoryPhaseLLM(context.Background(), history, anchorIdx, headTokens, rem, comp, "", &cache)
	if !ok2 || calls != 1 {
		t.Fatalf("cache reuse failed: ok=%v calls=%d", ok2, calls)
	}
	if len(out2) != len(out) || out2[1].Content != out[1].Content {
		t.Fatal("cached output differs from the first call")
	}

	// A changed existing summary invalidates the cache and triggers a fresh call.
	if _, ok3 := trimHistoryPhaseLLM(context.Background(), history, anchorIdx, headTokens, rem, comp, "changed", &cache); !ok3 {
		t.Fatal("expected output with a changed existing summary")
	}
	if calls != 2 || sawExisting != "changed" {
		t.Fatalf("calls = %d, existing = %q; want 2 and changed", calls, sawExisting)
	}
}

func TestTrimHistoryPhaseLLM_Fallbacks(t *testing.T) {
	history, anchorIdx, headTokens, rem := llmFixture()

	failing := &Options{LLMSummaryGenerator: func(context.Context, string, []types.Message) (string, error) {
		return "", errors.New("model down")
	}}
	if _, ok := trimHistoryPhaseLLM(context.Background(), history, anchorIdx, headTokens, rem, failing, "", nil); ok {
		t.Fatal("generator error must report ok=false")
	}

	blank := &Options{LLMSummaryGenerator: func(context.Context, string, []types.Message) (string, error) {
		return "   ", nil
	}}
	if _, ok := trimHistoryPhaseLLM(context.Background(), history, anchorIdx, headTokens, rem, blank, "", nil); ok {
		t.Fatal("blank summary must report ok=false")
	}

	// Tail budget at or below the minimum: the LLM path is not attempted.
	tiny := &Options{LLMSummaryGenerator: func(context.Context, string, []types.Message) (string, error) {
		t.Fatal("generator must not run with a tiny budget")
		return "", nil
	}}
	if _, ok := trimHistoryPhaseLLM(context.Background(), history, anchorIdx, headTokens, headTokens+compactionMinTailTokens, tiny, "", nil); ok {
		t.Fatal("tiny budget must report ok=false")
	}

	// A cached summary covering the whole window that does not fit the
	// reserved slot degrades to the deterministic path.
	var cache SummaryCache
	cache.store("", history, len(history), strings.Repeat("x", 5000))
	if _, ok := trimHistoryPhaseLLM(context.Background(), history, anchorIdx, headTokens, rem, tiny, "", &cache); ok {
		t.Fatal("oversized cached summary must report ok=false")
	}
}

func TestTrimHistoryPhaseLLM_CoverageTooSmall(t *testing.T) {
	// Two short messages with a budget too small for any middle after the
	// head anchor: coverage collapses onto the anchor.
	history := []types.Message{
		{Role: "user", Content: "aaaa"},
		{Role: "assistant", Content: "bbbb"},
		{Role: "user", Content: "cccc"},
	}
	headTokens := types.RoughTokensForMessage(history[0])
	rem := headTokens + 3 // available=3 > min, reserve=1, coverage budget=2
	comp := &Options{LLMSummaryGenerator: func(context.Context, string, []types.Message) (string, error) {
		t.Fatal("generator must not run when coverage is empty")
		return "", nil
	}}
	if _, ok := trimHistoryPhaseLLM(context.Background(), history, 1, headTokens, rem, comp, "", nil); ok {
		t.Fatal("empty coverage must report ok=false")
	}
}

func TestLLMPhaseOutput_RejectsUnsafeTail(t *testing.T) {
	history := msgs(10)
	head := history[:1]

	// coveredEnd before the tail start would drop unsummarized messages.
	coveredEnd := 2
	rem := MsgSumTokens(history) // tail scan keeps everything -> tailStart=len(head)
	if out, ok := llmPhaseOutput(head, history, coveredEnd, rem, MsgSumTokens(head), "s"); ok {
		t.Fatalf("unsafe tail accepted: %d messages", len(out))
	}

	// Summary alone exceeds the budget.
	if _, ok := llmPhaseOutput(head, history, len(history), 1, 0, strings.Repeat("x", 5000)); ok {
		t.Fatal("oversized summary must report ok=false")
	}
}

func TestTrimToBudgetCompactionCtx_LLM(t *testing.T) {
	cfg := types.NewAgentConfig()
	cfg.SystemMessage = "system"
	cfg.MaxBudgetTokens = 120
	cfg.CacheAnchorTokens = 30
	history := msgs(40)

	var cache SummaryCache
	comp := &Options{LLMSummaryGenerator: func(context.Context, string, []types.Message) (string, error) {
		return "llm ctx", nil
	}}
	out, folded := TrimToBudgetCompactionCtx(context.Background(), history, cfg.MaxBudgetTokens, cfg, comp, "", nil, types.NewAgentInput("input"), &cache)
	if !folded {
		t.Fatal("expected the LLM middle summary to be folded")
	}
	found := false
	for _, m := range out {
		if hasMarker(m) && strings.Contains(m.Content, "llm ctx") {
			found = true
		}
	}
	if !found {
		t.Fatalf("LLM summary message missing: %#v", out)
	}
	if got := MsgSumTokens(out); got > cfg.MaxBudgetTokens {
		t.Fatalf("output over budget: %d > %d", got, cfg.MaxBudgetTokens)
	}
}
