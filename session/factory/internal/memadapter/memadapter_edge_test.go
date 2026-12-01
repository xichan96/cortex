package memadapter

import (
	"context"
	"errors"
	"testing"

	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/session/chatstore"
)

// errProvider lets each chatstore.Provider method fail on demand.
type errProvider struct {
	*fakeProvider
	addErr      error
	getErr      error
	summaryErr  error
	compressErr error
	clearErr    error
	countErr    error
}

func (p *errProvider) AddMessage(ctx context.Context, msg chatstore.Message) error {
	if p.addErr != nil {
		return p.addErr
	}
	return p.fakeProvider.AddMessage(ctx, msg)
}

func (p *errProvider) GetMessages(ctx context.Context, limit int) ([]chatstore.Message, error) {
	if p.getErr != nil {
		return nil, p.getErr
	}
	return p.fakeProvider.GetMessages(ctx, limit)
}

func (p *errProvider) GetSummary(ctx context.Context) (string, error) {
	if p.summaryErr != nil {
		return "", p.summaryErr
	}
	return p.fakeProvider.GetSummary(ctx)
}

func (p *errProvider) Compress(ctx context.Context) error {
	if p.compressErr != nil {
		return p.compressErr
	}
	return p.fakeProvider.Compress(ctx)
}

func (p *errProvider) Clear(ctx context.Context) error {
	if p.clearErr != nil {
		return p.clearErr
	}
	return p.fakeProvider.Clear(ctx)
}

func (p *errProvider) StoredMessageCount(ctx context.Context) (int, error) {
	if p.countErr != nil {
		return 0, p.countErr
	}
	return p.fakeProvider.StoredMessageCount(ctx)
}

func TestChatstorePathPropagatesProviderErrors(t *testing.T) {
	ctx := context.Background()
	sentinel := errors.New("backend down")
	p := &errProvider{
		fakeProvider: &fakeProvider{},
		addErr:       sentinel,
		getErr:       sentinel,
		summaryErr:   sentinel,
		compressErr:  sentinel,
		clearErr:     sentinel,
		countErr:     sentinel,
	}
	adapter := New(p)

	if err := adapter.SaveContext(ctx, map[string]interface{}{"input": "hi"}, nil); !errors.Is(err, sentinel) {
		t.Errorf("SaveContext error = %v, want sentinel", err)
	}
	if _, err := adapter.GetChatHistory(ctx); !errors.Is(err, sentinel) {
		t.Errorf("GetChatHistory error = %v, want sentinel", err)
	}
	if _, err := adapter.GetSummary(ctx); !errors.Is(err, sentinel) {
		t.Errorf("GetSummary error = %v, want sentinel", err)
	}
	if _, err := adapter.CompactSummary(ctx); !errors.Is(err, sentinel) {
		t.Errorf("CompactSummary error = %v, want sentinel", err)
	}
	if _, err := adapter.StoredMessageCount(ctx); !errors.Is(err, sentinel) {
		t.Errorf("StoredMessageCount error = %v, want sentinel", err)
	}
	if err := adapter.CompressMemory(ctx, nil, 0); !errors.Is(err, sentinel) {
		t.Errorf("CompressMemory error = %v, want sentinel", err)
	}
	if err := adapter.Clear(ctx); !errors.Is(err, sentinel) {
		t.Errorf("Clear error = %v, want sentinel", err)
	}
	if err := adapter.ReplayMessages(ctx, []types.Message{{Role: "user", Content: "x"}}); !errors.Is(err, sentinel) {
		t.Errorf("ReplayMessages clear error = %v, want sentinel", err)
	}
}

func TestChatstoreReplayStopsOnAddError(t *testing.T) {
	sentinel := errors.New("write failed")
	p := &errProvider{
		fakeProvider: &fakeProvider{},
		addErr:       sentinel,
	}
	adapter := New(p)

	err := adapter.ReplayMessages(context.Background(), []types.Message{{Role: "user", Content: "x"}})
	if !errors.Is(err, sentinel) {
		t.Fatalf("ReplayMessages error = %v, want add error", err)
	}
	if p.clears != 1 {
		t.Fatalf("Clear calls = %d, want 1", p.clears)
	}
}

// minimalDirect implements types.MemoryProvider without the optional
// AddMessage/StoredMessageCount/MemoryReplay extensions.
type minimalDirect struct {
	history []types.Message
	clears  int
}

func (d *minimalDirect) LoadMemoryVariables(context.Context) (map[string]interface{}, error) {
	return map[string]interface{}{}, nil
}
func (d *minimalDirect) SaveContext(context.Context, map[string]interface{}, map[string]interface{}) error {
	return nil
}
func (d *minimalDirect) Clear(context.Context) error {
	d.clears++
	d.history = nil
	return nil
}
func (d *minimalDirect) GetChatHistory(context.Context) ([]types.Message, error) {
	return append([]types.Message(nil), d.history...), nil
}
func (d *minimalDirect) CompressMemory(context.Context, types.LLMProvider, int) error {
	return nil
}

func TestDirectPathWithoutOptionalExtensions(t *testing.T) {
	ctx := context.Background()
	direct := &minimalDirect{history: []types.Message{{Role: "user", Content: "a"}, {Role: "assistant", Content: "b"}}}
	adapter := NewDirect(direct)

	// StoredMessageCount falls back to the history length.
	if count, err := adapter.StoredMessageCount(ctx); err != nil || count != 2 {
		t.Fatalf("StoredMessageCount = %d, %v; want 2", count, err)
	}

	// addMessage reports the missing AddMessage extension.
	if err := adapter.SaveContext(ctx, map[string]interface{}{"input": "hi"}, nil); err == nil {
		t.Fatal("SaveContext must fail when the direct provider lacks AddMessage")
	}

	// ReplayMessages falls back to Clear + AddMessage, which also fails.
	err := adapter.ReplayMessages(ctx, []types.Message{{Role: "user", Content: "x"}})
	if err == nil {
		t.Fatal("ReplayMessages must fail when the direct provider lacks AddMessage")
	}
	if direct.clears != 1 {
		t.Fatalf("Clear calls = %d, want 1", direct.clears)
	}

	// The adapter never exposes memory variables, regardless of the backend.
	if vars, err := adapter.LoadMemoryVariables(ctx); err != nil || vars != nil {
		t.Fatalf("LoadMemoryVariables = %v, %v; want nil, nil", vars, err)
	}

	// A direct provider without a count method propagates history errors.
	closed := &fakeDirect{closed: true}
	if _, err := NewDirect(closed).StoredMessageCount(ctx); err == nil {
		t.Fatal("StoredMessageCount must surface the history error")
	}
}

// directWithAdd supports AddMessage but not MemoryReplay, exercising the
// Clear + ordered-append replay fallback.
type directWithAdd struct {
	minimalDirect
	added []types.Message
}

func (d *directWithAdd) AddMessage(_ context.Context, msg types.Message) error {
	d.added = append(d.added, msg)
	return nil
}

func TestDirectReplayFallbackAppendsMessages(t *testing.T) {
	direct := &directWithAdd{minimalDirect: minimalDirect{history: []types.Message{{Role: "user", Content: "stale"}}}}
	adapter := NewDirect(direct)

	replay := []types.Message{
		{Role: "user", Content: "r1"},
		{Role: "assistant", Content: "r2"},
	}
	if err := adapter.ReplayMessages(context.Background(), replay); err != nil {
		t.Fatalf("ReplayMessages: %v", err)
	}
	if direct.clears != 1 {
		t.Fatalf("Clear calls = %d, want 1", direct.clears)
	}
	if len(direct.added) != 2 || direct.added[0].Content != "r1" || direct.added[1].Content != "r2" {
		t.Fatalf("added = %+v, want ordered replay", direct.added)
	}
}

func TestAdapterGetSummarySuppressesHybridTail(t *testing.T) {
	ctx := context.Background()
	fake := &fakeProvider{summary: "plain"}
	hybrid := chatstore.NewHybrid("session-1", fake, nil, nil)
	hybrid.SetSummaryForTest("hybrid-summary")
	adapter := New(hybrid)

	if got, err := adapter.GetSummary(ctx); err != nil || got != "" {
		t.Fatalf("GetSummary = %q, %v; want empty while tail injection is enabled", got, err)
	}
	if got, err := adapter.CompactSummary(ctx); err != nil || got != "hybrid-summary" {
		t.Fatalf("CompactSummary = %q, %v; want the real summary for stats", got, err)
	}
	if adapter.LastCompactUsedLLM() {
		t.Fatal("LastCompactUsedLLM must be false before any LLM compression")
	}

	// GetChatHistory goes through Hybrid.GetMessages, which appends the summary.
	history, err := adapter.GetChatHistory(ctx)
	if err != nil {
		t.Fatalf("GetChatHistory: %v", err)
	}
	if len(history) != 1 {
		t.Fatalf("history length = %d, want the injected summary message", len(history))
	}
	if history[0].Content == "" {
		t.Fatal("injected summary message is empty")
	}
}

func TestSaveContextRoleDefaultingAndParts(t *testing.T) {
	ctx := context.Background()
	fake := &fakeProvider{}
	adapter := New(fake)

	// A non-string input without a role defaults to user.
	if err := adapter.SaveContext(ctx, map[string]interface{}{"foo": "bar"}, nil); err != nil {
		t.Fatalf("SaveContext: %v", err)
	}
	got := fake.snapshot()
	if len(got) != 1 || got[0].Role != "user" {
		t.Fatalf("messages = %+v, want a single user message", got)
	}

	// An explicit role is honored for string inputs.
	if err := adapter.SaveContext(ctx, map[string]interface{}{"input": "assistant text", "role": "assistant"}, nil); err != nil {
		t.Fatalf("SaveContext role: %v", err)
	}
	got = fake.snapshot()
	if last := got[len(got)-1]; last.Role != "assistant" || last.Content != "assistant text" {
		t.Fatalf("message = %+v, want assistant text", last)
	}

	// Text parts serialize into the envelope; empty parts take the plain path.
	if err := adapter.SaveContext(ctx, map[string]interface{}{
		"input": "with parts",
		"parts": []types.MessagePart{types.TextPart{Text: "x"}},
	}, nil); err != nil {
		t.Fatalf("SaveContext parts: %v", err)
	}
	if err := adapter.SaveContext(ctx, map[string]interface{}{
		"input": "no parts",
		"parts": []types.MessagePart{},
	}, nil); err != nil {
		t.Fatalf("SaveContext empty parts: %v", err)
	}
	got = fake.snapshot()
	last := got[len(got)-1]
	if last.Content != "no parts" {
		t.Fatalf("empty parts content = %q, want plain text", last.Content)
	}
}
