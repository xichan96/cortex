package redismemory

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	goredis "github.com/redis/go-redis/v9"
	"github.com/xichan96/cortex/agent/types"
)

// fakeRedisStore is an in-memory redisStore: a map of lists (index 0 = newest,
// matching LPUSH/LRANGE semantics) plus a map of strings.
type fakeRedisStore struct {
	lists   map[string][]string
	strings map[string]string

	lpushErr  error
	lrangeErr error
	getErr    error
	delErr    error
	llenErr   error
	setErr    error

	lastRange    [2]int64
	lastSetKey   string
	lastSetValue interface{}
}

func newFakeRedisStore() *fakeRedisStore {
	return &fakeRedisStore{
		lists:   make(map[string][]string),
		strings: make(map[string]string),
	}
}

func (f *fakeRedisStore) LPush(_ context.Context, key string, values ...interface{}) error {
	if f.lpushErr != nil {
		return f.lpushErr
	}
	for _, v := range values {
		var s string
		switch x := v.(type) {
		case []byte:
			s = string(x)
		case string:
			s = x
		default:
			return errors.New("fake redis: unsupported LPUSH value")
		}
		// LPUSH prepends.
		f.lists[key] = append([]string{s}, f.lists[key]...)
	}
	return nil
}

func (f *fakeRedisStore) LRange(_ context.Context, key string, start, stop int64) ([]string, error) {
	if f.lrangeErr != nil {
		return nil, f.lrangeErr
	}
	f.lastRange = [2]int64{start, stop}
	list := f.lists[key]
	if len(list) == 0 || start >= int64(len(list)) {
		return nil, nil
	}
	if stop < 0 || stop >= int64(len(list)) {
		stop = int64(len(list) - 1)
	}
	return append([]string(nil), list[start:stop+1]...), nil
}

func (f *fakeRedisStore) Get(_ context.Context, key string) (string, error) {
	if f.getErr != nil {
		return "", f.getErr
	}
	v, ok := f.strings[key]
	if !ok {
		return "", goredis.Nil
	}
	return v, nil
}

func (f *fakeRedisStore) Del(_ context.Context, key string) error {
	if f.delErr != nil {
		return f.delErr
	}
	delete(f.lists, key)
	return nil
}

func (f *fakeRedisStore) LLen(_ context.Context, key string) (int64, error) {
	if f.llenErr != nil {
		return 0, f.llenErr
	}
	return int64(len(f.lists[key])), nil
}

func (f *fakeRedisStore) Set(_ context.Context, key string, value interface{}, _ time.Duration) error {
	if f.setErr != nil {
		return f.setErr
	}
	f.lastSetKey = key
	f.lastSetValue = value
	if s, ok := value.([]byte); ok {
		f.strings[key] = string(s)
	} else if s, ok := value.(string); ok {
		f.strings[key] = s
	}
	return nil
}

func newFakeProvider(store redisStore, sessionID string, maxHistory int) *RedisMemoryProvider {
	return &RedisMemoryProvider{
		store:              store,
		sessionID:          sessionID,
		maxHistoryMessages: maxHistory,
		keyPrefix:          "chat_messages",
	}
}

// fakeRedisLLM is the minimal types.LLMProvider used by CompressMemory tests.
type fakeRedisLLM struct {
	reply      string
	err        error
	calls      int
	lastPrompt string
}

func (f *fakeRedisLLM) Chat(_ context.Context, messages []types.Message) (types.Message, error) {
	f.calls++
	if n := len(messages); n > 0 {
		f.lastPrompt = messages[n-1].Content
	}
	if f.err != nil {
		return types.Message{}, f.err
	}
	return types.Message{Role: "assistant", Content: f.reply}, nil
}

func (f *fakeRedisLLM) ChatStream(context.Context, []types.Message) (<-chan types.StreamMessage, error) {
	return nil, errors.New("not implemented")
}

func (f *fakeRedisLLM) ChatWithTools(ctx context.Context, messages []types.Message, _ []types.Tool) (types.Message, error) {
	return f.Chat(ctx, messages)
}

func (f *fakeRedisLLM) ChatWithToolsStream(context.Context, []types.Message, []types.Tool) (<-chan types.StreamMessage, error) {
	return nil, errors.New("not implemented")
}

func (f *fakeRedisLLM) GetModelName() string { return "fake" }

func (f *fakeRedisLLM) GetModelMetadata() types.ModelMetadata {
	return types.ModelMetadata{Name: "fake"}
}

func mustJSON(t *testing.T, v interface{}) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(b)
}

func TestFakeAddMessage(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newFakeRedisStore()
	p := newFakeProvider(store, "s1", 100)

	msg := types.Message{
		Role:    "assistant",
		Content: "hello",
		Name:    "assistant-1",
		Parts:   []types.MessagePart{types.TextPart{Text: "part"}},
	}
	if err := p.AddMessage(ctx, msg); err != nil {
		t.Fatalf("AddMessage: %v", err)
	}
	list := store.lists["chat_messages:s1"]
	if len(list) != 1 {
		t.Fatalf("pushed %d entries, want 1", len(list))
	}
	var stored map[string]interface{}
	if err := json.Unmarshal([]byte(list[0]), &stored); err != nil {
		t.Fatalf("unmarshal pushed entry: %v", err)
	}
	if stored["role"] != "assistant" || stored["content"] != "hello" || stored["name"] != "assistant-1" {
		t.Fatalf("stored entry = %v", stored)
	}
	if _, ok := stored["parts"]; !ok {
		t.Fatalf("parts missing: %v", stored)
	}
	if _, ok := stored["tool_extras"]; !ok {
		t.Fatalf("tool_extras missing: %v", stored)
	}

	store.lpushErr = errors.New("lpush boom")
	if err := p.AddMessage(ctx, msg); err == nil {
		t.Fatal("AddMessage = nil, want error")
	}
}

func TestFakeGetMessages(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("summary and chronological order", func(t *testing.T) {
		store := newFakeRedisStore()
		store.strings["chat_messages:s1:summary"] = mustJSON(t, map[string]interface{}{"content": "earlier"})
		store.lists["chat_messages:s1"] = []string{
			mustJSON(t, map[string]interface{}{"role": "assistant", "content": "newest", "name": "a"}),
			"not-json",
			mustJSON(t, map[string]interface{}{
				"role": "user", "content": "older",
				"parts":       `[{"type":"text","text":"p"}]`,
				"tool_extras": `{"tool_call_id":"call-1","name":"lookup"}`,
			}),
		}

		got, err := newFakeProvider(store, "s1", 100).GetMessages(ctx, 0)
		if err != nil {
			t.Fatalf("GetMessages: %v", err)
		}
		if len(got) != 3 {
			t.Fatalf("len(messages) = %d, want 3 (summary + 2 valid)", len(got))
		}
		if got[0].Role != "system" || !strings.Contains(got[0].Content, "earlier") {
			t.Fatalf("summary = %+v", got[0])
		}
		if got[1].Content != "older" || got[2].Content != "newest" {
			t.Fatalf("order = %q, %q", got[1].Content, got[2].Content)
		}
		if len(got[1].Parts) != 1 || got[1].ToolCallID != "call-1" {
			t.Fatalf("parts/extras not restored: %+v", got[1])
		}
	})

	t.Run("summary lookup errors are ignored", func(t *testing.T) {
		store := newFakeRedisStore()
		store.lists["chat_messages:s1"] = []string{mustJSON(t, map[string]interface{}{"role": "user", "content": "x"})}
		// redis.Nil (missing) and arbitrary errors are both non-fatal.
		got, err := newFakeProvider(store, "s1", 100).GetMessages(ctx, 0)
		if err != nil || len(got) != 1 {
			t.Fatalf("missing summary: messages=%v err=%v", got, err)
		}
		store.getErr = errors.New("get boom")
		got, err = newFakeProvider(store, "s1", 100).GetMessages(ctx, 0)
		if err != nil || len(got) != 1 {
			t.Fatalf("failing summary get: messages=%v err=%v", got, err)
		}
	})

	t.Run("lrange error propagates", func(t *testing.T) {
		store := newFakeRedisStore()
		store.lrangeErr = errors.New("lrange boom")
		if _, err := newFakeProvider(store, "s1", 100).GetMessages(ctx, 5); err == nil {
			t.Fatal("GetMessages = nil, want error")
		}
	})

	t.Run("limit defaults", func(t *testing.T) {
		store := newFakeRedisStore()
		p := newFakeProvider(store, "s1", 100)
		if _, err := p.GetMessages(ctx, -1); err != nil {
			t.Fatal(err)
		}
		first := store.lastRange
		p.maxHistoryMessages = 0
		if _, err := p.GetMessages(ctx, 0); err != nil {
			t.Fatal(err)
		}
		if first != [2]int64{0, 99} {
			t.Fatalf("first range = %v, want [0 99]", first)
		}
		if store.lastRange != [2]int64{0, 999} {
			t.Fatalf("fallback range = %v, want [0 999]", store.lastRange)
		}
	})
}

func TestFakeLoadMemoryVariablesAndHistory(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newFakeRedisStore()
	store.lists["chat_messages:s1"] = []string{mustJSON(t, map[string]interface{}{"role": "user", "content": "hi"})}
	p := newFakeProvider(store, "s1", 10)

	vars, err := p.LoadMemoryVariables(ctx)
	if err != nil {
		t.Fatalf("LoadMemoryVariables: %v", err)
	}
	history, ok := vars["history"].([]types.Message)
	if !ok || len(history) != 1 {
		t.Fatalf("history = %#v", vars["history"])
	}

	history, err = p.GetChatHistory(ctx)
	if err != nil || len(history) != 1 {
		t.Fatalf("GetChatHistory = %v, %v", history, err)
	}

	store.lrangeErr = errors.New("lrange boom")
	if _, err := p.LoadMemoryVariables(ctx); err == nil {
		t.Fatal("LoadMemoryVariables = nil, want error")
	}
	if _, err := p.GetChatHistory(ctx); err == nil {
		t.Fatal("GetChatHistory = nil, want error")
	}
}

func TestFakeSaveContext(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newFakeRedisStore()
	p := newFakeProvider(store, "s1", 100)

	input := map[string]interface{}{
		"input": "question",
		"role":  "user",
		"parts": []types.MessagePart{types.TextPart{Text: "q"}},
	}
	output := map[string]interface{}{"output": "answer"}
	if err := p.SaveContext(ctx, input, output); err != nil {
		t.Fatalf("SaveContext: %v", err)
	}
	list := store.lists["chat_messages:s1"]
	if len(list) != 2 {
		t.Fatalf("pushed %d entries, want 2", len(list))
	}
	// LPUSH prepends: output is at index 0, input at index 1.
	var outputMsg, inputMsg map[string]interface{}
	_ = json.Unmarshal([]byte(list[0]), &outputMsg)
	_ = json.Unmarshal([]byte(list[1]), &inputMsg)
	if outputMsg["role"] != "assistant" || outputMsg["content"] != "answer" {
		t.Fatalf("output entry = %v", outputMsg)
	}
	if inputMsg["role"] != "user" || inputMsg["content"] != "question" || inputMsg["parts"] == nil {
		t.Fatalf("input entry = %v", inputMsg)
	}

	store.lpushErr = errors.New("lpush boom")
	if err := p.SaveContext(ctx, map[string]interface{}{"input": "x"}, nil); err == nil {
		t.Fatal("SaveContext = nil, want error")
	}
}

func TestFakeClearAndStoredMessageCount(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newFakeRedisStore()
	store.lists["chat_messages:s1"] = []string{"a", "b", "c"}
	p := newFakeProvider(store, "s1", 100)

	n, err := p.StoredMessageCount(ctx)
	if err != nil || n != 3 {
		t.Fatalf("StoredMessageCount = %d, %v; want 3", n, err)
	}
	if err := p.Clear(ctx); err != nil {
		t.Fatalf("Clear: %v", err)
	}
	if len(store.lists["chat_messages:s1"]) != 0 {
		t.Fatal("Clear did not delete the list")
	}

	store.llenErr = errors.New("llen boom")
	if _, err := p.StoredMessageCount(ctx); err == nil {
		t.Fatal("StoredMessageCount = nil, want error")
	}
	store.delErr = errors.New("del boom")
	if err := p.Clear(ctx); err == nil {
		t.Fatal("Clear = nil, want error")
	}
}

func TestFakeCompressMemoryWritesSummary(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newFakeRedisStore()
	// LRange starts at index maxMessages: index 0/1 are the recent window.
	store.lists["chat_messages:s1"] = []string{
		mustJSON(t, map[string]interface{}{"role": "user", "content": "recent"}),
		mustJSON(t, map[string]interface{}{"role": "assistant", "content": "newer-old", "created_at": 200}),
		mustJSON(t, map[string]interface{}{"role": "user", "content": "older-old", "created_at": 100}),
	}
	llm := &fakeRedisLLM{reply: "summary text"}
	p := newFakeProvider(store, "s1", 100)

	if err := p.CompressMemory(ctx, llm, 1); err != nil {
		t.Fatalf("CompressMemory: %v", err)
	}
	if store.lastRange != [2]int64{1, -1} {
		t.Fatalf("compression range = %v, want [1 -1]", store.lastRange)
	}
	if llm.calls != 1 {
		t.Fatalf("llm calls = %d, want 1", llm.calls)
	}
	// Summarized window is reversed to chronological order.
	older := strings.Index(llm.lastPrompt, "user: older-old")
	newer := strings.Index(llm.lastPrompt, "assistant: newer-old")
	if older < 0 || newer < 0 || older > newer {
		t.Fatalf("prompt order wrong: %q", llm.lastPrompt)
	}
	if !strings.Contains(llm.lastPrompt, "Please provide a concise summary") {
		t.Fatalf("first summary prompt = %q", llm.lastPrompt)
	}
	if store.lastSetKey != "chat_messages:s1:summary" {
		t.Fatalf("summary key = %q", store.lastSetKey)
	}
	raw, ok := store.lastSetValue.([]byte)
	if !ok {
		t.Fatalf("summary value type = %T", store.lastSetValue)
	}
	var saved map[string]interface{}
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatalf("summary json: %v", err)
	}
	if saved["content"] != "summary text" {
		t.Fatalf("saved content = %v", saved["content"])
	}
	// Newest summarized message is the first element of the reversed slice.
	if ts, _ := saved["last_summarized_timestamp"].(float64); int64(ts) != 200 {
		t.Fatalf("last_summarized_timestamp = %v, want 200", saved["last_summarized_timestamp"])
	}
}

func TestFakeCompressMemoryUsesExistingSummary(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newFakeRedisStore()
	store.strings["chat_messages:s1:summary"] = mustJSON(t, map[string]interface{}{
		"content":                   "old summary",
		"last_summarized_timestamp": 50,
	})
	store.lists["chat_messages:s1"] = []string{
		mustJSON(t, map[string]interface{}{"role": "user", "content": "recent"}),
		mustJSON(t, map[string]interface{}{"role": "user", "content": "already summarized", "created_at": 40}),
	}
	llm := &fakeRedisLLM{reply: "merged"}
	if err := newFakeProvider(store, "s1", 100).CompressMemory(ctx, llm, 1); err != nil {
		t.Fatalf("CompressMemory: %v", err)
	}
	// The only candidate is older than the watermark, so nothing is summarized.
	if llm.calls != 0 {
		t.Fatalf("llm calls = %d, want 0", llm.calls)
	}
	if store.lastSetKey != "" {
		t.Fatalf("summary was rewritten: %q", store.lastSetKey)
	}

	// A message newer than the watermark is summarized; prompt includes the
	// existing summary.
	store.lists["chat_messages:s1"][1] = mustJSON(t, map[string]interface{}{
		"role": "user", "content": "fresh", "created_at": 60,
	})
	if err := newFakeProvider(store, "s1", 100).CompressMemory(ctx, llm, 1); err != nil {
		t.Fatalf("CompressMemory: %v", err)
	}
	if llm.calls != 1 || !strings.Contains(llm.lastPrompt, "Current summary of conversation") || !strings.Contains(llm.lastPrompt, "old summary") {
		t.Fatalf("prompt = %q (calls=%d)", llm.lastPrompt, llm.calls)
	}
}

func TestFakeCompressMemoryMissingTimestampIsSkipped(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newFakeRedisStore()
	store.lists["chat_messages:s1"] = []string{
		mustJSON(t, map[string]interface{}{"role": "user", "content": "recent"}),
		// No created_at decodes to timestamp 0, which is not > the watermark
		// of a fresh provider, so the entry is treated as already summarized.
		mustJSON(t, map[string]interface{}{"role": "user", "content": "no-ts"}),
	}
	llm := &fakeRedisLLM{reply: "s"}
	if err := newFakeProvider(store, "s1", 100).CompressMemory(ctx, llm, 1); err != nil {
		t.Fatalf("CompressMemory: %v", err)
	}
	if llm.calls != 0 {
		t.Fatalf("llm calls = %d, want 0", llm.calls)
	}
	if store.lastSetKey != "" {
		t.Fatalf("summary was written for an unsummarizable window: %q", store.lastSetKey)
	}
}

func TestFakeCompressMemoryNoopAndErrors(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	llm := &fakeRedisLLM{reply: "unused"}

	t.Run("empty candidate list", func(t *testing.T) {
		store := newFakeRedisStore()
		if err := newFakeProvider(store, "s1", 100).CompressMemory(ctx, llm, 2); err != nil {
			t.Fatalf("CompressMemory: %v", err)
		}
		if llm.calls != 0 {
			t.Fatalf("llm calls = %d, want 0", llm.calls)
		}
	})

	t.Run("all entries malformed", func(t *testing.T) {
		store := newFakeRedisStore()
		store.lists["chat_messages:s1"] = []string{"bad", "worse"}
		if err := newFakeProvider(store, "s1", 100).CompressMemory(ctx, llm, 0); err != nil {
			t.Fatalf("CompressMemory: %v", err)
		}
		if llm.calls != 0 {
			t.Fatalf("llm calls = %d, want 0", llm.calls)
		}
	})

	t.Run("lrange error", func(t *testing.T) {
		store := newFakeRedisStore()
		store.lrangeErr = errors.New("lrange boom")
		if err := newFakeProvider(store, "s1", 100).CompressMemory(ctx, llm, 0); err == nil {
			t.Fatal("CompressMemory = nil, want error")
		}
	})

	t.Run("llm error", func(t *testing.T) {
		store := newFakeRedisStore()
		store.lists["chat_messages:s1"] = []string{
			mustJSON(t, map[string]interface{}{"role": "user", "content": "x", "created_at": 1}),
		}
		err := newFakeProvider(store, "s1", 100).CompressMemory(ctx, &fakeRedisLLM{err: errors.New("llm boom")}, 0)
		if err == nil || !strings.Contains(err.Error(), "failed to generate memory summary") {
			t.Fatalf("CompressMemory error = %v", err)
		}
	})

	t.Run("set error", func(t *testing.T) {
		store := newFakeRedisStore()
		store.lists["chat_messages:s1"] = []string{
			mustJSON(t, map[string]interface{}{"role": "user", "content": "x", "created_at": 1}),
		}
		store.setErr = errors.New("set boom")
		err := newFakeProvider(store, "s1", 100).CompressMemory(ctx, &fakeRedisLLM{reply: "s"}, 0)
		if err == nil || !strings.Contains(err.Error(), "failed to save summary") {
			t.Fatalf("CompressMemory error = %v", err)
		}
	})
}
