package memadapter

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/session/chatstore"
)

type fakeProvider struct {
	mu       sync.Mutex
	messages []chatstore.Message
	summary  string
	clears   int
	compacts int
}

func (f *fakeProvider) AddMessage(_ context.Context, msg chatstore.Message) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.messages = append(f.messages, msg)
	return nil
}

func (f *fakeProvider) GetMessages(context.Context, int) ([]chatstore.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]chatstore.Message, len(f.messages))
	copy(out, f.messages)
	return out, nil
}

func (f *fakeProvider) GetSummary(context.Context) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.summary, nil
}

func (f *fakeProvider) Compress(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.compacts++
	return nil
}

func (f *fakeProvider) Clear(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.clears++
	f.messages = nil
	return nil
}

func (f *fakeProvider) GetStats() chatstore.Stats { return chatstore.Stats{} }

func (f *fakeProvider) StoredMessageCount(context.Context) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.messages), nil
}

func (f *fakeProvider) snapshot() []chatstore.Message {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]chatstore.Message, len(f.messages))
	copy(out, f.messages)
	return out
}

func TestChatstorePathSaveAndReplay(t *testing.T) {
	ctx := context.Background()
	fake := &fakeProvider{summary: "sum"}
	adapter := New(fake)
	if adapter.Provider() != chatstore.Provider(fake) {
		t.Fatalf("Provider() = %T, want the wrapped provider", adapter.Provider())
	}
	if adapter.Direct() != nil {
		t.Fatal("Direct() must be nil for the chatstore path")
	}

	// Plain string input becomes one user message.
	if err := adapter.SaveContext(ctx, map[string]interface{}{"input": "hello"}, nil); err != nil {
		t.Fatalf("SaveContext input: %v", err)
	}
	got := fake.snapshot()
	if len(got) != 1 || got[0].Role != "user" || got[0].Content != "hello" {
		t.Fatalf("messages = %+v, want one user hello", got)
	}

	// Typed parts are serialized into the JSON envelope.
	if err := adapter.SaveContext(ctx, map[string]interface{}{
		"input": "with parts",
		"role":  "user",
		"parts": []types.MessagePart{types.TextPart{Text: "with parts"}},
	}, nil); err != nil {
		t.Fatalf("SaveContext parts: %v", err)
	}
	got = fake.snapshot()
	last := got[len(got)-1]
	if !strings.HasPrefix(last.Content, "Input: {") || !strings.Contains(last.Content, `"parts"`) {
		t.Fatalf("parts message content = %q, want serialized Input envelope", last.Content)
	}

	// Non-string input is JSON-encoded.
	if err := adapter.SaveContext(ctx, map[string]interface{}{"foo": "bar"}, nil); err != nil {
		t.Fatalf("SaveContext map: %v", err)
	}
	got = fake.snapshot()
	last = got[len(got)-1]
	if last.Role != "user" || !strings.Contains(last.Content, `"foo":"bar"`) {
		t.Fatalf("map input message = %+v", last)
	}

	// Output adds an assistant message.
	if err := adapter.SaveContext(ctx, nil, map[string]interface{}{"output": "reply"}); err != nil {
		t.Fatalf("SaveContext output: %v", err)
	}
	got = fake.snapshot()
	last = got[len(got)-1]
	if last.Role != "assistant" || last.Content != "reply" {
		t.Fatalf("output message = %+v", last)
	}

	if summary, err := adapter.GetSummary(ctx); err != nil || summary != "sum" {
		t.Fatalf("GetSummary = %q, %v", summary, err)
	}
	if summary, err := adapter.CompactSummary(ctx); err != nil || summary != "sum" {
		t.Fatalf("CompactSummary = %q, %v", summary, err)
	}
	if adapter.LastCompactUsedLLM() {
		t.Fatal("LastCompactUsedLLM must be false for a plain provider")
	}
	if count, err := adapter.StoredMessageCount(ctx); err != nil || count != len(got) {
		t.Fatalf("StoredMessageCount = %d, %v; want %d", count, err, len(got))
	}
	history, err := adapter.GetChatHistory(ctx)
	if err != nil {
		t.Fatalf("GetChatHistory: %v", err)
	}
	if len(history) != len(got) || history[0].Content != got[0].Content {
		t.Fatalf("history = %+v, want chatstore messages", history)
	}

	replay := []types.Message{{Role: "user", Content: "r1"}, {Role: "assistant", Content: "r2"}}
	if err := adapter.ReplayMessages(ctx, replay); err != nil {
		t.Fatalf("ReplayMessages: %v", err)
	}
	if fake.clears != 1 {
		t.Fatalf("Clear calls = %d, want 1", fake.clears)
	}
	got = fake.snapshot()
	if len(got) != 2 || got[0].Content != "r1" || got[1].Content != "r2" {
		t.Fatalf("replayed messages = %+v", got)
	}
	if err := adapter.CompressMemory(ctx, nil, 10); err != nil {
		t.Fatalf("CompressMemory: %v", err)
	}
	if fake.compacts != 1 {
		t.Fatalf("Compress calls = %d, want 1", fake.compacts)
	}
	if err := adapter.Clear(ctx); err != nil {
		t.Fatalf("Clear: %v", err)
	}
}

type fakeDirect struct {
	mu       sync.Mutex
	messages []types.Message
	replayed []types.Message
	clears   int
	closed   bool
}

func (f *fakeDirect) LoadMemoryVariables(context.Context) (map[string]interface{}, error) {
	return nil, nil
}
func (f *fakeDirect) SaveContext(context.Context, map[string]interface{}, map[string]interface{}) error {
	return errors.New("unused")
}
func (f *fakeDirect) Clear(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.clears++
	return nil
}
func (f *fakeDirect) GetChatHistory(context.Context) ([]types.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return nil, errors.New("closed")
	}
	out := make([]types.Message, len(f.messages))
	copy(out, f.messages)
	return out, nil
}
func (f *fakeDirect) CompressMemory(context.Context, types.LLMProvider, int) error { return nil }
func (f *fakeDirect) AddMessage(_ context.Context, msg types.Message) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.messages = append(f.messages, msg)
	return nil
}
func (f *fakeDirect) ReplayMessages(_ context.Context, messages []types.Message) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.replayed = messages
	return nil
}

func TestDirectPathDelegates(t *testing.T) {
	ctx := context.Background()
	direct := &fakeDirect{}
	adapter := NewDirect(direct)
	if adapter.Direct() != types.MemoryProvider(direct) {
		t.Fatalf("Direct() = %T, want the wrapped provider", adapter.Direct())
	}
	if adapter.Provider() != nil {
		t.Fatal("Provider() must be nil for the direct path")
	}

	if err := adapter.SaveContext(ctx, map[string]interface{}{"input": "hi", "role": "user"}, nil); err != nil {
		t.Fatalf("SaveContext: %v", err)
	}
	history, err := adapter.GetChatHistory(ctx)
	if err != nil {
		t.Fatalf("GetChatHistory: %v", err)
	}
	if len(history) != 1 || history[0].Content != "hi" {
		t.Fatalf("history = %+v, want delegated message", history)
	}
	if summary, err := adapter.GetSummary(ctx); err != nil || summary != "" {
		t.Fatalf("GetSummary = %q, %v; want empty summary", summary, err)
	}
	if summary, err := adapter.CompactSummary(ctx); err != nil || summary != "" {
		t.Fatalf("CompactSummary = %q, %v; want empty summary", summary, err)
	}
	if adapter.LastCompactUsedLLM() {
		t.Fatal("LastCompactUsedLLM must be false for the direct path")
	}
	if count, err := adapter.StoredMessageCount(ctx); err != nil || count != 1 {
		t.Fatalf("StoredMessageCount = %d, %v; want 1", count, err)
	}

	replay := []types.Message{{Role: "user", Content: "r"}}
	if err := adapter.ReplayMessages(ctx, replay); err != nil {
		t.Fatalf("ReplayMessages: %v", err)
	}
	if len(direct.replayed) != 1 || direct.replayed[0].Content != "r" {
		t.Fatalf("direct replay = %+v, want provider memory replay", direct.replayed)
	}
	if err := adapter.Clear(ctx); err != nil {
		t.Fatalf("Clear: %v", err)
	}
	if direct.clears != 1 {
		t.Fatalf("direct Clear calls = %d, want 1", direct.clears)
	}
	if err := adapter.CompressMemory(ctx, nil, 1); err != nil {
		t.Fatalf("CompressMemory: %v", err)
	}
}

func TestLoadMemoryVariablesIsEmpty(t *testing.T) {
	vars, err := New(&fakeProvider{}).LoadMemoryVariables(context.Background())
	if err != nil || vars != nil {
		t.Fatalf("LoadMemoryVariables = %v, %v; want nil, nil", vars, err)
	}
}
