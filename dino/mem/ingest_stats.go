package mem

import (
	"sync"
	"time"
)

// IngestStats 是 ingest 后台任务的观测快照：累计计数 + 最近一次运行的耗时/
// 错误。进程内统计，重启清零；多次运行之间用 Runs 区分。
type IngestStats struct {
	LastRunAt      time.Time `json:"last_run_at"`
	LastDurationMS int64     `json:"last_duration_ms"`
	// Running 当前是否有一次运行尚未结束；长任务（大量会话抽取）可能持续数分钟，
	// UI 需要知道「没计数」是在跑而不是坏了。
	Running      bool      `json:"running"`
	RunningSince time.Time `json:"running_since,omitzero"`
	LastError    string    `json:"last_error,omitempty"`
	Runs         int64     `json:"runs"`
	// Ticks 循环触发次数（含未启用/未执行的 tick）；与 Runs 对照可区分
	// 「循环没跑」和「跑了但跳过」。
	Ticks           int64 `json:"ticks"`
	IntervalSeconds int64 `json:"interval_seconds"`
	// Sessions 最近一次运行扫描的会话数（累计在各 Runs 里）。
	Sessions int64 `json:"sessions"`
	// Batches 实际处理了增量批次的会话数（达到 min_new 的数量）。
	Batches int64 `json:"batches"`
	// Messages 交给 ingest 的消息条数（跳过 tool 角色之前）。
	Messages int64 `json:"messages"`
	// MemoriesAdded 实际写入的偏好/知识条数。
	MemoriesAdded int64 `json:"memories_added"`
	// LLMDisabled 因 LLM 不可用而跳过的会话数。
	LLMDisabled int64 `json:"llm_disabled"`
	// SessionErrors 单个会话处理失败的次数（不影响其它会话）。
	SessionErrors int64 `json:"session_errors"`
}

// IngestStatsRecorder 汇总一次 ingest 运行的计数。并发安全的读快照。
type IngestStatsRecorder struct {
	mu   sync.Mutex
	snap IngestStats
}

// NewIngestStatsRecorder 返回空记录器。
func NewIngestStatsRecorder() *IngestStatsRecorder {
	return &IngestStatsRecorder{}
}

// Snapshot 返回当前计数（值拷贝）。
func (r *IngestStatsRecorder) Snapshot() IngestStats {
	if r == nil {
		return IngestStats{}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.snap
}

// ingestRun 是一次运行的结果，record 时并入快照。
type ingestRun struct {
	at            time.Time
	duration      time.Duration
	err           error
	sessions      int64
	batches       int64
	messages      int64
	memoriesAdded int64
	llmDisabled   int64
	sessionErrors int64
}

// loopStarted 记录循环实际使用的间隔。
func (r *IngestStatsRecorder) loopStarted(interval time.Duration) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.snap.IntervalSeconds = int64(interval.Seconds())
	r.mu.Unlock()
}

// tick 记录一次循环触发（无论本轮是否真正执行）。
func (r *IngestStatsRecorder) tick() {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.snap.Ticks++
	r.mu.Unlock()
}

// begin 标记一次运行开始（长任务期间 Snapshot 也能看到进度）。
func (r *IngestStatsRecorder) begin(at time.Time) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.snap.Running = true
	r.snap.RunningSince = at
	r.mu.Unlock()
}

func (r *IngestStatsRecorder) record(run ingestRun) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	s := &r.snap
	s.Running = false
	s.RunningSince = time.Time{}
	s.Runs++
	s.LastRunAt = run.at
	s.LastDurationMS = run.duration.Milliseconds()
	s.LastError = ""
	if run.err != nil {
		s.LastError = run.err.Error()
	}
	s.Sessions = run.sessions
	s.Batches = run.batches
	s.Messages = run.messages
	s.MemoriesAdded = run.memoriesAdded
	s.LLMDisabled = run.llmDisabled
	s.SessionErrors = run.sessionErrors
}
