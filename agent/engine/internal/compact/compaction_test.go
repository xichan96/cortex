package compact

import (
	"fmt"
	"strings"
	"testing"

	"github.com/xichan96/cortex/agent/types"
)

// testGen is a compact deterministic SummaryGenerator: "summary-of-<first>-
// <last>" so the summary stays small enough to fit tight budgets.
func testGen(existingSummary string, mid []types.Message) string {
	var b strings.Builder
	if existingSummary != "" {
		b.WriteString("[prev] " + existingSummary + " ")
	}
	b.WriteString("summary-of-")
	if len(mid) > 0 {
		b.WriteString(mid[0].Content)
		b.WriteString("-")
		b.WriteString(mid[len(mid)-1].Content)
	}
	return b.String()
}

// msgs builds n alternating user/assistant messages (~6 tokens each).
func msgs(n int) []types.Message {
	out := make([]types.Message, 0, n)
	roles := []string{"user", "assistant"}
	for i := 0; i < n; i++ {
		out = append(out, types.Message{
			Role:    roles[i%2],
			Content: fmt.Sprintf("message number %03d in the conversation", i),
		})
	}
	return out
}

func hasMarker(m types.Message) bool {
	return m.Role == "assistant" && strings.HasPrefix(m.Content, "[CONVERSATION COMPACTED")
}

// TestSummaryMessage_MarkerIdempotent pins the marker contract: interactive
// callers grep for it, and prefixing twice would duplicate it.
func TestSummaryMessage_MarkerIdempotent(t *testing.T) {
	first := SummaryMessage("body")
	if !hasMarker(first) || !strings.Contains(first.Content, "body") {
		t.Fatalf("unexpected summary message: %+v", first)
	}
	second := SummaryMessage(first.Content)
	if strings.Count(second.Content, summaryMarker) != 1 {
		t.Fatalf("marker duplicated: %q", second.Content)
	}
}

// TestTrimToTokenBudget_KeepsRecentTail covers the legacy path used when
// CompactionPrefix is off: system/input/previous requests count against the
// budget, and at least the last message survives even when it alone overflows.
func TestTrimToTokenBudget_KeepsRecentTail(t *testing.T) {
	cfg := types.NewAgentConfig()
	cfg.SystemMessage = "system"
	cfg.MaxBudgetTokens = 100
	history := msgs(30)

	budget := cfg.MaxBudgetTokens
	out := TrimToTokenBudget(history, budget, cfg, nil, types.NewAgentInput("input"))
	if len(out) == 0 || len(out) >= len(history) {
		t.Fatalf("expected a strict tail trim, got %d/%d messages", len(out), len(history))
	}
	for i := range out {
		if out[i].Content != history[len(history)-len(out)+i].Content {
			t.Fatalf("tail is not a verbatim suffix at %d", i)
		}
	}

	tiny := TrimToTokenBudget(history, 1, cfg, nil, types.NewAgentInput("input"))
	if len(tiny) != 1 || tiny[0].Content != history[len(history)-1].Content {
		t.Fatalf("over-budget degenerate must keep exactly the last message, got %v", tiny)
	}
}

// TestTrimToBudgetCompaction_InsertsSummary verifies the three-phase path
// through its public entry point: a deterministic generator replaces a middle,
// reports folded=true, and the summary message carries the marker.
func TestTrimToBudgetCompaction_InsertsSummary(t *testing.T) {
	cfg := types.NewAgentConfig()
	cfg.SystemMessage = "system"
	cfg.MaxBudgetTokens = 120
	cfg.CacheAnchorTokens = 30
	history := msgs(30)

	out, folded := TrimToBudgetCompaction(history, cfg.MaxBudgetTokens, cfg, &Options{SummaryGenerator: testGen}, "", nil, types.NewAgentInput("input"))
	if !folded {
		t.Fatalf("expected a folded summary, got %d messages", len(out))
	}
	found := false
	for _, m := range out {
		if hasMarker(m) {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("no summary message in %v", out)
	}
	if got := MsgSumTokens(out); got > cfg.MaxBudgetTokens {
		t.Fatalf("output over budget: %d > %d", got, cfg.MaxBudgetTokens)
	}

	// Without a generator the algorithm must still return a valid head+tail
	// result rather than dropping the middle silently.
	plain, foldedPlain := TrimToBudgetCompaction(history, cfg.MaxBudgetTokens, cfg, nil, "", nil, types.NewAgentInput("input"))
	if foldedPlain {
		t.Fatal("no generator must not report a folded summary")
	}
	if len(plain) == 0 {
		t.Fatal("fallback dropped all messages")
	}
}

// TestSummaryCache_InvalidatesOnChange locks the cache keys: a covered prefix
// is reused, a changed existing summary or a rewritten prefix invalidates it.
func TestSummaryCache_InvalidatesOnChange(t *testing.T) {
	history := msgs(10)
	var cache SummaryCache
	cache.store("existing", history, 5, "summary")

	if s, end, ok := cache.lookup(history, "existing"); !ok || s != "summary" || end != 5 {
		t.Fatalf("expected cache hit, got (%q,%d,%v)", s, end, ok)
	}
	if _, _, ok := cache.lookup(history, "changed"); ok {
		t.Fatal("changed existing summary must invalidate the cache")
	}
	rewritten := append([]types.Message{}, history...)
	rewritten[2].Content = "rewritten"
	if _, _, ok := cache.lookup(rewritten, "existing"); ok {
		t.Fatal("changed covered prefix must invalidate the cache")
	}
	// Range guards: coveredEnd past the history or non-positive never hits.
	if _, _, ok := cache.lookup(history[:4], "existing"); ok {
		t.Fatal("coveredEnd beyond history must not hit")
	}
	var empty SummaryCache
	empty.store("existing", history, 0, "summary")
	if _, _, ok := empty.lookup(history, "existing"); ok {
		t.Fatal("zero coveredEnd must not be stored")
	}
}

// TestSafeTailBoundary_SkipsToolResults ensures trim boundaries never start a
// kept tail with an orphan tool message.
func TestSafeTailBoundary_SkipsToolResults(t *testing.T) {
	history := []types.Message{
		{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "c1"}}},
		{Role: "tool", ToolCallID: "c1"},
		{Role: "user", Content: "next"},
	}
	if got := SafeTailBoundary(history, 1); got != 2 {
		t.Fatalf("SafeTailBoundary = %d, want 2", got)
	}
	allTools := []types.Message{{Role: "tool"}, {Role: "tool"}}
	if got := SafeTailBoundary(allTools, 0); got != 0 {
		t.Fatalf("start<=0 must be preserved, got %d", got)
	}
}

// TestTrimOlderImageParts_Placeholders checks the exported helper: only the
// newest keep images survive, placeholders preserve part count/order.
func TestTrimOlderImageParts_Placeholders(t *testing.T) {
	history := []types.Message{
		{Role: "user", Parts: []types.MessagePart{
			types.TextPart{Text: "a"},
			types.ImageDataPart{Data: []byte("img-0"), MIMEType: "image/png"},
			types.ImageDataPart{Data: []byte("img-1"), MIMEType: "image/png"},
		}},
	}
	out := TrimOlderImageParts(history, 1)
	if len(out[0].Parts) != 3 {
		t.Fatalf("part count changed: %d", len(out[0].Parts))
	}
	if tp, ok := out[0].Parts[1].(types.TextPart); !ok || tp.Text != OmittedImagePlaceholder {
		t.Fatalf("oldest image not replaced: %#v", out[0].Parts[1])
	}
	if _, ok := out[0].Parts[2].(types.ImageDataPart); !ok {
		t.Fatalf("newest image must survive: %#v", out[0].Parts[2])
	}
	// Idempotent.
	again := TrimOlderImageParts(out, 1)
	if len(again[0].Parts) != 3 {
		t.Fatalf("second call changed part count: %d", len(again[0].Parts))
	}
}
