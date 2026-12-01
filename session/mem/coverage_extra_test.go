package mem

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/pkg/memkit"
	"github.com/xichan96/cortex/session/chatstore"
)

// ---------- ingest backend ----------

func TestSQLiteBackendMethods(t *testing.T) {
	dir := testPersistDir(t)
	backend, chatDB, err := newIngestBackend(dir, chatstore.DefaultSharedDBFile, nil)
	if err != nil || chatDB == nil {
		t.Fatalf("newIngestBackend: %v", err)
	}
	defer func() { _ = chatDB.Close() }()
	ctx := context.Background()

	for _, row := range []struct{ sid, role, content string }{
		{"s1", "user", "hello"},
		{"s1", "assistant", "hi"},
		{"s2", "user", "other"},
	} {
		if _, err := chatDB.ExecContext(ctx,
			`INSERT INTO messages (session_id, role, content) VALUES (?, ?, ?)`,
			row.sid, row.role, row.content); err != nil {
			t.Fatalf("insert: %v", err)
		}
	}

	sessions, err := backend.sessions(ctx)
	if err != nil {
		t.Fatalf("sessions: %v", err)
	}
	if len(sessions) != 2 {
		t.Fatalf("sessions = %v", sessions)
	}
	cursor, err := backend.cursor(ctx, "s1")
	if err != nil || cursor != 0 {
		t.Fatalf("initial cursor = %d, %v", cursor, err)
	}
	batch, err := backend.batch(ctx, "s1", 0, 10)
	if err != nil || len(batch) != 2 {
		t.Fatalf("batch = %+v, %v", batch, err)
	}
	if batch[0].Role != "user" || batch[0].Content != "hello" {
		t.Fatalf("batch[0] = %+v", batch[0])
	}
	if err := backend.setCursor(ctx, "s1", batch[len(batch)-1].Seq); err != nil {
		t.Fatalf("setCursor: %v", err)
	}
	if cursor, err := backend.cursor(ctx, "s1"); err != nil || cursor != batch[len(batch)-1].Seq {
		t.Fatalf("cursor after set = %d, %v", cursor, err)
	}
	if uid := backend.userID(ctx, "s1"); uid != "s1" {
		t.Fatalf("userID fallback = %q", uid)
	}
	if err := backend.incStat(ctx, "s1", "rule"); err != nil {
		t.Fatalf("incStat: %v", err)
	}
}

func TestNewIngestBackendError(t *testing.T) {
	file := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, db, err := newIngestBackend(file, "shared.db", nil); err == nil || db != nil {
		t.Fatalf("expected error, got %v", err)
	}
}

// errSource is a programmable IngestSource.
type errSource struct {
	mu       sync.Mutex
	sessions []string
	rows     []IngestRow
	cursor   int64
	user     string
	statHits int

	sessErr   error
	cursorErr error
	batchErr  error
	setErr    error
	statErr   error
}

func (s *errSource) Sessions(context.Context) ([]string, error) { return s.sessions, s.sessErr }
func (s *errSource) Cursor(context.Context, string) (int64, error) {
	return s.cursor, s.cursorErr
}
func (s *errSource) SetCursor(_ context.Context, _ string, seq int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.setErr == nil {
		s.cursor = seq
	}
	return s.setErr
}
func (s *errSource) Batch(_ context.Context, _ string, afterSeq int64, limit int) ([]IngestRow, error) {
	if s.batchErr != nil {
		return nil, s.batchErr
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]IngestRow, 0, len(s.rows))
	for _, r := range s.rows {
		if r.Seq > afterSeq && len(out) < limit {
			out = append(out, r)
		}
	}
	return out, nil
}
func (s *errSource) UserID(context.Context, string) string { return s.user }
func (s *errSource) IncStat(context.Context, string, string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.statHits++
	return s.statErr
}

type captureLLM struct {
	noopLLM
	mu    sync.Mutex
	msgs  []types.Message
	reply string
	err   error
}

func (l *captureLLM) Chat(_ context.Context, msgs []types.Message) (types.Message, error) {
	l.mu.Lock()
	l.msgs = append(l.msgs, msgs...)
	l.mu.Unlock()
	if l.err != nil {
		return types.Message{}, l.err
	}
	return types.Message{Role: "assistant", Content: l.reply}, nil
}

func (l *captureLLM) transcript() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.msgs) == 0 {
		return ""
	}
	return l.msgs[len(l.msgs)-1].Content
}

func runWithSource(t *testing.T, src IngestSource, llm types.LLMProvider, rt IngestRuntime, minNew, batch int) (error, *IngestStatsRecorder) {
	t.Helper()
	dir := testPersistDir(t)
	stats := NewIngestStatsRecorder()
	err := runIngestOnce(context.Background(), slog.Default(),
		func(context.Context, IngestRuntime) (types.LLMProvider, error) { return llm, nil },
		dir, chatstore.DefaultSharedDBFile, batch, minNew, rt, src, stats)
	return err, stats
}

func TestRunIngestOnceErrorPaths(t *testing.T) {
	rt := IngestRuntime{ContentFilter: IngestContentFilter{}}

	t.Run("sessions error", func(t *testing.T) {
		src := &errSource{sessErr: errors.New("list failed")}
		err, stats := runWithSource(t, src, &captureLLM{}, rt, 1, 10)
		if err == nil {
			t.Fatal("expected sessions error")
		}
		if snap := stats.Snapshot(); snap.LastError == "" || snap.Runs != 1 {
			t.Fatalf("stats = %+v", snap)
		}
	})

	t.Run("cursor error", func(t *testing.T) {
		src := &errSource{sessions: []string{"s1"}, user: "u1", cursorErr: errors.New("cursor")}
		_, stats := runWithSource(t, src, &captureLLM{}, rt, 1, 10)
		if snap := stats.Snapshot(); snap.SessionErrors != 1 || snap.Batches != 0 {
			t.Fatalf("stats = %+v", snap)
		}
	})

	t.Run("batch error", func(t *testing.T) {
		src := &errSource{sessions: []string{"s1"}, user: "u1", batchErr: errors.New("batch")}
		_, stats := runWithSource(t, src, &captureLLM{}, rt, 1, 10)
		if snap := stats.Snapshot(); snap.SessionErrors != 1 {
			t.Fatalf("stats = %+v", snap)
		}
	})

	t.Run("llm unavailable", func(t *testing.T) {
		src := &errSource{sessions: []string{"s1"}, user: "u1", rows: []IngestRow{{Seq: 1, Role: "user", Content: "hello"}}}
		dir := testPersistDir(t)
		stats := NewIngestStatsRecorder()
		err := runIngestOnce(context.Background(), slog.Default(),
			func(context.Context, IngestRuntime) (types.LLMProvider, error) { return nil, errors.New("no llm") },
			dir, chatstore.DefaultSharedDBFile, 10, 1, rt, src, stats)
		if err != nil {
			t.Fatalf("runIngestOnce: %v", err)
		}
		if snap := stats.Snapshot(); snap.LLMDisabled != 1 || snap.Batches != 1 {
			t.Fatalf("stats = %+v", snap)
		}
	})

	t.Run("extract error", func(t *testing.T) {
		src := &errSource{sessions: []string{"s1"}, user: "u1", rows: []IngestRow{{Seq: 1, Role: "user", Content: "hello"}}}
		_, stats := runWithSource(t, src, &captureLLM{err: errors.New("llm down")}, rt, 1, 10)
		if snap := stats.Snapshot(); snap.SessionErrors != 1 || snap.Batches != 1 {
			t.Fatalf("stats = %+v", snap)
		}
	})

	t.Run("set cursor error", func(t *testing.T) {
		src := &errSource{
			sessions: []string{"s1"}, user: "u1", setErr: errors.New("cursor write"),
			rows: []IngestRow{{Seq: 1, Role: "user", Content: "durable fact"}},
		}
		_, stats := runWithSource(t, src, &captureLLM{reply: "事实\tproject\t"}, rt, 1, 10)
		if snap := stats.Snapshot(); snap.SessionErrors != 1 {
			t.Fatalf("stats = %+v", snap)
		}
	})

	t.Run("cancelled context", func(t *testing.T) {
		// More sessions than workers guarantees the send loop reaches the
		// cancelled ctx case even if a worker consumes the first item.
		sessions := make([]string, ingestSessionWorkers+6)
		for i := range sessions {
			sessions[i] = "s"
		}
		src := &errSource{sessions: sessions, user: "u1"}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		dir := testPersistDir(t)
		stats := NewIngestStatsRecorder()
		err := runIngestOnce(ctx, slog.Default(),
			func(context.Context, IngestRuntime) (types.LLMProvider, error) { return &captureLLM{}, nil },
			dir, chatstore.DefaultSharedDBFile, 10, 1, rt, src, stats)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	})
}

func TestRunIngestOnceRuleCountOnly(t *testing.T) {
	src := &errSource{
		sessions: []string{"s1"}, user: "u1",
		rows: []IngestRow{{Seq: 1, Role: "user", Content: "we use sqlite"}},
	}
	llm := &captureLLM{}
	rt := IngestRuntime{
		Rules: []IngestRule{{Name: "", Action: "count_only", PhrasesAny: []string{"sqlite"}}},
	}
	_, stats := runWithSource(t, src, llm, rt, 1, 10)
	snap := stats.Snapshot()
	if snap.Batches != 1 || snap.MemoriesAdded != 0 {
		t.Fatalf("stats = %+v", snap)
	}
	if src.statHits != 1 {
		t.Fatalf("stat hits = %d, want 1 (unnamed rule)", src.statHits)
	}
	if src.cursor != 1 {
		t.Fatalf("cursor = %d, want 1", src.cursor)
	}
	if got := llm.transcript(); got != "" {
		t.Fatalf("count_only must not call the LLM, got %q", got)
	}
}

func TestRunIngestOnceTranscriptShapeAndCategories(t *testing.T) {
	src := &errSource{
		sessions: []string{"s1"}, user: "u1",
		rows: []IngestRow{
			{Seq: 1, Role: "USER", Content: "Input: use api_key=sk-super-secret now"},
			{Seq: 2, Role: "tool", Content: "tool noise must be skipped"},
			{Seq: 3, Role: "assistant", Content: "ok"},
		},
	}
	llm := &captureLLM{reply: strings.Join([]string{
		"喜欢 Go 语言\tuser\tlang:go",
		"回答要短\tfeedback\t",
		"项目使用 SQLite\tproject\tlang:sqlite",
		"https://example.com/docs\treference\turl:docs",
		"未知分类回退\tbogus\t",
		"\tproject\t",
	}, "\n")}
	dir := testPersistDir(t)
	stats := NewIngestStatsRecorder()
	err := runIngestOnce(context.Background(), slog.Default(),
		func(context.Context, IngestRuntime) (types.LLMProvider, error) { return llm, nil },
		dir, chatstore.DefaultSharedDBFile, 10, 1,
		IngestRuntime{ContentFilter: IngestContentFilter{EnableContentFilter: false}}, src, stats)
	if err != nil {
		t.Fatalf("runIngestOnce: %v", err)
	}
	transcript := llm.transcript()
	if strings.Contains(transcript, "tool noise") {
		t.Fatalf("tool row leaked into transcript: %q", transcript)
	}
	if strings.Contains(transcript, "Input: ") {
		t.Fatalf("input prefix not stripped: %q", transcript)
	}
	if strings.Contains(transcript, "sk-super-secret") || !strings.Contains(transcript, "[REDACTED_SECRET]") {
		t.Fatalf("secret not redacted: %q", transcript)
	}
	if !strings.Contains(transcript, "user: use ") || !strings.Contains(transcript, "assistant: ok") {
		t.Fatalf("roles not normalized: %q", transcript)
	}

	mgr, err := SharedSQLiteManager(dir, chatstore.DefaultSharedDBFile)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	prefs, err := mgr.GetUserPreferences(ctx, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if len(prefs) < 2 {
		t.Fatalf("preferences = %+v", prefs)
	}
	items, err := mgr.SearchKnowledge(ctx, "u1", "", 50)
	if err != nil {
		t.Fatal(err)
	}
	// project + reference + unknown-category fallback; the empty content is skipped.
	if len(items) < 3 {
		t.Fatalf("knowledge = %+v", items)
	}
	if snap := stats.Snapshot(); snap.MemoriesAdded < 5 {
		t.Fatalf("stats = %+v", snap)
	}
}

func TestRunIngestOncePrefKeyTruncation(t *testing.T) {
	long := strings.Repeat("长", 150) + "\nsecond line"
	src := &errSource{
		sessions: []string{"s1"}, user: "u1",
		rows: []IngestRow{{Seq: 1, Role: "user", Content: "x"}},
	}
	llm := &captureLLM{reply: long + "\tuser\t"}
	dir := testPersistDir(t)
	stats := NewIngestStatsRecorder()
	if err := runIngestOnce(context.Background(), slog.Default(),
		func(context.Context, IngestRuntime) (types.LLMProvider, error) { return llm, nil },
		dir, chatstore.DefaultSharedDBFile, 10, 1, IngestRuntime{}, src, stats); err != nil {
		t.Fatal(err)
	}
	mgr, err := SharedSQLiteManager(dir, chatstore.DefaultSharedDBFile)
	if err != nil {
		t.Fatal(err)
	}
	prefs, err := mgr.GetUserPreferences(context.Background(), "u1")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for key := range prefs {
		if strings.Contains(key, "\n") {
			t.Fatalf("preference key contains newline: %q", key)
		}
		if len([]rune(key)) > 100 {
			t.Fatalf("preference key too long: %d runes", len([]rune(key)))
		}
		found = true
	}
	if !found {
		t.Fatal("no preference recorded")
	}
}

func TestRunIngestOnceFiltersAndRedactsContent(t *testing.T) {
	src := &errSource{
		sessions: []string{"s1"}, user: "u1",
		rows: []IngestRow{{Seq: 1, Role: "user", Content: "x"}},
	}
	llm := &captureLLM{reply: "token=abc123secret\treference\t\nok\tproject\t\nbase /api/v1 endpoint\tproject\t"}
	dir := testPersistDir(t)
	stats := NewIngestStatsRecorder()
	rt := IngestRuntime{ContentFilter: IngestContentFilter{EnableContentFilter: true, MinContentLength: 15}}
	if err := runIngestOnce(context.Background(), slog.Default(),
		func(context.Context, IngestRuntime) (types.LLMProvider, error) { return llm, nil },
		dir, chatstore.DefaultSharedDBFile, 10, 1, rt, src, stats); err != nil {
		t.Fatal(err)
	}
	mgr, _ := SharedSQLiteManager(dir, chatstore.DefaultSharedDBFile)
	items, err := mgr.SearchKnowledge(context.Background(), "u1", "", 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range items {
		if strings.Contains(it.Value, "abc123secret") {
			t.Fatalf("secret stored unredacted: %+v", it)
		}
		if it.Value == "ok" {
			t.Fatalf("trivial content stored: %+v", it)
		}
	}
	if len(items) == 0 {
		t.Fatal("technical content was not stored")
	}
}

func TestContainsTechSignalBranches(t *testing.T) {
	cases := map[string]string{
		"visit https://x":  "url",
		"localhost:8080":   "url",
		"example.dev":      "domain",
		"a/b/c":            "path",
		"/etc":             "path",
		"v1.2":             "version",
		"gitlab.com/x":     "git",
		"snake_case_id":    "identifier",
		"abc123":           "alphanum",
		"plain words here": "",
		"ab-cd":            "identifier",
	}
	for in, want := range cases {
		if got := containsTechSignal(in); got != want {
			t.Fatalf("containsTechSignal(%q) = %q, want %q", in, got, want)
		}
	}
	if containsTechSignal("ok") != "" {
		t.Fatal("short plain word has a signal")
	}
}

func TestIsValidMemoryItemBranches(t *testing.T) {
	disabled := IngestContentFilter{}
	if !isValidMemoryItem(IngestExtractItem{Content: "x"}, disabled) {
		t.Fatal("filter disabled must accept everything")
	}
	f := IngestContentFilter{EnableContentFilter: true}
	if isValidMemoryItem(IngestExtractItem{Content: "   "}, f) {
		t.Fatal("blank content must be rejected")
	}
	if isValidMemoryItem(IngestExtractItem{Content: "thanks"}, f) {
		t.Fatal("default trivial phrase must be rejected")
	}
	if isValidMemoryItem(IngestExtractItem{Content: "short"}, f) {
		t.Fatal("short non-technical content must be rejected")
	}
	if !isValidMemoryItem(IngestExtractItem{Content: "short v1.2"}, f) {
		t.Fatal("short technical content must pass")
	}
	if !isValidMemoryItem(IngestExtractItem{Content: strings.Repeat("长", 20)}, f) {
		t.Fatal("long content must pass")
	}
	custom := IngestContentFilter{EnableContentFilter: true, TrivialPhrases: []string{"nope"}, MinContentLength: 4}
	if isValidMemoryItem(IngestExtractItem{Content: "NOPE"}, custom) {
		t.Fatal("custom trivial phrase must match case-insensitively")
	}
}

func TestExtractKnowledgeItemsNilContextAndExtra(t *testing.T) {
	llm := &captureLLM{reply: "END"}
	items, err := extractKnowledgeItems(nil, llm, "transcript", "extra policy")
	if err != nil || len(items) != 0 {
		t.Fatalf("items = %+v, %v", items, err)
	}
	//nolint:staticcheck // deliberately nil context to exercise the fallback
	if got := llm.transcript(); !strings.Contains(got, "Transcript:\ntranscript") {
		t.Fatalf("transcript not sent: %q", got)
	}
	llm.mu.Lock()
	sys := llm.msgs[0].Content
	llm.mu.Unlock()
	if !strings.Contains(sys, "Additional policy:\nextra policy") {
		t.Fatalf("system extra missing: %q", sys)
	}
}

// ---------- user.go ----------

func TestUserIDHelpers(t *testing.T) {
	if got := ResolveUserID("explicit", "default"); got != "explicit" {
		t.Fatalf("explicit = %q", got)
	}
	if got := ResolveUserID("", "configured"); got != "configured" {
		t.Fatalf("configured = %q", got)
	}
	if got := ResolveUserID("", ""); got != defaultUserIDFallback {
		t.Fatalf("fallback = %q", got)
	}

	dir := testPersistDir(t)
	mgr, err := SharedSQLiteManager(dir, chatstore.DefaultSharedDBFile)
	if err != nil {
		t.Fatal(err)
	}
	db, err := mgrDB(context.Background(), mgr)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if got := UserIDForSession(ctx, db, "unknown"); got != "unknown" {
		t.Fatalf("fallback = %q", got)
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO metadata (session_id, key, value) VALUES ('s1', 'user_id', 'alice')`); err != nil {
		t.Fatal(err)
	}
	if got := UserIDForSession(ctx, db, "s1"); got != "alice" {
		t.Fatalf("metadata user = %q", got)
	}
}

// ---------- loop.go ----------

func TestRunIngestLoopEarlyReturns(t *testing.T) {
	validStart := func() (string, string, time.Duration, error) { return "", "", 0, nil }
	validTick := func() (bool, int, int, IngestRuntime) { return false, 0, 0, IngestRuntime{} }
	validLLM := func(context.Context, IngestRuntime) (types.LLMProvider, error) { return nil, nil }

	RunIngestLoop(context.Background(), IngestLoopOptions{
		WaitReady:   func(context.Context) error { return errors.New("not ready") },
		StartParams: validStart, TickParams: validTick, NewLLM: validLLM,
	})
	RunIngestLoop(context.Background(), IngestLoopOptions{
		StartParams: nil, TickParams: validTick, NewLLM: validLLM,
	})
	RunIngestLoop(context.Background(), IngestLoopOptions{
		StartParams: validStart, TickParams: nil, NewLLM: validLLM,
	})
	RunIngestLoop(context.Background(), IngestLoopOptions{
		StartParams: validStart, TickParams: validTick, NewLLM: nil,
	})
	RunIngestLoop(context.Background(), IngestLoopOptions{
		StartParams: func() (string, string, time.Duration, error) {
			return "", "", 0, errors.New("params")
		},
		TickParams: validTick, NewLLM: validLLM,
	})
}

func TestRunIngestLoopClampsIntervalAndStops(t *testing.T) {
	stats := NewIngestStatsRecorder()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		RunIngestLoop(ctx, IngestLoopOptions{
			StartParams: func() (string, string, time.Duration, error) {
				return t.TempDir(), chatstore.DefaultSharedDBFile, time.Second, nil
			},
			TickParams: func() (bool, int, int, IngestRuntime) { return false, 0, 0, IngestRuntime{} },
			NewLLM:     func(context.Context, IngestRuntime) (types.LLMProvider, error) { return nil, nil },
			Stats:      stats,
		})
	}()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if stats.Snapshot().IntervalSeconds == 120 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("RunIngestLoop did not stop")
	}
	if got := stats.Snapshot().IntervalSeconds; got != 120 {
		t.Fatalf("interval = %d, want the 2m clamp", got)
	}
}

func TestIngestStatsRecorderNilAndFields(t *testing.T) {
	var nilRec *IngestStatsRecorder
	nilRec.begin(time.Now())
	nilRec.record(ingestRun{})
	nilRec.tick()
	nilRec.loopStarted(time.Minute)
	if (IngestStats{}) != nilRec.Snapshot() {
		t.Fatal("nil recorder snapshot must be zero")
	}

	rec := NewIngestStatsRecorder()
	rec.begin(time.Now())
	rec.tick()
	rec.loopStarted(30 * time.Second)
	rec.record(ingestRun{
		at: time.Now(), duration: 5 * time.Millisecond, err: errors.New("boom"),
		sessions: 2, batches: 1, messages: 3, memoriesAdded: 4, llmDisabled: 1, sessionErrors: 2,
	})
	snap := rec.Snapshot()
	if snap.Runs != 1 || snap.Ticks != 1 || snap.IntervalSeconds != 30 || snap.LastError != "boom" ||
		snap.Sessions != 2 || snap.Batches != 1 || snap.Messages != 3 || snap.MemoriesAdded != 4 ||
		snap.LLMDisabled != 1 || snap.SessionErrors != 2 || snap.Running {
		t.Fatalf("snapshot = %+v", snap)
	}
}

// ---------- shared.go / subsystem.go ----------

func TestSharedSQLiteManagerErrorAndSingleton(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := SharedSQLiteManager(file, "shared.db"); err == nil {
		t.Fatal("opening a store under a file path must fail")
	}

	dir := testPersistDir(t)
	a, err := SharedSQLiteManager(dir, chatstore.DefaultSharedDBFile)
	if err != nil {
		t.Fatal(err)
	}
	b, err := SharedSQLiteManager(dir, chatstore.DefaultSharedDBFile)
	if err != nil {
		t.Fatal(err)
	}
	if a != b {
		t.Fatal("same DB path must reuse the manager singleton")
	}
}

func TestNewLongTermMemErrors(t *testing.T) {
	if _, err := NewLongTermMem(context.Background(), nil, noopLLM{}, nil, "", ""); err == nil {
		t.Fatal("nil config must fail")
	}
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewLongTermMem(context.Background(), testConfig(""), noopLLM{}, nil, file, "shared.db"); err == nil {
		t.Fatal("manager open failure must surface")
	}
}

func TestLongTermMemLifecycleExtras(t *testing.T) {
	dir := testPersistDir(t)
	cfg := testConfig(dir)
	cfg.DisableIngest = true
	cfg.Phase2Merge = false
	cfg.UserMergeEnabled = false
	ltm, err := NewLongTermMem(context.Background(), cfg, nil, slog.Default(), dir, chatstore.DefaultSharedDBFile)
	if err != nil {
		t.Fatal(err)
	}
	cancel := ltm.Start()
	ltm.Stop()
	ltm.Stop()
	cancel()

	if rt := ltm.runtime(); !strings.Contains(rt.SystemExtra, "No-op is preferred") {
		t.Fatalf("runtime = %+v", rt)
	}

	// IngestNow with no LLM degrades to a disabled run.
	if err := ltm.IngestNow(context.Background()); err != nil {
		t.Fatalf("IngestNow: %v", err)
	}
	if snap := ltm.IngestStats(); snap.Runs != 1 || snap.LLMDisabled != 0 {
		t.Fatalf("stats = %+v", snap)
	}

	var nilLTM *LongTermMem
	nilLTM.Stop()
	if snap := nilLTM.IngestStats(); snap.Runs != 0 {
		t.Fatalf("nil stats = %+v", snap)
	}
	if got := nilLTM.SessionUserID(context.Background(), "s1"); got != "s1" {
		t.Fatalf("nil SessionUserID = %q", got)
	}
	if err := nilLTM.SetSessionUser(context.Background(), "s1", "u1"); err != nil {
		t.Fatalf("nil SetSessionUser = %v", err)
	}
	if got := nilLTM.BuildLayeredPrompt(context.Background(), "u1"); got != "" {
		t.Fatalf("nil prompt = %q", got)
	}
}

func TestLongTermMemSessionUser(t *testing.T) {
	dir := testPersistDir(t)
	cfg := testConfig(dir)
	ltm, err := NewLongTermMem(context.Background(), cfg, noopLLM{}, slog.Default(), dir, chatstore.DefaultSharedDBFile)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if got := ltm.SessionUserID(ctx, "s1"); got != "s1" {
		t.Fatalf("unassigned user = %q", got)
	}
	if err := ltm.SetSessionUser(ctx, "s1", "alice"); err != nil {
		t.Fatal(err)
	}
	if got := ltm.SessionUserID(ctx, "s1"); got != "alice" {
		t.Fatalf("assigned user = %q", got)
	}
	// The first assignment is fixed.
	_ = ltm.SetSessionUser(ctx, "s1", "bob")
	if got := ltm.SessionUserID(ctx, "s1"); got != "alice" {
		t.Fatalf("assignment changed to %q", got)
	}
}

func TestMemoryToolsForSessionOptions(t *testing.T) {
	dir := testPersistDir(t)
	cfg := testConfig(dir)
	ltm, err := NewLongTermMem(context.Background(), cfg, noopLLM{}, slog.Default(), dir, chatstore.DefaultSharedDBFile)
	if err != nil {
		t.Fatal(err)
	}
	tools := ltm.MemoryToolsForSession("s1")
	if len(tools) != 2 { // time + memory
		t.Fatalf("tools = %d", len(tools))
	}
	names := make(map[string]bool)
	for _, tl := range tools {
		names[tl.Name()] = true
	}
	if !names["memory"] || !names["get_time"] {
		t.Fatalf("tools = %v", names)
	}
	overridden := ltm.MemoryToolsForSession("s1",
		WithOmitTimeTool(true), WithToolNameOverride("mem2"), WithUserID("u9"))
	if len(overridden) != 1 || overridden[0].Name() != "mem2" {
		t.Fatalf("overridden tools = %+v", overridden)
	}
}

func TestRunPhase2LoopStopsOnCancel(t *testing.T) {
	dir := testPersistDir(t)
	mgr, err := SharedSQLiteManager(dir, chatstore.DefaultSharedDBFile)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	runPhase2Loop(ctx, slog.Default(), mgr, func(context.Context) (types.LLMProvider, error) {
		return noopLLM{}, nil
	}, testConfig(dir))
}

type yesLLM struct{ noopLLM }

func (yesLLM) Chat(context.Context, []types.Message) (types.Message, error) {
	return types.Message{Role: "assistant", Content: "YES"}, nil
}

func TestPhase2LLMMergeCollapsesDuplicates(t *testing.T) {
	dir := testPersistDir(t)
	cfg := testConfig(dir)
	cfg.Phase2LLMMerge = true
	ltm, err := NewLongTermMem(context.Background(), cfg, yesLLM{}, slog.Default(), dir, chatstore.DefaultSharedDBFile)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	mgr := ltm.Manager()
	if err := mgr.AddKnowledgeWithCategory(ctx, "u1", "用户偏好浅色主题", "project", "ui"); err != nil {
		t.Fatal(err)
	}
	if err := mgr.AddKnowledgeWithCategory(ctx, "u1", "用户喜欢浅色的界面主题", "project", "ui"); err != nil {
		t.Fatal(err)
	}
	if err := runPhase2Merge(ctx, slog.Default(), mgr, func(context.Context) (types.LLMProvider, error) {
		return yesLLM{}, nil
	}, cfg); err != nil {
		t.Fatalf("runPhase2Merge: %v", err)
	}
	db, err := mgrDB(ctx, mgr)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM knowledge WHERE user_id = 'u1'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("knowledge rows after LLM merge = %d, want 1", n)
	}
}

func TestParseTagsFromDB(t *testing.T) {
	if got := parseTagsFromDB(""); got != nil {
		t.Fatalf("empty = %v", got)
	}
	got := parseTagsFromDB(" a, ,b ,c")
	if len(got) != 3 || got[0] != "a" || got[1] != "b" || got[2] != "c" {
		t.Fatalf("tags = %v", got)
	}
}

// ---------- tool.go ----------

func TestMemoryToolMetadataAndArgHelpers(t *testing.T) {
	tool := testTool(t, false)
	if tool.Name() != "memory" || tool.Description() != defaultMemoryToolDescription {
		t.Fatalf("name/description = %q/%q", tool.Name(), tool.Description())
	}
	if md := tool.Metadata(); md.SourceNodeName != "memory" || md.ToolType != "builtin" {
		t.Fatalf("metadata = %+v", md)
	}
	if got := (&sqliteMemoryTool{}).Description(); got != "" {
		t.Fatalf("zero description = %q", got)
	}

	if strArg(map[string]interface{}{"a": "x"}, "a") != "x" ||
		strArg(map[string]interface{}{"a": 5}, "a") != "5" ||
		strArg(map[string]interface{}{"a": nil}, "a") != "" ||
		strArg(map[string]interface{}{}, "a") != "" {
		t.Fatal("strArg mapping wrong")
	}

	intCases := []struct {
		in   map[string]interface{}
		want int
	}{
		{map[string]interface{}{"n": 4}, 4},
		{map[string]interface{}{"n": int32(5)}, 5},
		{map[string]interface{}{"n": int64(6)}, 6},
		{map[string]interface{}{"n": float64(7)}, 7},
		{map[string]interface{}{"n": "x"}, 1},
		{map[string]interface{}{}, 1},
	}
	for _, tc := range intCases {
		if got := intArg(tc.in, "n", 1); got != tc.want {
			t.Fatalf("intArg(%v) = %d, want %d", tc.in, got, tc.want)
		}
	}

	if capLimit(0, 20, 100) != 20 || capLimit(500, 20, 100) != 100 || capLimit(5, 20, 100) != 5 {
		t.Fatal("capLimit wrong")
	}
	if clipRunes("héllo", 3) != "hél" || clipRunes("hi", 3) != "hi" {
		t.Fatal("clipRunes wrong")
	}
	if tags := parseSemicolonTags(" a ; b ;; c "); len(tags) != 3 || tags[0] != "a" {
		t.Fatalf("parseSemicolonTags = %v", tags)
	}
	if tags := parseSemicolonTags("   "); tags != nil {
		t.Fatalf("blank tags = %v", tags)
	}
	many := make([]string, 40)
	for i := range many {
		many[i] = "t"
	}
	if tags := parseSemicolonTags(strings.Join(many, ";")); len(tags) != maxMemoryTagCount {
		t.Fatalf("too many tags = %d", len(tags))
	}

	if got := tagsFromInput(map[string]interface{}{"tags": "a;b"}); len(got) != 2 {
		t.Fatalf("string tags = %v", got)
	}
	if got := tagsFromInput(map[string]interface{}{"tags": []interface{}{" a ", nil, 3, ""}}); len(got) != 2 || got[0] != "a" || got[1] != "3" {
		t.Fatalf("array tags = %v", got)
	}
	if got := tagsFromInput(map[string]interface{}{"tags": 42}); len(got) != 1 || got[0] != "42" {
		t.Fatalf("default tags = %v", got)
	}
	if tagsFromInput(nil) != nil || tagsFromInput(map[string]interface{}{"tags": nil}) != nil {
		t.Fatal("nil tags must stay nil")
	}

	if normalizeKnowledgeCategory(" USER ") != "user" || normalizeKnowledgeCategory("bogus") != "project" {
		t.Fatal("normalizeKnowledgeCategory wrong")
	}
	if !isExternalContextArg(map[string]interface{}{"external_context": true}) ||
		!isExternalContextArg(map[string]interface{}{"external_context": "yes"}) ||
		!isExternalContextArg(map[string]interface{}{"external_context": "1"}) ||
		isExternalContextArg(map[string]interface{}{"external_context": "no"}) ||
		isExternalContextArg(nil) {
		t.Fatal("isExternalContextArg wrong")
	}
}

func TestMemoryToolExecuteActions(t *testing.T) {
	tool := testTool(t, true)
	ctx := context.Background()
	call := func(input map[string]interface{}) (interface{}, error) {
		return tool.Execute(ctx, input)
	}

	if _, err := call(map[string]interface{}{}); err == nil {
		t.Fatal("missing action must fail")
	}
	if _, err := call(map[string]interface{}{"action": "bogus"}); err == nil {
		t.Fatal("unknown action must fail")
	}
	if _, err := call(map[string]interface{}{"action": "get_preference"}); err == nil {
		t.Fatal("get_preference without key must fail")
	}
	if _, err := call(map[string]interface{}{"action": "forget_knowledge"}); err == nil {
		t.Fatal("forget_knowledge without id must fail")
	}
	if _, err := call(map[string]interface{}{"action": "forget_preference"}); err == nil {
		t.Fatal("forget_preference without key must fail")
	}
	if _, err := call(map[string]interface{}{"action": "set_preference", "key": "k"}); err == nil {
		t.Fatal("set_preference without value must fail")
	}
	if _, err := call(map[string]interface{}{"action": "set_preference", "value": "v"}); err == nil {
		t.Fatal("set_preference without key must fail")
	}
	if _, err := call(map[string]interface{}{"action": "add_knowledge"}); err == nil {
		t.Fatal("add_knowledge without content must fail")
	}

	if _, err := call(map[string]interface{}{"action": "set_preference", "category": "user", "key": "lang", "value": "zh"}); err != nil {
		t.Fatalf("set_preference: %v", err)
	}
	if out, err := call(map[string]interface{}{"action": "get_preference", "category": "user", "key": "lang"}); err != nil || !strings.Contains(out.(string), "zh") {
		t.Fatalf("get_preference = %v, %v", out, err)
	}
	if out, err := call(map[string]interface{}{"action": "list_preferences"}); err != nil || !strings.Contains(out.(string), "lang") {
		t.Fatalf("list_preferences = %v, %v", out, err)
	}
	if out, err := call(map[string]interface{}{"action": "memory_stats"}); err != nil || !strings.Contains(out.(string), "knowledge_count") {
		t.Fatalf("memory_stats = %v, %v", out, err)
	}
	if _, err := call(map[string]interface{}{"action": "add_knowledge", "content": "项目用 SQLite", "category": "project", "tags": "a;b"}); err != nil {
		t.Fatalf("add_knowledge: %v", err)
	}
	if out, err := call(map[string]interface{}{"action": "search_knowledge", "query": "SQLite", "limit": 5}); err != nil || !strings.Contains(out.(string), "SQLite") {
		t.Fatalf("search_knowledge = %v, %v", out, err)
	}
	if _, err := call(map[string]interface{}{"action": "search_indexes", "query": "x"}); err != nil {
		t.Fatalf("search_indexes: %v", err)
	}

	nilMgrTool := newSQLiteMemoryTool("s1", nil, "memory", "tag", "", false, false).(*sqliteMemoryTool)
	if _, err := nilMgrTool.Execute(ctx, map[string]interface{}{"action": "memory_stats"}); err == nil {
		t.Fatal("nil manager must fail")
	}
}

func TestMemoryToolsConstruction(t *testing.T) {
	dir := t.TempDir()
	tools := MemoryTools(MemoryToolOptions{PersistDir: dir, SQLiteFile: chatstore.DefaultSharedDBFile})
	if len(tools) != 2 {
		t.Fatalf("tools = %d, want time+memory", len(tools))
	}
	only := MemoryTools(MemoryToolOptions{
		PersistDir: dir, SQLiteFile: chatstore.DefaultSharedDBFile, OmitTimeTool: true,
	})
	if len(only) != 1 || only[0].Name() != "memory" {
		t.Fatalf("omitted tools = %+v", only)
	}
	if got := only[0].Description(); got != defaultMemoryToolDescription {
		t.Fatalf("default description = %q", got)
	}

	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	broken := MemoryTools(MemoryToolOptions{PersistDir: file, SQLiteFile: "shared.db"})
	if len(broken) != 1 { // time tool only
		t.Fatalf("broken dir tools = %d", len(broken))
	}
	if got := MemoryTools(MemoryToolOptions{PersistDir: file, SQLiteFile: "shared.db", OmitTimeTool: true}); len(got) != 0 {
		t.Fatalf("broken dir with omitted time = %+v", got)
	}
}

// ---------- usage_feedback.go ----------

func TestUsageProbeRegistration(t *testing.T) {
	recordSearchResults("", []memkit.MemoryItem{{ID: "x"}})
	recordSearchResults("s", nil)
	usageProbeMu.Lock()
	delete(usageProbeBySession, "s1")
	usageProbeMu.Unlock()

	items := []memkit.MemoryItem{
		{ID: "k1", Value: " Go is used ", Tags: []string{"Lang", "Backend"}},
		{ID: "", Value: "no id"},
	}
	recordSearchResults("s1", items)
	usageProbeMu.Lock()
	entries := usageProbeBySession["s1"]
	usageProbeMu.Unlock()
	if len(entries) != 2 || entries[0].snippet != "go is used" || entries[0].tags != "lang,backend" {
		t.Fatalf("entries = %+v", entries)
	}

	// Expired entries are pruned and the cap keeps the newest entries.
	usageProbeMu.Lock()
	old := make([]usageProbeEntry, 0, usageProbeMaxPerSession+10)
	old = append(old, usageProbeEntry{id: "stale", ts: time.Now().Add(-2 * usageProbeTTL)})
	for i := 0; i < usageProbeMaxPerSession+10; i++ {
		old = append(old, usageProbeEntry{id: "fresh", ts: time.Now()})
	}
	usageProbeBySession["s1"] = old
	usageProbeMu.Unlock()
	recordSearchResults("s1", items)
	usageProbeMu.Lock()
	entries = usageProbeBySession["s1"]
	usageProbeMu.Unlock()
	if len(entries) != usageProbeMaxPerSession {
		t.Fatalf("capped entries = %d", len(entries))
	}
	for _, e := range entries {
		if e.id == "stale" {
			t.Fatal("expired entry survived")
		}
	}
}

func TestObserveAssistantFeedbackRecordsUse(t *testing.T) {
	dir := testPersistDir(t)
	ltm, err := NewLongTermMem(context.Background(), testConfig(dir), noopLLM{}, slog.Default(), dir, chatstore.DefaultSharedDBFile)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	uid := "probe-user"
	mgr := ltm.Manager()
	if err := mgr.AddKnowledgeWithCategory(ctx, uid, "项目使用 Go 与 SQLite 做持久化", "project", "lang:go"); err != nil {
		t.Fatal(err)
	}
	items, err := mgr.SearchKnowledge(ctx, uid, "SQLite", 10)
	if err != nil || len(items) == 0 {
		t.Fatalf("search: %v %+v", err, items)
	}
	recordSearchResults("probe-session", items)

	// No text / no session: no-op.
	ObserveAssistantFeedback(ctx, "", "text")
	ObserveAssistantFeedback(ctx, "probe-session", "   ")

	ObserveAssistantFeedback(ctx, "probe-session", "我们项目使用 Go 与 SQLite 做持久化，继续这个方向。")

	db, err := mgrDB(ctx, mgr)
	if err != nil {
		t.Fatal(err)
	}
	var usage int
	if err := db.QueryRow(`SELECT usage_count FROM knowledge WHERE id = ?`, items[0].ID).Scan(&usage); err != nil {
		t.Fatal(err)
	}
	if usage == 0 {
		t.Fatal("referenced knowledge was not counted as used")
	}
}

func TestNormalizeProbeText(t *testing.T) {
	if got := normalizeProbeText("  Hello World "); got != "hello world" {
		t.Fatalf("normalize = %q", got)
	}
}

func TestProbePaths(t *testing.T) {
	oldDir, oldFile := probePersistDir(), probePersistFile()
	t.Cleanup(func() { setProbePaths(oldDir, oldFile) })
	setProbePaths("", "")
	setProbePaths("/tmp/probe", "probe.db")
	if probePersistDir() != "/tmp/probe" || probePersistFile() != "probe.db" {
		t.Fatalf("probe paths = %q/%q", probePersistDir(), probePersistFile())
	}
}
