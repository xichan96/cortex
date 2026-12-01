package mongomemory

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/xichan96/cortex/pkg/middle/mongodb"
	"go.mongodb.org/mongo-driver/bson"
)

// The provider talks to a concrete *mongodb.Client that wraps qmgo; there is no
// seam to inject a fake collection, so message CRUD (AddMessage/GetMessages/
// Clear/StoredMessageCount) is intentionally not covered here — it requires a
// live MongoDB. The tests below cover the constructor, configuration and the
// nil-safe paths that must not touch the database at all.

func TestNewMongoDBMemoryProviderDefaults(t *testing.T) {
	t.Parallel()

	p := NewMongoDBMemoryProvider(nil, "session-1")
	if p.sessionID != "session-1" {
		t.Fatalf("sessionID = %q", p.sessionID)
	}
	if p.maxHistoryMessages != 100 {
		t.Fatalf("maxHistoryMessages = %d, want 100", p.maxHistoryMessages)
	}
	if p.collectionName != "chat_messages" {
		t.Fatalf("collectionName = %q, want chat_messages", p.collectionName)
	}
}

func TestNewMongoDBMemoryProviderWithLimit(t *testing.T) {
	t.Parallel()

	p := NewMongoDBMemoryProviderWithLimit(nil, "session-2", 7)
	if p.sessionID != "session-2" || p.maxHistoryMessages != 7 || p.collectionName != "chat_messages" {
		t.Fatalf("provider = %+v", p)
	}
}

func TestSetters(t *testing.T) {
	t.Parallel()

	p := NewMongoDBMemoryProvider(nil, "s")
	p.SetMaxHistoryMessages(42)
	p.SetCollectionName("custom_messages")

	if p.maxHistoryMessages != 42 {
		t.Fatalf("maxHistoryMessages = %d, want 42", p.maxHistoryMessages)
	}
	if p.collectionName != "custom_messages" {
		t.Fatalf("collectionName = %q, want custom_messages", p.collectionName)
	}
}

func TestCompressMemoryRequiresLLM(t *testing.T) {
	t.Parallel()

	// A nil client proves the LLM guard runs before any database access.
	p := NewMongoDBMemoryProvider(nil, "s")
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

			// nil client: reaching the database would panic.
			p := NewMongoDBMemoryProvider(nil, "s")
			if err := p.SaveContext(context.Background(), tt.input, tt.output); err != nil {
				t.Fatalf("SaveContext = %v, want nil", err)
			}
		})
	}
}

func TestMessageDocumentBSONShape(t *testing.T) {
	t.Parallel()

	doc := MessageDocument{
		SessionID: "s1",
		Role:      "user",
		Content:   "hello",
		CreatedAt: time.Unix(100, 0),
	}
	raw, err := bson.Marshal(doc)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var got bson.M
	if err := bson.Unmarshal(raw, &got); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	for _, key := range []string{"session_id", "role", "content", "created_at"} {
		if _, ok := got[key]; !ok {
			t.Errorf("missing BSON field %q in %v", key, got)
		}
	}
	for _, key := range []string{"name", "parts", "tool_extras", "_id"} {
		if _, ok := got[key]; ok {
			t.Errorf("empty field %q must be omitted, got %v", key, got[key])
		}
	}
	if got["session_id"] != "s1" || got["role"] != "user" || got["content"] != "hello" {
		t.Errorf("unexpected document: %v", got)
	}
}

func TestSummaryDocumentBSONShape(t *testing.T) {
	t.Parallel()

	doc := SummaryDocument{SessionID: "s1", Content: "summary"}
	raw, err := bson.Marshal(doc)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var got bson.M
	if err := bson.Unmarshal(raw, &got); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	for _, key := range []string{"session_id", "content", "last_summarized_message_id", "created_at", "updated_at"} {
		if _, ok := got[key]; !ok {
			t.Errorf("missing BSON field %q in %v", key, got)
		}
	}
}

// Compile-time check that the provider can still be built with the public API.
var _ = func(c *mongodb.Client) {
	_ = NewMongoDBMemoryProvider(c, "s")
	_ = NewMongoDBMemoryProviderWithLimit(c, "s", 1)
}
