package providers

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/types"
	cortexsql "github.com/xichan96/cortex/pkg/middle/sql"
	cortexmysql "github.com/xichan96/cortex/pkg/middle/sql/mysql"
	cortexsqlite "github.com/xichan96/cortex/pkg/middle/sql/sqlite"
)

// Contract tests for types.MemoryProvider implementations that can run without
// an external database. MongoDB and Redis providers need a live server and are
// intentionally not exercised here. The MySQL provider's queries are plain
// GORM, so it is driven through an in-process SQLite dialector instead of a
// real MySQL server.

// contractMemory is the surface shared by the in-memory providers: the
// types.MemoryProvider contract plus the helpers the engine queries directly
// (AddMessage/GetMessages/StoredMessageCount).
type contractMemory interface {
	types.MemoryProvider
	AddMessage(ctx context.Context, msg types.Message) error
	GetMessages(ctx context.Context, limit int) ([]types.Message, error)
	StoredMessageCount(ctx context.Context) (int, error)
}

var (
	_ contractMemory = (*SimpleMemoryProvider)(nil)
	_ contractMemory = (*SQLiteMemoryProvider)(nil)
)

type memoryFactory struct {
	name string
	new  func(t *testing.T) contractMemory
}

func memoryFactories() []memoryFactory {
	return []memoryFactory{
		{
			name: "simple",
			new: func(t *testing.T) contractMemory {
				t.Helper()
				return NewSimpleMemoryProvider()
			},
		},
		{
			name: "sqlite",
			new: func(t *testing.T) contractMemory {
				t.Helper()
				client, err := cortexsqlite.NewClient(&cortexsqlite.Config{
					Path:      filepath.Join(t.TempDir(), "memory.db"),
					LogConfig: &cortexsql.LogConfig{Level: cortexsql.SilentLevel},
				})
				if err != nil {
					t.Fatalf("sqlite.NewClient: %v", err)
				}
				if sqlDB, err := client.DB.DB(); err == nil {
					t.Cleanup(func() { _ = sqlDB.Close() })
				}
				return NewSQLiteMemoryProvider(client, "session")
			},
		},
		{
			name: "mysql-on-sqlite",
			new: func(t *testing.T) contractMemory {
				t.Helper()
				client, err := cortexsqlite.NewClient(&cortexsqlite.Config{
					Path:      filepath.Join(t.TempDir(), "mysql.db"),
					LogConfig: &cortexsql.LogConfig{Level: cortexsql.SilentLevel},
				})
				if err != nil {
					t.Fatalf("sqlite.NewClient: %v", err)
				}
				if sqlDB, err := client.DB.DB(); err == nil {
					t.Cleanup(func() { _ = sqlDB.Close() })
				}
				return NewMySQLMemoryProvider(&cortexmysql.Client{DB: client.DB}, "session")
			},
		},
	}
}

type fakeLLM struct {
	mu     sync.Mutex
	calls  int
	reply  string
	err    error
	prompt string
}

func (f *fakeLLM) Chat(_ context.Context, messages []types.Message) (types.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if len(messages) > 0 {
		f.prompt = messages[len(messages)-1].Content
	}
	if f.err != nil {
		return types.Message{}, f.err
	}
	return types.Message{Role: "assistant", Content: f.reply}, nil
}

func (f *fakeLLM) ChatStream(context.Context, []types.Message) (<-chan types.StreamMessage, error) {
	return nil, errors.New("unused")
}

func (f *fakeLLM) ChatWithTools(context.Context, []types.Message, []types.Tool) (types.Message, error) {
	return types.Message{}, errors.New("unused")
}

func (f *fakeLLM) ChatWithToolsStream(context.Context, []types.Message, []types.Tool) (<-chan types.StreamMessage, error) {
	return nil, errors.New("unused")
}

func (f *fakeLLM) GetModelName() string { return "fake" }

func (f *fakeLLM) GetModelMetadata() types.ModelMetadata { return types.ModelMetadata{Name: "fake"} }

func (f *fakeLLM) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func historyFrom(t *testing.T, vars map[string]interface{}) []types.Message {
	t.Helper()
	raw, ok := vars["history"]
	if !ok {
		t.Fatalf("history key missing from %v", vars)
	}
	history, ok := raw.([]types.Message)
	if !ok {
		t.Fatalf("history = %T, want []types.Message", raw)
	}
	return history
}

func addMessages(t *testing.T, p contractMemory, roles, contents []string) {
	t.Helper()
	if len(roles) != len(contents) {
		t.Fatalf("roles/contents length mismatch")
	}
	for i := range roles {
		if err := p.AddMessage(context.Background(), types.Message{Role: roles[i], Content: contents[i]}); err != nil {
			t.Fatalf("AddMessage(%q): %v", contents[i], err)
		}
		// Stabilise created_at ordering for SQL-backed providers.
		time.Sleep(time.Millisecond)
	}
}

func TestMemoryProviderContract(t *testing.T) {
	for _, factory := range memoryFactories() {
		factory := factory
		t.Run(factory.name, func(t *testing.T) {
			t.Run("empty history", func(t *testing.T) {
				ctx := context.Background()
				p := factory.new(t)

				messages, err := p.GetMessages(ctx, 0)
				if err != nil {
					t.Fatalf("GetMessages: %v", err)
				}
				if len(messages) != 0 {
					t.Fatalf("len(messages) = %d, want 0", len(messages))
				}

				history, err := p.GetChatHistory(ctx)
				if err != nil || len(history) != 0 {
					t.Fatalf("GetChatHistory = %v, %v; want empty, nil", history, err)
				}

				vars, err := p.LoadMemoryVariables(ctx)
				if err != nil {
					t.Fatalf("LoadMemoryVariables: %v", err)
				}
				if got := historyFrom(t, vars); len(got) != 0 {
					t.Fatalf("history = %v, want empty", got)
				}

				n, err := p.StoredMessageCount(ctx)
				if err != nil || n != 0 {
					t.Fatalf("StoredMessageCount = %d, %v; want 0, nil", n, err)
				}

				if err := p.Clear(ctx); err != nil {
					t.Fatalf("Clear: %v", err)
				}
			})

			t.Run("add and window", func(t *testing.T) {
				ctx := context.Background()
				p := factory.new(t)

				addMessages(t, p,
					[]string{"user", "assistant", "user"},
					[]string{"one", "two", "three"})

				messages, err := p.GetMessages(ctx, 0)
				if err != nil {
					t.Fatalf("GetMessages: %v", err)
				}
				want := []string{"one", "two", "three"}
				if len(messages) != len(want) {
					t.Fatalf("len(messages) = %d, want %d (%v)", len(messages), len(want), messages)
				}
				for i, content := range want {
					if messages[i].Content != content {
						t.Fatalf("messages[%d].Content = %q, want %q (order must be chronological)", i, messages[i].Content, content)
					}
				}

				lastTwo, err := p.GetMessages(ctx, 2)
				if err != nil {
					t.Fatalf("GetMessages(2): %v", err)
				}
				if len(lastTwo) != 2 || lastTwo[0].Content != "two" || lastTwo[1].Content != "three" {
					t.Fatalf("GetMessages(2) = %v, want [two three]", lastTwo)
				}

				history, err := p.GetChatHistory(ctx)
				if err != nil || len(history) != 3 {
					t.Fatalf("GetChatHistory = %v, %v; want 3 messages", history, err)
				}

				vars, err := p.LoadMemoryVariables(ctx)
				if err != nil {
					t.Fatalf("LoadMemoryVariables: %v", err)
				}
				if got := historyFrom(t, vars); len(got) != 3 {
					t.Fatalf("history = %v, want 3", got)
				}

				n, err := p.StoredMessageCount(ctx)
				if err != nil || n != 3 {
					t.Fatalf("StoredMessageCount = %d, %v; want 3, nil", n, err)
				}
			})

			t.Run("parts round trip", func(t *testing.T) {
				ctx := context.Background()
				p := factory.new(t)

				err := p.AddMessage(ctx, types.Message{
					Role:    "user",
					Content: "describe",
					Parts:   []types.MessagePart{types.TextPart{Text: "hello"}},
				})
				if err != nil {
					t.Fatalf("AddMessage: %v", err)
				}

				messages, err := p.GetMessages(ctx, 0)
				if err != nil {
					t.Fatalf("GetMessages: %v", err)
				}
				if len(messages) != 1 || len(messages[0].Parts) != 1 {
					t.Fatalf("messages = %+v, want one message with one part", messages)
				}
				part, ok := messages[0].Parts[0].(types.TextPart)
				if !ok || part.Text != "hello" {
					t.Fatalf("part = %#v, want TextPart{hello}", messages[0].Parts[0])
				}
			})

			t.Run("save context", func(t *testing.T) {
				ctx := context.Background()
				p := factory.new(t)

				if err := p.SaveContext(ctx, map[string]interface{}{"input": "question"}, map[string]interface{}{"output": "answer"}); err != nil {
					t.Fatalf("SaveContext: %v", err)
				}
				messages, err := p.GetMessages(ctx, 0)
				if err != nil {
					t.Fatalf("GetMessages: %v", err)
				}
				if len(messages) != 2 {
					t.Fatalf("len(messages) = %d, want 2 (%v)", len(messages), messages)
				}
				if messages[0].Role != "user" || messages[0].Content != "question" {
					t.Fatalf("messages[0] = %+v, want user/question", messages[0])
				}
				if messages[1].Role != "assistant" || messages[1].Content != "answer" {
					t.Fatalf("messages[1] = %+v, want assistant/answer", messages[1])
				}

				if err := p.SaveContext(ctx, nil, nil); err != nil {
					t.Fatalf("SaveContext(nil, nil): %v", err)
				}
				n, err := p.StoredMessageCount(ctx)
				if err != nil || n != 2 {
					t.Fatalf("StoredMessageCount = %d, %v; want 2", n, err)
				}
			})

			t.Run("save context honours role", func(t *testing.T) {
				ctx := context.Background()
				p := factory.new(t)

				if err := p.SaveContext(ctx, map[string]interface{}{"input": "system text", "role": "system"}, nil); err != nil {
					t.Fatalf("SaveContext: %v", err)
				}
				messages, err := p.GetMessages(ctx, 0)
				if err != nil || len(messages) != 1 {
					t.Fatalf("GetMessages = %v, %v; want 1 message", messages, err)
				}
				if messages[0].Role != "system" || messages[0].Content != "system text" {
					t.Fatalf("message = %+v", messages[0])
				}
			})

			t.Run("clear", func(t *testing.T) {
				ctx := context.Background()
				p := factory.new(t)

				addMessages(t, p, []string{"user"}, []string{"hello"})
				if err := p.Clear(ctx); err != nil {
					t.Fatalf("Clear: %v", err)
				}
				n, err := p.StoredMessageCount(ctx)
				if err != nil || n != 0 {
					t.Fatalf("StoredMessageCount = %d, %v; want 0", n, err)
				}
				messages, err := p.GetMessages(ctx, 0)
				if err != nil || len(messages) != 0 {
					t.Fatalf("GetMessages = %v, %v; want empty", messages, err)
				}
			})

			t.Run("compress requires llm", func(t *testing.T) {
				p := factory.new(t)
				if err := p.CompressMemory(context.Background(), nil, 2); err == nil {
					t.Fatal("CompressMemory(nil) = nil, want error")
				}
			})

			t.Run("compress", func(t *testing.T) {
				ctx := context.Background()
				p := factory.new(t)

				addMessages(t, p,
					[]string{"user", "assistant", "user", "assistant", "user"},
					[]string{"m1", "m2", "m3", "m4", "m5"})

				llm := &fakeLLM{reply: "condensed"}
				if err := p.CompressMemory(ctx, llm, 2); err != nil {
					t.Fatalf("CompressMemory: %v", err)
				}
				if llm.callCount() != 1 {
					t.Fatalf("llm calls = %d, want 1", llm.callCount())
				}
				if !strings.Contains(llm.prompt, "m1") || !strings.Contains(llm.prompt, "m3") {
					t.Fatalf("prompt = %q, want it to include the summarised messages", llm.prompt)
				}

				messages, err := p.GetMessages(ctx, 0)
				if err != nil {
					t.Fatalf("GetMessages after compress: %v", err)
				}
				if len(messages) != 6 {
					t.Fatalf("len(messages) = %d, want 6 (summary + 5 raw)", len(messages))
				}
				if messages[0].Role != "system" || !strings.Contains(messages[0].Content, "Previous conversation summary: condensed") {
					t.Fatalf("messages[0] = %+v, want summary system message", messages[0])
				}
				n, err := p.StoredMessageCount(ctx)
				if err != nil || n != 5 {
					t.Fatalf("StoredMessageCount = %d, %v; want 5 raw messages", n, err)
				}

				// Nothing new to summarise: the LLM must not be called again.
				if err := p.CompressMemory(ctx, llm, 2); err != nil {
					t.Fatalf("second CompressMemory: %v", err)
				}
				if llm.callCount() != 1 {
					t.Fatalf("llm calls = %d after no-op compress, want 1", llm.callCount())
				}

				// Add more history and compress again; the summary is replaced.
				addMessages(t, p,
					[]string{"user", "assistant", "user", "assistant"},
					[]string{"m6", "m7", "m8", "m9"})
				if err := p.CompressMemory(ctx, llm, 2); err != nil {
					t.Fatalf("third CompressMemory: %v", err)
				}
				if llm.callCount() != 2 {
					t.Fatalf("llm calls = %d, want 2", llm.callCount())
				}
				messages, err = p.GetMessages(ctx, 0)
				if err != nil {
					t.Fatalf("GetMessages: %v", err)
				}
				if len(messages) != 10 || messages[0].Role != "system" {
					t.Fatalf("len(messages) = %d first role %q, want 10/summary", len(messages), messages[0].Role)
				}
			})

			t.Run("compress llm error", func(t *testing.T) {
				ctx := context.Background()
				p := factory.new(t)

				addMessages(t, p,
					[]string{"user", "assistant", "user"},
					[]string{"m1", "m2", "m3"})

				llm := &fakeLLM{err: errors.New("boom")}
				err := p.CompressMemory(ctx, llm, 1)
				if err == nil {
					t.Fatal("CompressMemory = nil, want the LLM error")
				}
				if !strings.Contains(err.Error(), "failed to generate memory summary") {
					t.Fatalf("error = %v, want it to wrap the summary failure", err)
				}
				if !strings.Contains(err.Error(), "boom") {
					t.Fatalf("error = %v, want it to wrap the cause", err)
				}
			})
		})
	}
}

// TestMemoryProviderWindowLimit covers the WithLimit constructors, which are
// separate entry points from SetMaxHistoryMessages.
func TestMemoryProviderWindowLimit(t *testing.T) {
	ctx := context.Background()

	simple := NewSimpleMemoryProviderWithLimit(2)
	addMessages(t, simple, []string{"user", "user", "user"}, []string{"one", "two", "three"})
	messages, err := simple.GetMessages(ctx, 0)
	if err != nil || len(messages) != 2 || messages[0].Content != "two" {
		t.Fatalf("simple GetMessages = %v, %v; want [two three]", messages, err)
	}

	client, err := cortexsqlite.NewClient(&cortexsqlite.Config{
		Path:      filepath.Join(t.TempDir(), "limit.db"),
		LogConfig: &cortexsql.LogConfig{Level: cortexsql.SilentLevel},
	})
	if err != nil {
		t.Fatalf("sqlite.NewClient: %v", err)
	}
	if sqlDB, err := client.DB.DB(); err == nil {
		t.Cleanup(func() { _ = sqlDB.Close() })
	}
	sqliteProvider := NewSQLiteMemoryProviderWithLimit(client, "session", 2)
	addMessages(t, sqliteProvider, []string{"user", "user", "user"}, []string{"one", "two", "three"})
	messages, err = sqliteProvider.GetMessages(ctx, 0)
	if err != nil || len(messages) != 2 || messages[0].Content != "two" {
		t.Fatalf("sqlite GetMessages = %v, %v; want [two three]", messages, err)
	}
}
