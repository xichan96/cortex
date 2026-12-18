package chatstore

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// failingProvider wraps a Provider and injects errors on selected calls. It
// lets the Hybrid error paths be tested without a database.
type failingProvider struct {
	Provider
	addErr   error
	getErr   error
	clearErr error
}

func (p *failingProvider) AddMessage(ctx context.Context, msg Message) error {
	if p.addErr != nil {
		return p.addErr
	}
	return p.Provider.AddMessage(ctx, msg)
}

func (p *failingProvider) GetMessages(ctx context.Context, limit int) ([]Message, error) {
	if p.getErr != nil {
		return nil, p.getErr
	}
	return p.Provider.GetMessages(ctx, limit)
}

func (p *failingProvider) Clear(ctx context.Context) error {
	if p.clearErr != nil {
		return p.clearErr
	}
	return p.Provider.Clear(ctx)
}

// failingSummaryStore advertises SummaryStore and fails on save.
type failingSummaryStore struct {
	Provider
	saveErr error
}

func (p *failingSummaryStore) LoadSummary(context.Context) (string, error) {
	return "", nil
}

func (p *failingSummaryStore) SaveSummary(context.Context, string) error {
	return p.saveErr
}

// failingLoadSummaryStore fails on load and records that it was called.
type failingLoadSummaryStore struct {
	Provider
	loadErr error
}

func (p *failingLoadSummaryStore) LoadSummary(context.Context) (string, error) {
	return "", p.loadErr
}

func (p *failingLoadSummaryStore) SaveSummary(context.Context, string) error { return nil }

// waitIdle polls until cond is true or the deadline expires. Auto-compression
// runs in a goroutine, so tests must wait for it rather than sleep blindly.
func waitIdle(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("condition not met before timeout")
}

func TestInMemoryAddGetClear(t *testing.T) {
	cfg := DefaultConfig()
	cfg.EnableMemoryCompress = false
	p := NewInMemory("s1", cfg).(*InMemory)

	if err := p.AddMessage(context.Background(), Message{Content: "hello"}); err != nil {
		t.Fatalf("AddMessage: %v", err)
	}
	if err := p.AddMessage(context.Background(), Message{Role: "assistant", Content: "world"}); err != nil {
		t.Fatalf("AddMessage: %v", err)
	}
	msgs, err := p.GetMessages(context.Background(), 0)
	if err != nil {
		t.Fatalf("GetMessages: %v", err)
	}
	if len(msgs) != 2 {
		t.Fatalf("messages = %d, want 2", len(msgs))
	}
	if msgs[0].Role != "user" {
		t.Fatalf("empty role should default to user, got %q", msgs[0].Role)
	}
	n, err := p.StoredMessageCount(context.Background())
	if err != nil || n != 2 {
		t.Fatalf("StoredMessageCount = (%d, %v), want (2, nil)", n, err)
	}
	stats := p.GetStats()
	if stats.MessageCount != 2 || stats.TotalTokens <= 0 {
		t.Fatalf("stats = %+v", stats)
	}
	if got, _ := p.GetSummary(context.Background()); got != "" {
		t.Fatalf("summary = %q, want empty", got)
	}

	if err := p.Clear(context.Background()); err != nil {
		t.Fatalf("Clear: %v", err)
	}
	if n, _ := p.StoredMessageCount(context.Background()); n != 0 {
		t.Fatalf("count after Clear = %d", n)
	}
	if got := p.GetStats(); got.MessageCount != 0 || got.TotalTokens != 0 {
		t.Fatalf("stats after Clear = %+v", got)
	}
}

func TestInMemoryCompress(t *testing.T) {
	cfg := DefaultConfig()
	cfg.EnableMemoryCompress = false
	cfg.KeepRecentCount = 2
	p := NewInMemory("s1", cfg).(*InMemory)

	// Below the retention window: no-op.
	if err := p.Compress(context.Background()); err != nil {
		t.Fatalf("Compress(empty): %v", err)
	}
	if err := p.Compress(context.Background()); err != nil {
		t.Fatalf("Compress(below window): %v", err)
	}

	for _, msg := range []Message{
		{Role: "user", Content: "please fix the build"},
		{Role: "assistant", Content: "Using Bash\nmake"},
		{Role: "user", Content: "next: run tests"},
		{Role: "assistant", Content: "done"},
	} {
		if err := p.AddMessage(context.Background(), msg); err != nil {
			t.Fatalf("AddMessage: %v", err)
		}
	}
	if err := p.Compress(context.Background()); err != nil {
		t.Fatalf("Compress: %v", err)
	}
	summary, _ := p.GetSummary(context.Background())
	if summary == "" {
		t.Fatal("expected deterministic summary")
	}
	if !strings.Contains(summary, "<scope>") {
		t.Fatalf("summary = %q", summary)
	}
	if got := p.GetStats(); got.MessageCount != cfg.KeepRecentCount || got.SummaryLength != len(summary) {
		t.Fatalf("stats = %+v", got)
	}

	// A second compression folds the previous summary forward.
	if err := p.Compress(context.Background()); err != nil {
		t.Fatalf("Compress(second): %v", err)
	}
	summary2, _ := p.GetSummary(context.Background())
	if !strings.Contains(summary2, "<previous_summary>") {
		t.Fatalf("second summary should include previous summary: %q", summary2)
	}
}

func TestInMemoryAutoCompress(t *testing.T) {
	cfg := DefaultConfig()
	cfg.EnableMemoryCompress = true
	cfg.MemoryCompressThreshold = 1
	cfg.KeepRecentCount = 1
	p := NewInMemory("s1", cfg).(*InMemory)

	for i := 0; i < 3; i++ {
		if err := p.AddMessage(context.Background(), Message{Role: "user", Content: "message"}); err != nil {
			t.Fatalf("AddMessage: %v", err)
		}
	}
	waitIdle(t, func() bool {
		summary, _ := p.GetSummary(context.Background())
		return !p.comparing.Load() && summary != ""
	})
}

func TestInMemoryConcurrentAdd(t *testing.T) {
	cfg := DefaultConfig()
	cfg.EnableMemoryCompress = false
	p := NewInMemory("s1", cfg).(*InMemory)

	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if err := p.AddMessage(context.Background(), Message{Role: "user", Content: "m"}); err != nil {
				t.Errorf("AddMessage: %v", err)
			}
		}(i)
	}
	wg.Wait()
	if got := p.GetStats().MessageCount; got != 50 {
		t.Fatalf("MessageCount = %d, want 50", got)
	}
}

func TestHybridAddMessageError(t *testing.T) {
	want := errors.New("boom")
	cfg := DefaultConfig()
	h := NewHybrid("s1", &failingProvider{Provider: NewInMemory("s1", cfg), addErr: want}, nil, cfg)
	if err := h.AddMessage(context.Background(), Message{Content: "x"}); !errors.Is(err, want) {
		t.Fatalf("err = %v, want %v", err, want)
	}
}

func TestHybridCompressErrors(t *testing.T) {
	cfg := DefaultConfig()
	cfg.EnableMemoryCompress = false
	cfg.KeepRecentCount = 1
	// 让尾部预算装不下前面的历史，确保 older 非空、Compress 会真正执行 Clear/Save。
	cfg.MaxRecentTailTokens = 5
	msgs := []Message{
		{Role: "user", Content: strings.Repeat("a", 40)},
		{Role: "assistant", Content: strings.Repeat("b", 40)},
		{Role: "user", Content: "c"},
	}

	t.Run("get messages", func(t *testing.T) {
		want := errors.New("get failed")
		base := NewInMemory("s1", cfg)
		h := NewHybrid("s1", &failingProvider{Provider: base, getErr: want}, nil, cfg)
		if err := h.Compress(context.Background()); !errors.Is(err, want) {
			t.Fatalf("err = %v, want %v", err, want)
		}
	})

	t.Run("clear", func(t *testing.T) {
		want := errors.New("clear failed")
		base := NewInMemory("s1", cfg)
		addMsgs(t, base, msgs)
		h := NewHybrid("s1", &failingProvider{Provider: base, clearErr: want}, nil, cfg)
		if err := h.Compress(context.Background()); !errors.Is(err, want) {
			t.Fatalf("err = %v, want %v", err, want)
		}
	})

	t.Run("save summary", func(t *testing.T) {
		want := errors.New("save failed")
		base := NewInMemory("s1", cfg)
		addMsgs(t, base, msgs)
		h := NewHybrid("s1", &failingSummaryStore{Provider: base, saveErr: want}, nil, cfg)
		if err := h.Compress(context.Background()); !errors.Is(err, want) {
			t.Fatalf("err = %v, want %v", err, want)
		}
	})

	t.Run("clear provider", func(t *testing.T) {
		want := errors.New("clear failed")
		h := NewHybrid("s1", &failingProvider{Provider: NewInMemory("s1", cfg), clearErr: want}, nil, cfg)
		if err := h.Clear(context.Background()); !errors.Is(err, want) {
			t.Fatalf("err = %v, want %v", err, want)
		}
	})
}

func TestHybridLoadSummaryErrorIsNonFatal(t *testing.T) {
	cfg := DefaultConfig()
	store := &failingLoadSummaryStore{
		Provider: NewInMemory("s1", cfg),
		loadErr:  errors.New("load failed"),
	}
	h := NewHybrid("s1", store, nil, cfg)
	if got, _ := h.GetSummary(context.Background()); got != "" {
		t.Fatalf("summary = %q, want empty", got)
	}
	if err := h.AddMessage(context.Background(), Message{Content: "x"}); err != nil {
		t.Fatalf("AddMessage: %v", err)
	}
}

func TestHybridAccessorsAndTailToggle(t *testing.T) {
	cfg := DefaultConfig()
	cfg.EnableMemoryCompress = false
	base := NewInMemory("s1", cfg)
	h := NewHybrid("s1", base, nil, cfg)

	if err := h.AddMessage(context.Background(), Message{Content: "hi"}); err != nil {
		t.Fatalf("AddMessage: %v", err)
	}
	if n, err := h.StoredMessageCount(context.Background()); err != nil || n != 1 {
		t.Fatalf("StoredMessageCount = (%d, %v)", n, err)
	}
	if got := h.GetStats(); got.MessageCount == 0 {
		t.Fatalf("stats = %+v", got)
	}
	if h.LastCompactUsedLLM() {
		t.Fatal("no compaction yet: LastCompactUsedLLM must be false")
	}
	h.SetSummaryForTest("focus summary")
	if got, _ := h.CompactSummary(context.Background()); got != "focus summary" {
		t.Fatalf("CompactSummary = %q", got)
	}
	if !h.TailSummaryEnabled() {
		t.Fatal("tail injection should default on")
	}

	// A Hybrid literal with tail injection disabled must return raw messages.
	raw := &Hybrid{provider: base, config: cfg}
	raw.summary = "ignored"
	msgs, err := raw.GetMessages(context.Background(), 0)
	if err != nil {
		t.Fatalf("GetMessages: %v", err)
	}
	if len(msgs) != 1 || strings.HasPrefix(msgs[0].Content, SummaryMarker) {
		t.Fatalf("tail-disabled messages = %+v", msgs)
	}
}

func TestHybridAutoCompress(t *testing.T) {
	cfg := DefaultConfig()
	cfg.EnableMemoryCompress = true
	cfg.MemoryCompressThreshold = 1
	cfg.KeepRecentCount = 1
	// A tiny tail budget keeps the earlier user message in the older split,
	// so the deterministic fallback has input even without an LLM.
	cfg.MaxRecentTailTokens = 1
	base := NewInMemory("s1", cfg)
	h := NewHybrid("s1", base, nil, cfg)

	for i := 0; i < 3; i++ {
		if err := h.AddMessage(context.Background(), Message{Role: "user", Content: "message body"}); err != nil {
			t.Fatalf("AddMessage: %v", err)
		}
	}
	waitIdle(t, func() bool {
		summary, _ := h.GetSummary(context.Background())
		return !h.compressing.Load() && summary != ""
	})
}

func TestHybridClearWithoutSummaryStore(t *testing.T) {
	cfg := DefaultConfig()
	h := NewHybrid("s1", NewInMemory("s1", cfg), nil, cfg)
	h.SetSummaryForTest("old")
	if err := h.Clear(context.Background()); err != nil {
		t.Fatalf("Clear: %v", err)
	}
	if got, _ := h.GetSummary(context.Background()); got != "" {
		t.Fatalf("summary after Clear = %q", got)
	}
}

func TestConversationSummary(t *testing.T) {
	s := NewConversationSummary()
	if got := s.GetMessageCount(); got != 0 {
		t.Fatalf("empty count = %d", got)
	}
	s.AddMessage(Message{Role: "user", Content: "hello"})
	if got := s.GetMessageCount(); got != 1 {
		t.Fatalf("count = %d", got)
	}
	s.SetSummary("sum")
	if got := s.GetSummary(); got != "sum" {
		t.Fatalf("summary = %q", got)
	}
	if s.GetLastUpdated().IsZero() {
		t.Fatal("updatedAt must be set")
	}
}

func TestCompactInstructionsContext(t *testing.T) {
	if got := CompactionInstructionsFromContext(nil); got != "" {
		t.Fatalf("nil ctx = %q", got)
	}
	ctx := WithCompactionInstructions(nil, "  focus  ")
	if got := CompactionInstructionsFromContext(ctx); got != "focus" {
		t.Fatalf("instructions = %q", got)
	}
	if got := SummarySessionFromContext(WithSummarySession(nil, "")); got != "" {
		t.Fatalf("empty session id = %q", got)
	}
	if got := SummarySessionFromContext(WithSummarySession(context.Background(), "s9")); got != "s9" {
		t.Fatalf("session id = %q", got)
	}
}
