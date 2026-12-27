package chatstore

import (
	"context"
	"strings"
	"testing"
)

// A model-generated summary that invents a project/path absent from the source
// conversation must be rejected so callers fall back to DeterministicCompact.
func TestLLMSummaryAdapter_RejectsUngroundedSummary(t *testing.T) {
	llm := &mockChatLLM{resp: "## Goal\n优化 /root/test2/main.py 的 config.py"}
	a := NewLLMSummaryAdapter(llm)

	out, err := a.GenerateSummary(context.Background(), []Message{
		{Role: "user", Content: "帮我看看 majortom 的 PR"},
	})
	if err == nil {
		t.Fatalf("expected grounding error, got summary %q", out)
	}
	if out != "" {
		t.Fatalf("rejected summary must be empty, got %q", out)
	}
}

func TestLLMSummaryAdapter_AcceptsGroundedSummary(t *testing.T) {
	llm := &mockChatLLM{resp: "## Goal\n检查 `package.json` 与 `/work/proj/main.go`"}
	a := NewLLMSummaryAdapter(llm)

	out, err := a.GenerateSummary(context.Background(), []Message{
		{Role: "user", Content: "检查 /work/proj/main.go 和 package.json"},
	})
	if err != nil {
		t.Fatalf("grounded summary rejected: %v", err)
	}
	if !strings.Contains(out, "package.json") {
		t.Fatalf("unexpected summary %q", out)
	}
}

func TestHybrid_Compress_RejectsHallucinatedSummary(t *testing.T) {
	cfg := DefaultConfig()
	cfg.EnableMemoryCompress = false
	cfg.KeepRecentCount = 2
	cfg.MaxRecentTailTokens = 5
	base := NewInMemory("s1", cfg)
	chat := &mockChatLLM{resp: "## Goal\n优化 /root/test2/main.py 的分层方案"}
	h := NewHybrid("s1", base, NewLLMSummaryAdapter(chat), cfg)

	addMsgs(t, h, []Message{
		{Role: "user", Content: strings.Repeat("x", 2000)},
		{Role: "assistant", Content: "a1"},
		{Role: "user", Content: "u2"},
		{Role: "assistant", Content: "a2"},
	})

	if err := h.Compress(context.Background()); err != nil {
		t.Fatalf("Compress: %v", err)
	}
	got, _ := h.GetSummary(context.Background())
	if got == "" {
		t.Fatal("expected deterministic fallback summary")
	}
	if strings.Contains(got, "test2") {
		t.Fatalf("hallucinated summary leaked into store: %q", got)
	}
}

func TestHybrid_SummaryInjectionBackgroundNotice(t *testing.T) {
	cfg := DefaultConfig()
	base := NewInMemory("s1", cfg)
	h := NewHybrid("s1", base, nil, cfg)
	h.SetSummaryForTest("旧任务摘要")
	addMsgs(t, h, []Message{{Role: "user", Content: "当前问题"}})

	msgs, err := h.GetMessages(context.Background(), 0)
	if err != nil {
		t.Fatalf("GetMessages: %v", err)
	}
	last := msgs[len(msgs)-1]
	if !strings.HasPrefix(last.Content, SummaryMarker) {
		t.Fatalf("expected SummaryMarker prefix, got %q", last.Content)
	}
	if !strings.Contains(last.Content, SummaryBackgroundNotice) {
		t.Fatalf("summary injection missing background notice: %q", last.Content)
	}
}

func TestHybrid_ClearSummary(t *testing.T) {
	cfg := DefaultConfig()
	cfg.EnableMemoryCompress = false
	cfg.KeepRecentCount = 2
	cfg.MaxRecentTailTokens = 5
	base := NewInMemory("s1", cfg)
	h := NewHybrid("s1", base, nil, cfg)
	addMsgs(t, h, []Message{
		{Role: "user", Content: strings.Repeat("x", 2000)},
		{Role: "assistant", Content: "a1"},
		{Role: "user", Content: "u2"},
		{Role: "assistant", Content: "a2"},
	})
	if err := h.Compress(context.Background()); err != nil {
		t.Fatalf("Compress: %v", err)
	}
	if got, _ := h.GetSummary(context.Background()); got == "" {
		t.Fatal("expected summary after Compress")
	}
	if err := h.ClearSummary(context.Background()); err != nil {
		t.Fatalf("ClearSummary: %v", err)
	}
	if got, _ := h.GetSummary(context.Background()); got != "" {
		t.Fatalf("summary should be cleared, got %q", got)
	}
	msgs, err := base.GetMessages(context.Background(), 0)
	if err != nil {
		t.Fatalf("GetMessages: %v", err)
	}
	if len(msgs) == 0 {
		t.Fatal("ClearSummary must keep stored messages")
	}
}
