package mongomemory

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/types"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// fakeCollection implements mongoCollection with function hooks. Nil hooks
// behave like an empty collection: FindOne reports "not found", writes succeed.
type fakeCollection struct {
	findOne func(filters bson.M, out interface{}) error
	insert  func(data interface{}) error
	query   func(filters bson.M, sort []string, pageIndex, pageSize int64, out interface{}) (int64, error)
	update  func(filters bson.M, data bson.M) error
	remove  func(filters bson.M) error
}

var (
	errFakeNoDocument = errors.New("fake mongo: no document")
	testTime          = time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC)
)

func (f *fakeCollection) FindOne(_ context.Context, filters bson.M, out interface{}) error {
	if f.findOne != nil {
		return f.findOne(filters, out)
	}
	return errFakeNoDocument
}

func (f *fakeCollection) InsertOne(_ context.Context, data interface{}) (string, error) {
	if f.insert != nil {
		if err := f.insert(data); err != nil {
			return "", err
		}
	}
	return "fake-id", nil
}

func (f *fakeCollection) QueryByPaging(_ context.Context, filters bson.M, sort []string, pageIndex, pageSize int64, out interface{}) (int64, error) {
	if f.query != nil {
		return f.query(filters, sort, pageIndex, pageSize, out)
	}
	return 0, nil
}

func (f *fakeCollection) Update(_ context.Context, filters bson.M, data bson.M) error {
	if f.update != nil {
		return f.update(filters, data)
	}
	return nil
}

func (f *fakeCollection) DeleteAll(_ context.Context, filters bson.M) error {
	if f.remove != nil {
		return f.remove(filters)
	}
	return nil
}

type fakeMongoDB struct {
	cols map[string]*fakeCollection
}

func newFakeMongoDB() *fakeMongoDB {
	return &fakeMongoDB{cols: make(map[string]*fakeCollection)}
}

func (f *fakeMongoDB) Collection(name string) mongoCollection {
	return f.col(name)
}

// col returns the concrete fake collection so tests can install hooks.
func (f *fakeMongoDB) col(name string) *fakeCollection {
	c, ok := f.cols[name]
	if !ok {
		c = &fakeCollection{}
		f.cols[name] = c
	}
	return c
}

// fakeLLM is the minimal types.LLMProvider used by CompressMemory tests.
type fakeLLM struct {
	reply      string
	err        error
	calls      int
	lastPrompt string
}

func (f *fakeLLM) Chat(_ context.Context, messages []types.Message) (types.Message, error) {
	f.calls++
	if n := len(messages); n > 0 {
		f.lastPrompt = messages[n-1].Content
	}
	if f.err != nil {
		return types.Message{}, f.err
	}
	return types.Message{Role: "assistant", Content: f.reply}, nil
}

func (f *fakeLLM) ChatStream(context.Context, []types.Message) (<-chan types.StreamMessage, error) {
	return nil, errors.New("not implemented")
}

func (f *fakeLLM) ChatWithTools(ctx context.Context, messages []types.Message, _ []types.Tool) (types.Message, error) {
	return f.Chat(ctx, messages)
}

func (f *fakeLLM) ChatWithToolsStream(context.Context, []types.Message, []types.Tool) (<-chan types.StreamMessage, error) {
	return nil, errors.New("not implemented")
}

func (f *fakeLLM) GetModelName() string { return "fake" }

func (f *fakeLLM) GetModelMetadata() types.ModelMetadata { return types.ModelMetadata{Name: "fake"} }

// newFakeProvider builds a provider wired to the fake database.
func newFakeProvider(db mongoDatabase, sessionID string, maxHistory int) *MongoDBMemoryProvider {
	return &MongoDBMemoryProvider{
		db:                 db,
		sessionID:          sessionID,
		maxHistoryMessages: maxHistory,
		collectionName:     "chat_messages",
	}
}

func setQueryDocs(out interface{}, docs []MessageDocument) error {
	target, ok := out.(*[]MessageDocument)
	if !ok {
		return errors.New("fake mongo: unexpected query target")
	}
	*target = docs
	return nil
}

func TestFakeAddMessage(t *testing.T) {
	t.Parallel()

	db := newFakeMongoDB()
	var stored MessageDocument
	db.col("chat_messages").insert = func(data interface{}) error {
		stored = data.(MessageDocument)
		return nil
	}
	p := newFakeProvider(db, "s1", 100)

	msg := types.Message{
		Role:    "assistant",
		Content: "hello",
		Name:    "assistant-1",
		Parts:   []types.MessagePart{types.TextPart{Text: "part text"}},
	}
	if err := p.AddMessage(context.Background(), msg); err != nil {
		t.Fatalf("AddMessage: %v", err)
	}
	if stored.SessionID != "s1" || stored.Role != "assistant" || stored.Content != "hello" || stored.Name != "assistant-1" {
		t.Fatalf("stored document = %+v", stored)
	}
	if stored.Parts == "" {
		t.Fatal("parts were not serialized")
	}
	// Name is part of the tool-extras envelope, so extras must be encoded too.
	if stored.ToolExtras == "" {
		t.Fatal("tool extras were not encoded")
	}
	if stored.CreatedAt.IsZero() {
		t.Fatal("CreatedAt was not set")
	}

	db.col("chat_messages").insert = func(interface{}) error { return errors.New("insert boom") }
	if err := p.AddMessage(context.Background(), msg); err == nil {
		t.Fatal("AddMessage with failing insert = nil, want error")
	}
}

func TestFakeGetMessages(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("summary and chronological messages", func(t *testing.T) {
		db := newFakeMongoDB()
		db.col("chat_summaries").findOne = func(_ bson.M, out interface{}) error {
			out.(*SummaryDocument).Content = "earlier talk"
			return nil
		}
		docs := []MessageDocument{
			{Role: "assistant", Content: "newer"},
			{Role: "user", Content: "older", Name: "u1", Parts: `[{"type":"text","text":"p"}]`},
		}
		db.col("chat_messages").query = func(_ bson.M, _ []string, _, _ int64, out interface{}) (int64, error) {
			return int64(len(docs)), setQueryDocs(out, docs)
		}

		p := newFakeProvider(db, "s1", 100)
		got, err := p.GetMessages(ctx, 0)
		if err != nil {
			t.Fatalf("GetMessages: %v", err)
		}
		if len(got) != 3 {
			t.Fatalf("len(messages) = %d, want 3", len(got))
		}
		if got[0].Role != "system" || !strings.Contains(got[0].Content, "earlier talk") {
			t.Fatalf("summary message = %+v", got[0])
		}
		if got[1].Content != "older" || got[2].Content != "newer" {
			t.Fatalf("messages not chronological: %+v", got[1:])
		}
		if len(got[1].Parts) != 1 || got[1].Name != "u1" {
			t.Fatalf("parts/name not restored: %+v", got[1])
		}
	})

	t.Run("no summary when lookup fails", func(t *testing.T) {
		db := newFakeMongoDB()
		db.col("chat_messages").query = func(_ bson.M, _ []string, _, _ int64, out interface{}) (int64, error) {
			return 1, setQueryDocs(out, []MessageDocument{{Role: "user", Content: "only"}})
		}
		got, err := newFakeProvider(db, "s1", 100).GetMessages(ctx, 0)
		if err != nil {
			t.Fatalf("GetMessages: %v", err)
		}
		if len(got) != 1 || got[0].Content != "only" {
			t.Fatalf("messages = %+v", got)
		}
	})

	t.Run("query error propagates", func(t *testing.T) {
		db := newFakeMongoDB()
		db.col("chat_messages").query = func(bson.M, []string, int64, int64, interface{}) (int64, error) {
			return 0, errors.New("query boom")
		}
		if _, err := newFakeProvider(db, "s1", 100).GetMessages(ctx, 5); err == nil {
			t.Fatal("GetMessages = nil, want query error")
		}
	})

	t.Run("limit defaults", func(t *testing.T) {
		var pageSizes []int64
		db := newFakeMongoDB()
		db.col("chat_messages").query = func(_ bson.M, _ []string, _, pageSize int64, _ interface{}) (int64, error) {
			pageSizes = append(pageSizes, pageSize)
			return 0, nil
		}
		p := newFakeProvider(db, "s1", 100)
		if _, err := p.GetMessages(ctx, -1); err != nil {
			t.Fatal(err)
		}
		p.maxHistoryMessages = 0
		if _, err := p.GetMessages(ctx, 0); err != nil {
			t.Fatal(err)
		}
		if len(pageSizes) != 2 || pageSizes[0] != 100 || pageSizes[1] != 1000 {
			t.Fatalf("page sizes = %v, want [100 1000]", pageSizes)
		}
	})
}

func TestFakeLoadMemoryVariablesAndHistory(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	db := newFakeMongoDB()
	db.col("chat_messages").query = func(_ bson.M, _ []string, _, _ int64, out interface{}) (int64, error) {
		return 1, setQueryDocs(out, []MessageDocument{{Role: "user", Content: "hi"}})
	}
	p := newFakeProvider(db, "s1", 10)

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

	db.col("chat_messages").query = func(bson.M, []string, int64, int64, interface{}) (int64, error) {
		return 0, errors.New("query boom")
	}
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
	db := newFakeMongoDB()
	var docs []MessageDocument
	db.col("chat_messages").insert = func(data interface{}) error {
		docs = append(docs, data.(MessageDocument))
		return nil
	}
	p := newFakeProvider(db, "s1", 100)

	input := map[string]interface{}{
		"input": "question",
		"role":  "user",
		"parts": []types.MessagePart{types.TextPart{Text: "q"}},
	}
	output := map[string]interface{}{"output": "answer"}
	if err := p.SaveContext(ctx, input, output); err != nil {
		t.Fatalf("SaveContext: %v", err)
	}
	if len(docs) != 2 {
		t.Fatalf("inserted %d docs, want 2", len(docs))
	}
	if docs[0].Role != "user" || docs[0].Content != "question" || docs[0].Parts == "" {
		t.Fatalf("input doc = %+v", docs[0])
	}
	if docs[1].Role != "assistant" || docs[1].Content != "answer" {
		t.Fatalf("output doc = %+v", docs[1])
	}

	db.col("chat_messages").insert = func(interface{}) error { return errors.New("insert boom") }
	if err := p.SaveContext(ctx, map[string]interface{}{"input": "x"}, nil); err == nil {
		t.Fatal("SaveContext with failing insert = nil, want error")
	}
}

func TestFakeClearAndStoredMessageCount(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	db := newFakeMongoDB()
	var filter bson.M
	db.col("chat_messages").remove = func(f bson.M) error {
		filter = f
		return nil
	}
	db.col("chat_messages").query = func(_ bson.M, _ []string, pageIndex, pageSize int64, _ interface{}) (int64, error) {
		if pageIndex != 1 || pageSize != 1 {
			return 0, errors.New("StoredMessageCount should page by 1")
		}
		return 7, nil
	}
	p := newFakeProvider(db, "s1", 100)

	if err := p.Clear(ctx); err != nil {
		t.Fatalf("Clear: %v", err)
	}
	if filter["session_id"] != "s1" {
		t.Fatalf("delete filter = %v", filter)
	}
	n, err := p.StoredMessageCount(ctx)
	if err != nil || n != 7 {
		t.Fatalf("StoredMessageCount = %d, %v; want 7", n, err)
	}

	db.col("chat_messages").remove = func(bson.M) error { return errors.New("delete boom") }
	if err := p.Clear(ctx); err == nil {
		t.Fatal("Clear = nil, want error")
	}
	db.col("chat_messages").query = func(bson.M, []string, int64, int64, interface{}) (int64, error) {
		return 0, errors.New("count boom")
	}
	if _, err := p.StoredMessageCount(ctx); err == nil {
		t.Fatal("StoredMessageCount = nil, want error")
	}
}

func TestFakeCompressMemoryInsertsSummary(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	db := newFakeMongoDB()
	docs := []MessageDocument{
		{ID: primitive.NewObjectID(), Role: "user", Content: "m0"},
		{ID: primitive.NewObjectID(), Role: "assistant", Content: "m1"},
		{ID: primitive.NewObjectID(), Role: "user", Content: "m2"},
	}
	db.col("chat_messages").query = func(_ bson.M, sort []string, _, pageSize int64, out interface{}) (int64, error) {
		if len(sort) != 1 || sort[0] != "created_at" || pageSize != 10000 {
			return 0, errors.New("unexpected compression query")
		}
		return int64(len(docs)), setQueryDocs(out, docs)
	}
	var inserted SummaryDocument
	db.col("chat_summaries").insert = func(data interface{}) error {
		inserted = data.(SummaryDocument)
		return nil
	}
	llm := &fakeLLM{reply: "summary text"}
	p := newFakeProvider(db, "s1", 100)

	if err := p.CompressMemory(ctx, llm, 1); err != nil {
		t.Fatalf("CompressMemory: %v", err)
	}
	if llm.calls != 1 {
		t.Fatalf("llm calls = %d, want 1", llm.calls)
	}
	// Two oldest messages are summarized, the newest stays raw.
	if !strings.Contains(llm.lastPrompt, "user: m0") || !strings.Contains(llm.lastPrompt, "assistant: m1") {
		t.Fatalf("prompt = %q", llm.lastPrompt)
	}
	if strings.Contains(llm.lastPrompt, "m2") {
		t.Fatalf("prompt should not include the raw window: %q", llm.lastPrompt)
	}
	if !strings.Contains(llm.lastPrompt, "Please provide a concise summary") {
		t.Fatalf("first summary prompt = %q", llm.lastPrompt)
	}
	if inserted.SessionID != "s1" || inserted.Content != "summary text" {
		t.Fatalf("inserted summary = %+v", inserted)
	}
	if inserted.LastSummarizedMessageID != docs[1].ID {
		t.Fatalf("last summarized id = %v, want %v", inserted.LastSummarizedMessageID, docs[1].ID)
	}
}

func TestFakeCompressMemoryUpdatesExistingSummary(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	db := newFakeMongoDB()
	lastID := primitive.NewObjectID()
	summaryID := primitive.NewObjectID()
	db.col("chat_summaries").findOne = func(_ bson.M, out interface{}) error {
		*out.(*SummaryDocument) = SummaryDocument{ID: summaryID, Content: "old summary", LastSummarizedMessageID: lastID}
		return nil
	}
	db.col("chat_messages").findOne = func(filters bson.M, out interface{}) error {
		if filters["_id"] != lastID {
			return errors.New("unexpected last-message lookup")
		}
		out.(*MessageDocument).CreatedAt = testTime
		return nil
	}
	var queryFilter bson.M
	db.col("chat_messages").query = func(filters bson.M, _ []string, _, _ int64, out interface{}) (int64, error) {
		queryFilter = filters
		return 2, setQueryDocs(out, []MessageDocument{
			{ID: primitive.NewObjectID(), Role: "user", Content: "a"},
			{ID: primitive.NewObjectID(), Role: "user", Content: "b"},
		})
	}
	var updateFilter, updateData bson.M
	db.col("chat_summaries").update = func(filters bson.M, data bson.M) error {
		updateFilter, updateData = filters, data
		return nil
	}
	llm := &fakeLLM{reply: "merged summary"}
	p := newFakeProvider(db, "s1", 100)

	if err := p.CompressMemory(ctx, llm, 1); err != nil {
		t.Fatalf("CompressMemory: %v", err)
	}
	if !strings.Contains(llm.lastPrompt, "Current summary of conversation") || !strings.Contains(llm.lastPrompt, "old summary") {
		t.Fatalf("prompt = %q", llm.lastPrompt)
	}
	createdFilter, ok := queryFilter["created_at"].(bson.M)
	if !ok || createdFilter["$gt"] != testTime {
		t.Fatalf("query filter = %v", queryFilter)
	}
	if updateFilter["_id"] != summaryID {
		t.Fatalf("update filter = %v", updateFilter)
	}
	if updateData["content"] != "merged summary" {
		t.Fatalf("update data = %v", updateData)
	}
	if _, ok := updateData["last_summarized_message_id"]; !ok {
		t.Fatalf("update data missing last_summarized_message_id: %v", updateData)
	}
}

func TestFakeCompressMemoryNoopAndErrors(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	llm := &fakeLLM{reply: "unused"}

	t.Run("few messages", func(t *testing.T) {
		db := newFakeMongoDB()
		db.col("chat_messages").query = func(_ bson.M, _ []string, _, _ int64, out interface{}) (int64, error) {
			return 1, setQueryDocs(out, []MessageDocument{{Role: "user", Content: "only"}})
		}
		if err := newFakeProvider(db, "s1", 100).CompressMemory(ctx, llm, 5); err != nil {
			t.Fatalf("CompressMemory: %v", err)
		}
		if llm.calls != 0 {
			t.Fatalf("llm calls = %d, want 0", llm.calls)
		}
	})

	t.Run("query error", func(t *testing.T) {
		db := newFakeMongoDB()
		db.col("chat_messages").query = func(bson.M, []string, int64, int64, interface{}) (int64, error) {
			return 0, errors.New("query boom")
		}
		if err := newFakeProvider(db, "s1", 100).CompressMemory(ctx, llm, 0); err == nil {
			t.Fatal("CompressMemory = nil, want query error")
		}
	})

	t.Run("llm error", func(t *testing.T) {
		db := newFakeMongoDB()
		db.col("chat_messages").query = func(_ bson.M, _ []string, _, _ int64, out interface{}) (int64, error) {
			return 2, setQueryDocs(out, []MessageDocument{{Role: "user"}, {Role: "user"}})
		}
		failing := &fakeLLM{err: errors.New("llm boom")}
		err := newFakeProvider(db, "s1", 100).CompressMemory(ctx, failing, 0)
		if err == nil || !strings.Contains(err.Error(), "failed to generate memory summary") {
			t.Fatalf("CompressMemory error = %v", err)
		}
	})

	t.Run("summary insert error", func(t *testing.T) {
		db := newFakeMongoDB()
		db.col("chat_messages").query = func(_ bson.M, _ []string, _, _ int64, out interface{}) (int64, error) {
			return 2, setQueryDocs(out, []MessageDocument{{Role: "user"}, {Role: "user"}})
		}
		db.col("chat_summaries").insert = func(interface{}) error { return errors.New("insert boom") }
		if err := newFakeProvider(db, "s1", 100).CompressMemory(ctx, &fakeLLM{reply: "s"}, 0); err == nil {
			t.Fatal("CompressMemory = nil, want insert error")
		}
	})

	t.Run("summary update error", func(t *testing.T) {
		db := newFakeMongoDB()
		db.col("chat_summaries").findOne = func(_ bson.M, out interface{}) error {
			*out.(*SummaryDocument) = SummaryDocument{ID: primitive.NewObjectID(), Content: "old"}
			return nil
		}
		db.col("chat_messages").query = func(_ bson.M, _ []string, _, _ int64, out interface{}) (int64, error) {
			return 2, setQueryDocs(out, []MessageDocument{{Role: "user"}, {Role: "user"}})
		}
		db.col("chat_summaries").update = func(bson.M, bson.M) error { return errors.New("update boom") }
		if err := newFakeProvider(db, "s1", 100).CompressMemory(ctx, &fakeLLM{reply: "s"}, 0); err == nil {
			t.Fatal("CompressMemory = nil, want update error")
		}
	})
}
