package redismemory

import (
	"context"
	"strings"
	"testing"
	"time"

	goredis "github.com/redis/go-redis/v9"
	"github.com/xichan96/cortex/agent/types"
	credis "github.com/xichan96/cortex/pkg/middle/redis"
)

func newMessage() types.Message {
	return types.Message{Role: "user", Content: "hello"}
}

// newUnreachableProvider returns a provider backed by a client pointed at a
// closed localhost port. It lets the tests exercise configuration and error
// propagation without a real Redis server. Reply-processing paths (LRange/GET
// success) still require a live Redis and are intentionally left uncovered.
func newUnreachableProvider(t *testing.T, sessionID string) *RedisMemoryProvider {
	t.Helper()

	rdb := goredis.NewClient(&goredis.Options{
		Addr:         "127.0.0.1:1",
		DialTimeout:  50 * time.Millisecond,
		ReadTimeout:  50 * time.Millisecond,
		WriteTimeout: 50 * time.Millisecond,
		MaxRetries:   -1,
	})
	t.Cleanup(func() { _ = rdb.Close() })
	return NewRedisMemoryProvider(&credis.Client{Client: rdb}, sessionID)
}

func TestNewRedisMemoryProviderDefaults(t *testing.T) {
	t.Parallel()

	p := NewRedisMemoryProvider(nil, "session-1")
	if p.sessionID != "session-1" {
		t.Fatalf("sessionID = %q", p.sessionID)
	}
	if p.maxHistoryMessages != 100 {
		t.Fatalf("maxHistoryMessages = %d, want 100", p.maxHistoryMessages)
	}
	if p.keyPrefix != "chat_messages" {
		t.Fatalf("keyPrefix = %q, want chat_messages", p.keyPrefix)
	}
}

func TestNewRedisMemoryProviderWithLimit(t *testing.T) {
	t.Parallel()

	p := NewRedisMemoryProviderWithLimit(nil, "session-2", 5)
	if p.sessionID != "session-2" || p.maxHistoryMessages != 5 || p.keyPrefix != "chat_messages" {
		t.Fatalf("provider = %+v", p)
	}
}

func TestSettersAndKey(t *testing.T) {
	t.Parallel()

	p := NewRedisMemoryProvider(nil, "abc")
	if got := p.getKey(); got != "chat_messages:abc" {
		t.Fatalf("getKey = %q, want chat_messages:abc", got)
	}

	p.SetKeyPrefix("custom")
	p.SetMaxHistoryMessages(9)

	if got := p.getKey(); got != "custom:abc" {
		t.Fatalf("getKey = %q, want custom:abc", got)
	}
	if p.maxHistoryMessages != 9 {
		t.Fatalf("maxHistoryMessages = %d, want 9", p.maxHistoryMessages)
	}
}

func TestCompressMemoryRequiresLLM(t *testing.T) {
	t.Parallel()

	// A nil client proves the LLM guard runs before any Redis access.
	p := NewRedisMemoryProvider(nil, "s")
	err := p.CompressMemory(context.Background(), nil, 10)
	if err == nil {
		t.Fatal("CompressMemory(nil, nil) = nil, want an error")
	}
	if !strings.Contains(err.Error(), "LLM provider is required") {
		t.Fatalf("error = %v, want it to mention the LLM provider", err)
	}
}

func TestSaveContextWithoutPayloadIsNoop(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		input  map[string]interface{}
		output map[string]interface{}
	}{
		{name: "nil maps", input: nil, output: nil},
		{name: "empty maps", input: map[string]interface{}{}, output: map[string]interface{}{}},
		{name: "input is not a string", input: map[string]interface{}{"input": 42}, output: map[string]interface{}{}},
		{name: "output is not a string", input: map[string]interface{}{}, output: map[string]interface{}{"output": 42}},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			// nil client: reaching Redis would panic.
			p := NewRedisMemoryProvider(nil, "s")
			if err := p.SaveContext(context.Background(), tt.input, tt.output); err != nil {
				t.Fatalf("SaveContext = %v, want nil", err)
			}
		})
	}
}

func TestRedisOperationsPropagateConnectionErrors(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	tests := []struct {
		name string
		call func(p *RedisMemoryProvider) error
	}{
		{
			name: "AddMessage",
			call: func(p *RedisMemoryProvider) error {
				return p.AddMessage(ctx, newMessage())
			},
		},
		{
			name: "GetMessages",
			call: func(p *RedisMemoryProvider) error {
				_, err := p.GetMessages(ctx, 10)
				return err
			},
		},
		{
			name: "LoadMemoryVariables",
			call: func(p *RedisMemoryProvider) error {
				_, err := p.LoadMemoryVariables(ctx)
				return err
			},
		},
		{
			name: "GetChatHistory",
			call: func(p *RedisMemoryProvider) error {
				_, err := p.GetChatHistory(ctx)
				return err
			},
		},
		{
			name: "StoredMessageCount",
			call: func(p *RedisMemoryProvider) error {
				_, err := p.StoredMessageCount(ctx)
				return err
			},
		},
		{
			name: "Clear",
			call: func(p *RedisMemoryProvider) error {
				return p.Clear(ctx)
			},
		},
		{
			name: "SaveContext input",
			call: func(p *RedisMemoryProvider) error {
				return p.SaveContext(ctx, map[string]interface{}{"input": "hi"}, nil)
			},
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			p := newUnreachableProvider(t, "session")
			if err := tt.call(p); err == nil {
				t.Fatalf("%s returned nil error for an unreachable server", tt.name)
			}
		})
	}
}
