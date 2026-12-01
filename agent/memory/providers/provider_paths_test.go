package providers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/types"
	cortexmysql "github.com/xichan96/cortex/pkg/middle/sql/mysql"
	"github.com/xichan96/cortex/pkg/middle/sql/sqlite"
)

func TestConnectionPool(t *testing.T) {
	// Nothing else in this package touches the pool, so this test owns the
	// sync.Once initialisation and can observe the configured values.
	cfg := DefaultConnectionPoolConfig()
	if cfg.MaxSize != 15 || cfg.IdleTimeout != 30*time.Second || cfg.DialTimeout != 5*time.Second || cfg.KeepAlive != 60*time.Second {
		t.Fatalf("DefaultConnectionPoolConfig = %+v", cfg)
	}

	SetGlobalConnectionPoolConfig(ConnectionPoolConfig{
		MaxSize:     7,
		IdleTimeout: 2 * time.Second,
		DialTimeout: time.Second,
		KeepAlive:   3 * time.Second,
	})
	tr := GetGlobalTransport()
	if tr == nil || tr.MaxIdleConns != 7 || tr.MaxIdleConnsPerHost != 7 || tr.IdleConnTimeout != 2*time.Second {
		t.Fatalf("transport = %+v", tr)
	}
	if tr.DisableKeepAlives {
		t.Fatal("keep-alives should be enabled")
	}
	if GetGlobalTransport() != tr {
		t.Fatal("GetGlobalTransport should return the process-wide singleton")
	}

	client := GetPooledHTTPClient()
	if client.Transport != http.RoundTripper(tr) {
		t.Fatal("pooled client should use the global transport")
	}
	if client.Timeout != 5*time.Minute {
		t.Fatalf("client timeout = %v, want 5m", client.Timeout)
	}
}

func TestSimpleProviderExtras(t *testing.T) {
	ctx := context.Background()
	p := NewSimpleMemoryProvider()

	p.SetMaxHistoryMessages(2)
	addMessages(t, p, []string{"user", "user", "user"}, []string{"one", "two", "three"})
	messages, err := p.GetMessages(ctx, 0)
	if err != nil || len(messages) != 2 || messages[0].Content != "two" {
		t.Fatalf("windowed GetMessages = %v, %v", messages, err)
	}

	if err := p.ClearWithContext(ctx); err != nil {
		t.Fatalf("ClearWithContext: %v", err)
	}
	if n, _ := p.StoredMessageCount(ctx); n != 0 {
		t.Fatalf("messages remain after ClearWithContext: %d", n)
	}

	// maxHistoryMessages <= 0 falls back to the 1000-message window.
	p.SetMaxHistoryMessages(0)
	if err := p.AddMessage(ctx, types.Message{Role: "user", Content: "only"}); err != nil {
		t.Fatal(err)
	}
	if messages, err = p.GetMessages(ctx, 0); err != nil || len(messages) != 1 {
		t.Fatalf("fallback window = %v, %v", messages, err)
	}

	// SaveContext carries multimodal parts through.
	if err := p.SaveContext(ctx,
		map[string]interface{}{"input": "with parts", "parts": []types.MessagePart{types.TextPart{Text: "p"}}},
		nil); err != nil {
		t.Fatalf("SaveContext: %v", err)
	}
	messages, _ = p.GetMessages(ctx, 0)
	last := messages[len(messages)-1]
	if len(last.Parts) != 1 {
		t.Fatalf("parts not saved: %+v", last)
	}
}

func TestCoerceIntermediateSteps(t *testing.T) {
	if steps, ok := coerceIntermediateSteps(nil); !ok || steps != nil {
		t.Fatalf("nil = %v, %v", steps, ok)
	}

	direct := []types.ToolCallData{{Action: types.ToolActionStep{Tool: "lookup"}, Observation: "hit"}}
	if steps, ok := coerceIntermediateSteps(direct); !ok || len(steps) != 1 || steps[0].Action.Tool != "lookup" {
		t.Fatalf("direct slice = %v, %v", steps, ok)
	}

	raw := []map[string]interface{}{{"action": map[string]interface{}{"tool": "search"}, "observation": "found"}}
	if steps, ok := coerceIntermediateSteps(raw); !ok || len(steps) != 1 || steps[0].Action.Tool != "search" {
		t.Fatalf("JSON slice = %v, %v", steps, ok)
	}

	if _, ok := coerceIntermediateSteps(map[string]interface{}{"bad": func() {}}); ok {
		t.Fatal("unmarshalable value should not coerce")
	}
	if _, ok := coerceIntermediateSteps("not a step list"); ok {
		t.Fatal("a JSON string should not coerce")
	}
}

type recordSaver struct {
	msgs []types.Message
	err  error
}

func (r *recordSaver) AddMessage(_ context.Context, m types.Message) error {
	if r.err != nil {
		return r.err
	}
	r.msgs = append(r.msgs, m)
	return nil
}

func TestSaveOutputWithToolSteps(t *testing.T) {
	ctx := context.Background()

	saver := &recordSaver{}
	if err := SaveOutputWithToolSteps(ctx, saver, map[string]interface{}{"output": 42}); err != nil {
		t.Fatalf("non-string output = %v", err)
	}
	if len(saver.msgs) != 0 {
		t.Fatalf("non-string output wrote %d messages", len(saver.msgs))
	}

	// One tool step expands to assistant(tool_calls) + tool observation.
	steps := []types.ToolCallData{{
		Action:      types.ToolActionStep{Tool: "lookup", ToolInput: map[string]interface{}{"q": "x"}},
		Observation: "result",
	}}
	if err := SaveOutputWithToolSteps(ctx, saver, map[string]interface{}{
		"output":             "answer",
		"intermediate_steps": steps,
	}); err != nil {
		t.Fatalf("SaveOutputWithToolSteps: %v", err)
	}
	if len(saver.msgs) != 2 {
		t.Fatalf("messages = %d, want 2", len(saver.msgs))
	}
	if saver.msgs[0].Role != "assistant" || len(saver.msgs[0].ToolCalls) != 1 {
		t.Fatalf("assistant message = %+v", saver.msgs[0])
	}
	if saver.msgs[1].Role != "tool" || saver.msgs[1].Content != "result" {
		t.Fatalf("tool message = %+v", saver.msgs[1])
	}

	// Raw map-shaped steps are coerced through JSON.
	rawSteps := []map[string]interface{}{{
		"action":      map[string]interface{}{"tool": "lookup"},
		"observation": "result",
	}}
	encoded, err := json.Marshal(rawSteps)
	if err != nil {
		t.Fatal(err)
	}
	var decodedSteps interface{}
	if err := json.Unmarshal(encoded, &decodedSteps); err != nil {
		t.Fatal(err)
	}
	jsonSaver := &recordSaver{}
	if err := SaveOutputWithToolSteps(ctx, jsonSaver, map[string]interface{}{
		"output":             "answer",
		"intermediate_steps": decodedSteps,
	}); err != nil {
		t.Fatalf("JSON steps: %v", err)
	}
	if len(jsonSaver.msgs) != 2 {
		t.Fatalf("JSON steps wrote %d messages, want 2", len(jsonSaver.msgs))
	}

	// Undecodable steps fall back to a single assistant message.
	fallback := &recordSaver{}
	if err := SaveOutputWithToolSteps(ctx, fallback, map[string]interface{}{
		"output":             "answer",
		"intermediate_steps": func() {},
	}); err != nil {
		t.Fatalf("undecodable steps: %v", err)
	}
	if len(fallback.msgs) != 1 || fallback.msgs[0].Content != "answer" {
		t.Fatalf("fallback messages = %+v", fallback.msgs)
	}

	failing := &recordSaver{err: errors.New("save boom")}
	if err := SaveOutputWithToolSteps(ctx, failing, map[string]interface{}{"output": "answer"}); err == nil {
		t.Fatal("saver error = nil, want error")
	}
}

func TestToolExtrasCodecErrors(t *testing.T) {
	// A function in tool arguments cannot be marshalled; encoding degrades to
	// an empty string instead of failing the write.
	bad := types.Message{
		Role: "assistant",
		ToolCalls: []types.ToolCall{{
			ID:       "call-1",
			Function: types.ToolFunction{Name: "f", Arguments: map[string]interface{}{"bad": func() {}}},
		}},
	}
	if got := EncodeMessageToolExtras(bad); got != "" {
		t.Fatalf("EncodeMessageToolExtras(bad) = %q, want empty", got)
	}

	// Invalid stored JSON is logged and leaves the message untouched.
	msg := types.Message{Role: "assistant", Name: "original"}
	ApplyStoredToolExtras(&msg, "not-json")
	if msg.Name != "original" {
		t.Fatalf("message mutated by invalid extras: %+v", msg)
	}

	// Valid extras round-trip.
	original := types.Message{
		Role:       "assistant",
		Name:       "lookup",
		ToolCallID: "call-9",
		ToolCalls:  []types.ToolCall{{ID: "call-9", Function: types.ToolFunction{Name: "lookup"}}},
	}
	encoded := EncodeMessageToolExtras(original)
	if encoded == "" {
		t.Fatal("EncodeMessageToolExtras returned empty for a valid message")
	}
	var decoded types.Message
	ApplyStoredToolExtras(&decoded, encoded)
	if decoded.Name != "lookup" || decoded.ToolCallID != "call-9" || len(decoded.ToolCalls) != 1 {
		t.Fatalf("decoded extras = %+v", decoded)
	}
}

func TestMySQLProviderConfigAndErrors(t *testing.T) {
	ctx := context.Background()
	client := openSummaryTestDB(t)
	p := NewMySQLMemoryProvider(&cortexmysql.Client{DB: client.DB}, "session")
	if p.maxHistoryMessages != 100 || p.tableName != "chat_messages" || p.sessionID != "session" {
		t.Fatalf("provider defaults = %+v", p)
	}
	limited := NewMySQLMemoryProviderWithLimit(&cortexmysql.Client{DB: client.DB}, "s2", 3)
	if limited.maxHistoryMessages != 3 {
		t.Fatalf("limit = %d", limited.maxHistoryMessages)
	}
	p.SetMaxHistoryMessages(1)
	p.SetTableName("custom_messages")

	addMessages(t, p, []string{"user", "user"}, []string{"one", "two"})
	messages, err := p.GetMessages(ctx, 0)
	if err != nil || len(messages) != 1 || messages[0].Content != "two" {
		t.Fatalf("GetMessages with custom table/limit = %v, %v", messages, err)
	}

	if (MySQLMessageDocument{}).TableName() != "chat_messages" || (MySQLSummaryDocument{}).TableName() != "chat_summaries" {
		t.Fatal("unexpected MySQL table names")
	}

	// A closed database surfaces errors from every entry point.
	closed := openSummaryTestDB(t)
	closedSQL, err := closed.DB.DB()
	if err != nil {
		t.Fatal(err)
	}
	_ = closedSQL.Close()
	broken := NewMySQLMemoryProvider(&cortexmysql.Client{DB: closed.DB}, "session")

	if err := broken.AddMessage(ctx, types.Message{Role: "user"}); err == nil {
		t.Fatal("AddMessage on a closed database = nil, want error")
	}
	if _, err := broken.GetMessages(ctx, 0); err == nil {
		t.Fatal("GetMessages on a closed database = nil, want error")
	}
	if err := broken.Clear(ctx); err == nil {
		t.Fatal("Clear on a closed database = nil, want error")
	}
	if _, err := broken.StoredMessageCount(ctx); err == nil {
		t.Fatal("StoredMessageCount on a closed database = nil, want error")
	}
	if err := broken.CompressMemory(ctx, &fakeLLM{reply: "x"}, 0); err == nil {
		t.Fatal("CompressMemory on a closed database = nil, want error")
	}
}

func TestSQLiteProviderConfigAndErrors(t *testing.T) {
	ctx := context.Background()
	client := openSummaryTestDB(t)
	p := NewSQLiteMemoryProvider(client, "session")
	if p.maxHistoryMessages != 100 || p.tableName != "chat_messages" {
		t.Fatalf("provider defaults = %+v", p)
	}
	limited := NewSQLiteMemoryProviderWithLimit(client, "s2", 3)
	if limited.maxHistoryMessages != 3 {
		t.Fatalf("limit = %d", limited.maxHistoryMessages)
	}
	p.SetMaxHistoryMessages(1)
	p.SetTableName("custom_messages")

	addMessages(t, p, []string{"user", "user"}, []string{"one", "two"})
	messages, err := p.GetMessages(ctx, 0)
	if err != nil || len(messages) != 1 || messages[0].Content != "two" {
		t.Fatalf("GetMessages with custom table/limit = %v, %v", messages, err)
	}

	closed := openSummaryTestDB(t)
	closedSQL, err := closed.DB.DB()
	if err != nil {
		t.Fatal(err)
	}
	_ = closedSQL.Close()
	broken := NewSQLiteMemoryProvider(&sqlite.Client{DB: closed.DB}, "session")

	if err := broken.AddMessage(ctx, types.Message{Role: "user"}); err == nil {
		t.Fatal("AddMessage on a closed database = nil, want error")
	}
	if _, err := broken.GetMessages(ctx, 0); err == nil {
		t.Fatal("GetMessages on a closed database = nil, want error")
	}
	if err := broken.Clear(ctx); err == nil {
		t.Fatal("Clear on a closed database = nil, want error")
	}
	if _, err := broken.StoredMessageCount(ctx); err == nil {
		t.Fatal("StoredMessageCount on a closed database = nil, want error")
	}
	if err := broken.CompressMemory(ctx, &fakeLLM{reply: "x"}, 0); err == nil {
		t.Fatal("CompressMemory on a closed database = nil, want error")
	}
}

func TestCompressMessageQueryError(t *testing.T) {
	ctx := context.Background()

	// The message table is dropped after the provider has migrated its
	// schema, so the summary lookup succeeds (no rows) and the message lookup
	// fails.
	t.Run("sqlite", func(t *testing.T) {
		client := openSummaryTestDB(t)
		p := NewSQLiteMemoryProvider(client, "session")
		addMessages(t, p, []string{"user"}, []string{"one"})
		if err := client.DB.Exec("DROP TABLE chat_messages").Error; err != nil {
			t.Fatal(err)
		}
		if err := p.CompressMemory(ctx, &fakeLLM{reply: "x"}, 0); err == nil {
			t.Fatal("CompressMemory with a missing message table = nil, want error")
		}
	})

	t.Run("mysql-on-sqlite", func(t *testing.T) {
		client := openSummaryTestDB(t)
		p := NewMySQLMemoryProvider(&cortexmysql.Client{DB: client.DB}, "session")
		addMessages(t, p, []string{"user"}, []string{"one"})
		if err := client.DB.Exec("DROP TABLE chat_messages").Error; err != nil {
			t.Fatal(err)
		}
		if err := p.CompressMemory(ctx, &fakeLLM{reply: "x"}, 0); err == nil {
			t.Fatal("CompressMemory with a missing message table = nil, want error")
		}
	})
}
