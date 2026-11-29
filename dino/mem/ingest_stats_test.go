package mem

import (
	"errors"
	"testing"
	"time"
)

func TestIngestStatsRecorderSnapshot(t *testing.T) {
	r := NewIngestStatsRecorder()
	if got := r.Snapshot(); got.Runs != 0 {
		t.Fatalf("fresh snapshot = %+v", got)
	}
	now := time.Now()
	r.loopStarted(2 * time.Minute)
	r.tick()
	r.tick()
	if got := r.Snapshot(); got.Ticks != 2 || got.IntervalSeconds != 120 {
		t.Fatalf("loop stats = %+v", got)
	}
	r.begin(now)
	if got := r.Snapshot(); !got.Running || got.RunningSince.IsZero() {
		t.Fatalf("running snapshot = %+v", got)
	}
	r.record(ingestRun{
		at: now, duration: 1500 * time.Millisecond,
		sessions: 3, batches: 2, messages: 5, memoriesAdded: 1,
		llmDisabled: 1, sessionErrors: 1,
	})
	got := r.Snapshot()
	if got.Runs != 1 || got.LastRunAt.IsZero() || got.LastDurationMS != 1500 ||
		got.Sessions != 3 || got.Batches != 2 || got.Messages != 5 ||
		got.MemoriesAdded != 1 || got.LLMDisabled != 1 || got.SessionErrors != 1 ||
		got.LastError != "" || got.Running || !got.RunningSince.IsZero() {
		t.Fatalf("snapshot = %+v", got)
	}

	// 下一次运行覆盖「最近一次」的计数，并记录错误。
	r.record(ingestRun{at: now.Add(time.Minute), err: errors.New("boom")})
	got = r.Snapshot()
	if got.Runs != 2 || got.LastError != "boom" || got.Sessions != 0 || got.MemoriesAdded != 0 {
		t.Fatalf("second snapshot = %+v", got)
	}

	if got := (*IngestStatsRecorder)(nil).Snapshot(); got.Runs != 0 {
		t.Fatalf("nil recorder snapshot = %+v", got)
	}
}
