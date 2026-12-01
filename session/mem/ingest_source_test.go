package mem

import (
	"context"
	"log/slog"
	"testing"

	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/session/chatstore"
)

type fakeIngestSource struct {
	sessions []string
	rows     []IngestRow
	cursor   int64
	set      int64
	user     string
}

func (f *fakeIngestSource) Sessions(context.Context) ([]string, error)    { return f.sessions, nil }
func (f *fakeIngestSource) Cursor(context.Context, string) (int64, error) { return f.cursor, nil }
func (f *fakeIngestSource) SetCursor(_ context.Context, _ string, seq int64) error {
	f.set = seq
	return nil
}
func (f *fakeIngestSource) Batch(_ context.Context, _ string, afterSeq int64, limit int) ([]IngestRow, error) {
	out := make([]IngestRow, 0, len(f.rows))
	for _, r := range f.rows {
		if r.Seq > afterSeq && len(out) < limit {
			out = append(out, r)
		}
	}
	return out, nil
}
func (f *fakeIngestSource) UserID(context.Context, string) string         { return f.user }
func (f *fakeIngestSource) IncStat(context.Context, string, string) error { return nil }

// fakeExtractLLM 返回一条可写入的知识。
type fakeExtractLLM struct{ noopLLM }

func (fakeExtractLLM) Chat(context.Context, []types.Message) (types.Message, error) {
	return types.Message{Role: "assistant", Content: "该项目使用 Go 与 SQLite\tproject\tlang:go"}, nil
}

// TestRunIngestOnceUsesHostSource 验证宿主数据源替掉默认 chatstore：
// 会话来自 Source、批量为 minNew 条、游标写回、抽取结果落库。
func TestRunIngestOnceUsesHostSource(t *testing.T) {
	dir := testPersistDir(t)
	src := &fakeIngestSource{
		sessions: []string{"s1"},
		user:     "u1",
		rows: []IngestRow{
			{Seq: 1, Role: "user", Content: "我们项目使用 Go 和 SQLite 做持久化"},
			{Seq: 2, Role: "assistant", Content: "明白，Go + SQLite"},
		},
	}
	stats := NewIngestStatsRecorder()
	err := runIngestOnce(context.Background(), slog.Default(),
		func(context.Context, IngestRuntime) (types.LLMProvider, error) { return fakeExtractLLM{}, nil },
		dir, chatstore.DefaultSharedDBFile, 50, 2,
		IngestRuntime{ContentFilter: IngestContentFilter{EnableContentFilter: false}},
		src, stats)
	if err != nil {
		t.Fatalf("runIngestOnce: %v", err)
	}
	if src.set != 2 {
		t.Fatalf("cursor = %d, want 2", src.set)
	}
	snap := stats.Snapshot()
	if snap.Runs != 1 || snap.Sessions != 1 || snap.Batches != 1 || snap.Messages != 2 || snap.MemoriesAdded != 1 {
		t.Fatalf("stats = %+v", snap)
	}
	mgr, err := SharedSQLiteManager(dir, chatstore.DefaultSharedDBFile)
	if err != nil || mgr == nil {
		t.Fatalf("manager: %v", err)
	}
	memStats, err := mgr.GetStats(context.Background(), "u1")
	if err != nil {
		t.Fatalf("GetStats: %v", err)
	}
	if memStats.KnowledgeCount == 0 {
		t.Fatal("extracted knowledge was not persisted")
	}
}

// TestRunIngestOnceSkipsTinyBatch 少于 min_new 时既不调 LLM 也不推进游标。
func TestRunIngestOnceSkipsTinyBatch(t *testing.T) {
	dir := testPersistDir(t)
	src := &fakeIngestSource{sessions: []string{"s1"}, user: "u1", rows: []IngestRow{{Seq: 1, Role: "user", Content: "hi"}}}
	stats := NewIngestStatsRecorder()
	err := runIngestOnce(context.Background(), slog.Default(),
		func(context.Context, IngestRuntime) (types.LLMProvider, error) {
			return fakeExtractLLM{}, nil
		},
		dir, chatstore.DefaultSharedDBFile, 50, 2,
		IngestRuntime{ContentFilter: IngestContentFilter{EnableContentFilter: false}},
		src, stats)
	if err != nil {
		t.Fatalf("runIngestOnce: %v", err)
	}
	if src.set != 0 {
		t.Fatalf("cursor advanced to %d on a skipped batch", src.set)
	}
	if snap := stats.Snapshot(); snap.Sessions != 1 || snap.Batches != 0 {
		t.Fatalf("stats = %+v", snap)
	}
}
