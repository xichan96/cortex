package trace

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/hooks"
	"github.com/xichan96/cortex/agent/types"
)

// ---------- LoadTraces / WriteJSONL ----------

func writeTraceFile(t *testing.T, path string, events []TraceEvent) {
	t.Helper()
	var buf bytes.Buffer
	if err := WriteJSONL(&buf, events); err != nil {
		t.Fatalf("WriteJSONL: %v", err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestLoadTracesReadsActiveAndRotatedWithoutDuplicates(t *testing.T) {
	dir := t.TempDir()
	active := []TraceEvent{
		{Seq: 3, TraceID: "t1", SessionID: "s1", Type: EventTurnEnd},
		{Seq: 4, TraceID: "t1", SessionID: "s1", ThreadID: "/root/task", Type: EventTurnStart},
	}
	rotated := []TraceEvent{
		{Seq: 1, TraceID: "t1", SessionID: "s1", Type: EventTurnStart},
		{Seq: 2, TraceID: "t2", SessionID: "s1", Type: EventToolCall},
	}
	writeTraceFile(t, filepath.Join(dir, "trace-s1.jsonl"), active)
	writeTraceFile(t, filepath.Join(dir, "trace-s1.1.jsonl"), rotated)
	writeTraceFile(t, filepath.Join(dir, "trace-s2.jsonl"), []TraceEvent{{Seq: 1, TraceID: "t3", SessionID: "s2"}})
	// A corrupt line must be skipped, not abort the load.
	f, err := os.OpenFile(filepath.Join(dir, "trace-s1.jsonl"), os.O_APPEND|os.O_WRONLY, 0o600) //nolint:gosec // controlled test fixture path/permissions
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("{corrupt\n")
	_ = f.Close()

	events, err := LoadTraces(dir, "", "", "")
	if err != nil {
		t.Fatalf("LoadTraces: %v", err)
	}
	if len(events) != 5 {
		t.Fatalf("events = %d, want 5 (rotated file must be read exactly once)", len(events))
	}
	for i := 1; i < len(events); i++ {
		if events[i-1].Seq > events[i].Seq {
			t.Fatalf("events not sorted: %d > %d", events[i-1].Seq, events[i].Seq)
		}
	}

	bySession, err := LoadTraces(dir, "s2", "", "")
	if err != nil || len(bySession) != 1 || bySession[0].TraceID != "t3" {
		t.Fatalf("session filter = %+v, %v", bySession, err)
	}
	byTrace, err := LoadTraces(dir, "", "t2", "")
	if err != nil || len(byTrace) != 1 {
		t.Fatalf("trace filter = %+v, %v", byTrace, err)
	}
	byThread, err := LoadTraces(dir, "", "", "/root/task")
	if err != nil || len(byThread) != 1 {
		t.Fatalf("thread filter = %+v, %v", byThread, err)
	}
}

func TestLoadTracesEmptyDir(t *testing.T) {
	events, err := LoadTraces(t.TempDir(), "", "", "")
	if err != nil || len(events) != 0 {
		t.Fatalf("events = %+v, err = %v", events, err)
	}
}

func TestWriteJSONLError(t *testing.T) {
	err := WriteJSONL(errWriter{}, []TraceEvent{{Seq: 1, Type: EventTurnStart}})
	if err == nil {
		t.Fatal("expected write error")
	}
	if err := WriteJSONL(&bytes.Buffer{}, nil); err != nil {
		t.Fatalf("empty write: %v", err)
	}
}

type errWriter struct{}

func (errWriter) Write([]byte) (int, error) { return 0, errors.New("write failed") }

// ---------- Reduce / RenderText branches ----------

func TestReduceTurnStartPartsAndError(t *testing.T) {
	evts := []TraceEvent{
		{Seq: 1, WallTimeUnixMS: 100, TraceID: "t", SessionID: "s", Type: EventTurnStart,
			Payload: mustJSON(TurnStartPayload{Input: types.AgentInput{Parts: []types.MessagePart{types.TextPart{Text: "multi"}}}})},
		{Seq: 2, WallTimeUnixMS: 200, TraceID: "t", SessionID: "s", Type: EventError,
			Payload: mustJSON(ErrorPayload{Message: "first"})},
		{Seq: 3, WallTimeUnixMS: 300, TraceID: "t", SessionID: "s", Type: EventError,
			Payload: mustJSON(ErrorPayload{Message: "second"})},
	}
	turns := Reduce(evts)
	if len(turns) != 1 {
		t.Fatalf("turns = %d", len(turns))
	}
	if turns[0].Input == "" || turns[0].Input == "multi" {
		t.Fatalf("input with parts not rendered: %q", turns[0].Input)
	}
	if turns[0].Error != "first" {
		t.Fatalf("error = %q, want first", turns[0].Error)
	}
	if turns[0].WallMS != 200 {
		t.Fatalf("wall_ms fallback = %d, want 200", turns[0].WallMS)
	}
}

func TestReduceIterationFallbacksAndToolErrors(t *testing.T) {
	evts := []TraceEvent{
		{Seq: 1, TraceID: "t", SessionID: "s", Type: EventLLMCallEnd,
			Payload: mustJSON(LLMCallEndPayload{Usage: types.Usage{TotalTokens: 5}, DurationMS: 1})},
		{Seq: 2, TraceID: "t", SessionID: "s", Type: EventToolCall,
			Payload: mustJSON(ToolCallPayload{ToolName: "Bash", ToolCallID: "ok", Input: map[string]any{"x": 1}})},
		{Seq: 3, TraceID: "t", SessionID: "s", Type: EventToolError,
			Payload: mustJSON(ToolErrorPayload{ToolName: "Bash", ToolCallID: "ok", Error: "failed", DurationMS: 2})},
		{Seq: 4, TraceID: "t", SessionID: "s", Type: EventToolResult,
			Payload: mustJSON(ToolResultPayload{ToolName: "Read", ToolCallID: "dangling", Output: "x"})},
		{Seq: 5, TraceID: "t", SessionID: "s", Type: EventToolError,
			Payload: mustJSON(ToolErrorPayload{ToolName: "Read", ToolCallID: "dangling-err", Error: "e"})},
		{Seq: 6, TraceID: "t", SessionID: "s", Type: EventToolCall,
			Payload: mustJSON(ToolCallPayload{ToolName: "Never", ToolCallID: "unpaired", Input: map[string]any{}})},
	}
	turns := Reduce(evts)
	if len(turns) != 1 {
		t.Fatalf("turns = %d", len(turns))
	}
	turn := turns[0]
	if len(turn.Iterations) == 0 || turn.Iterations[0].Index != 0 {
		t.Fatalf("iterations = %+v", turn.Iterations)
	}
	var paired, danglingResult, danglingErr, unpaired bool
	for _, iter := range turn.Iterations {
		for _, tc := range iter.ToolCalls {
			switch {
			case tc.ToolCallID == "ok" && tc.Error == "failed" && tc.Input != nil:
				paired = true
			case tc.ToolCallID == "dangling" && tc.Dangling:
				danglingResult = true
			case tc.ToolCallID == "dangling-err" && tc.Dangling:
				danglingErr = true
			case tc.ToolCallID == "unpaired" && tc.Dangling && tc.ToolName == "":
				unpaired = true
			}
		}
	}
	if !paired || !danglingResult || !danglingErr || !unpaired {
		t.Fatalf("paired=%v danglingResult=%v danglingErr=%v unpaired=%v (%+v)",
			paired, danglingResult, danglingErr, unpaired, turn.Iterations)
	}
}

func TestRenderTurnFormatting(t *testing.T) {
	evts := []TraceEvent{
		{Seq: 1, TraceID: "root", SessionID: "s", ThreadID: "/root/t", ParentTraceID: "parent", Type: EventTurnStart,
			Payload: mustJSON(TurnStartPayload{Input: types.AgentInput{Text: strings.Repeat("x", 200)}})},
		{Seq: 2, TraceID: "root", SessionID: "s", ThreadID: "/root/t", Type: EventLLMCallEnd, Iteration: intPtr(0),
			Payload: mustJSON(LLMCallEndPayload{
				Usage:     types.Usage{TotalTokens: 3, PromptTokens: 1, CompletionTokens: 2, ReasoningTokens: 1},
				ToolCalls: []types.ToolCallRequest{{Tool: "Bash"}},
				Error:     strings.Repeat("e", 200),
			})},
		{Seq: 3, TraceID: "root", SessionID: "s", ThreadID: "/root/t", Type: EventToolResult, Iteration: intPtr(0),
			Payload: mustJSON(ToolResultPayload{ToolName: "Bash", ToolCallID: "c", Output: "x"})},
		{Seq: 4, TraceID: "root", SessionID: "s", ThreadID: "/root/t", Type: EventTurnEnd,
			Payload: mustJSON(TurnEndPayload{
				Output: strings.Repeat("o", 200), StopCause: types.AgentStopCauseMaxIterations,
			})},
	}
	text := RenderText(evts)
	for _, want := range []string{
		"thread /root/t", "parent parent", "tools [Bash]", "ERROR", "[dangling]",
		"final:", "stop=max_iterations", "…",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("render missing %q:\n%s", want, text)
		}
	}
}

// ---------- recorder extras ----------

func TestApplyConfigDefaults(t *testing.T) {
	got := applyConfigDefaults(Config{})
	want := DefaultConfig()
	if got.QueueSize != want.QueueSize || got.FlushInterval != want.FlushInterval ||
		got.BatchSize != want.BatchSize || got.MaxBytes != want.MaxBytes ||
		got.MessageContentMaxLen != want.MessageContentMaxLen || got.ToolOutputMaxLen != want.ToolOutputMaxLen ||
		got.Dir != want.Dir {
		t.Fatalf("defaults = %+v", got)
	}
	explicit := Config{Dir: "/x", QueueSize: 1, FlushInterval: time.Second, BatchSize: 2, MaxBytes: 3,
		MessageContentMaxLen: 4, ToolOutputMaxLen: 5}
	if got := applyConfigDefaults(explicit); got != explicit {
		t.Fatalf("explicit config changed: %+v", got)
	}
}

func TestNewRecorderErrors(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewRecorder(file, "s", DefaultConfig()); err == nil {
		t.Fatal("dir that is a file must fail")
	}

	dir := t.TempDir()
	// The trace file path exists as a directory, so opening it fails.
	if err := os.Mkdir(filepath.Join(dir, "trace-s.jsonl"), 0o750); err != nil {
		t.Fatal(err)
	}
	if _, err := NewRecorder(dir, "s", DefaultConfig()); err == nil {
		t.Fatal("trace path that is a directory must fail")
	}
}

func TestRecorderFlushAfterCloseAndStats(t *testing.T) {
	r, _ := newTestRecorder(t, DefaultConfig())
	r.Record(hooks.TraceEvent{Type: EventTurnStart, Payload: TurnStartPayload{}})
	if err := r.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if err := r.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := r.Flush(); err != nil {
		t.Fatalf("Flush after close: %v", err)
	}
	if err := r.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	r.Record(hooks.TraceEvent{Type: EventTurnStart})
	st := r.Stats()
	if st.EventsRecorded < 1 {
		t.Fatalf("stats = %+v", st)
	}
}

func TestRecordWriteErr(t *testing.T) {
	r, _ := newTestRecorder(t, DefaultConfig())
	r.mu.Lock()
	r.recordWriteErr(errors.New("boom"))
	n := len(r.writeErrs)
	r.mu.Unlock()
	if n != 1 {
		t.Fatalf("writeErrs = %d", n)
	}
}

func TestBatchSizeFlushes(t *testing.T) {
	cfg := DefaultConfig()
	cfg.BatchSize = 1
	cfg.FlushInterval = time.Hour
	r, _ := newTestRecorder(t, cfg)
	for i := 0; i < 3; i++ {
		r.Record(hooks.TraceEvent{Type: EventToolCall, Payload: ToolCallPayload{ToolName: "x"}})
	}
	if err := r.Flush(); err != nil {
		t.Fatal(err)
	}
	if got := len(readTraceLines(t, r)); got != 3 {
		t.Fatalf("lines = %d, want 3", got)
	}
}

func TestVolumeControlModes(t *testing.T) {
	cfg := DefaultConfig()
	cfg.CaptureFullMessages = true
	cfg.CaptureFullToolOutput = true
	long := strings.Repeat("y", 100)
	cfg.MessageContentMaxLen = 5
	cfg.ToolOutputMaxLen = 5

	if got, ok := applyVolumeControl(Event{Type: EventLLMCall, Payload: LLMCallPayload{
		Messages: []types.Message{{Content: long}},
	}}, cfg).(LLMCallPayload); !ok || got.Messages[0].Content != long {
		t.Fatalf("full messages = %+v", got)
	}
	if got, ok := applyVolumeControl(Event{Type: EventToolResult, Payload: ToolResultPayload{Output: long}}, cfg).(ToolResultPayload); !ok || got.Output != long {
		t.Fatalf("full tool output = %+v", got)
	}

	// Mismatched payload types pass through untouched.
	raw := map[string]any{"x": 1}
	if got, ok := applyVolumeControl(Event{Type: EventLLMCall, Payload: raw}, cfg).(map[string]any); !ok || got["x"] != 1 {
		t.Fatalf("mismatched payload = %+v", got)
	}
	if got, ok := applyVolumeControl(Event{Type: EventToolResult, Payload: raw}, cfg).(map[string]any); !ok || got["x"] != 1 {
		t.Fatalf("mismatched tool payload = %+v", got)
	}

	// Chunks are dropped unless capture is on.
	if got := applyVolumeControl(Event{Type: EventLLMChunk, Payload: ChunkPayload{Content: "x"}}, cfg); got != nil {
		t.Fatalf("chunk payload = %+v, want nil", got)
	}
	cfg.CaptureChunks = true
	if got := applyVolumeControl(Event{Type: EventLLMChunk, Payload: ChunkPayload{Content: "x"}}, cfg); got == nil {
		t.Fatal("chunk payload dropped with CaptureChunks")
	}

	// Other event types pass through.
	other := ChunkPayload{Content: "z"}
	if got := applyVolumeControl(Event{Type: EventCompaction, Payload: other}, cfg); got != other {
		t.Fatalf("other payload = %+v", got)
	}
}

func TestTruncateHelpers(t *testing.T) {
	if got := truncate("short", 10); got != "short" {
		t.Fatalf("short = %q", got)
	}
	if got := truncate("longer string", 0); got != "" {
		t.Fatalf("max 0 = %q", got)
	}
	// Multi-byte cut backs off to a rune boundary.
	s := "héllo"
	got := truncate(s, 2)
	if !strings.HasPrefix(got, "h") {
		t.Fatalf("utf8 cut = %q", got)
	}
	for _, r := range strings.TrimSuffix(got, "...(truncated)") {
		if r == '\uFFFD' {
			t.Fatalf("invalid utf8 in %q", got)
		}
	}
	if truncateAny(nil, 5) != nil {
		t.Fatal("nil any")
	}
	if got, ok := truncateAny(123, 5).(int); !ok || got != 123 {
		t.Fatalf("non-string any = %+v", truncateAny(123, 5))
	}
	m, ok := truncateAny(strings.Repeat("z", 20), 5).(map[string]any)
	if !ok || m["original_bytes"] != 20 {
		t.Fatalf("string any = %+v", m)
	}
}

func TestRecorderConcurrentRecordFlush(t *testing.T) {
	cfg := DefaultConfig()
	cfg.QueueSize = 512
	r, _ := newTestRecorder(t, cfg)
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				r.Record(hooks.TraceEvent{Type: EventToolCall, Payload: ToolCallPayload{ToolName: "x"}})
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for j := 0; j < 10; j++ {
			_ = r.Flush()
		}
	}()
	wg.Wait()
	if err := r.Flush(); err != nil {
		t.Fatal(err)
	}
	st := r.Stats()
	if st.EventsRecorded != 200 {
		t.Fatalf("recorded = %d, want 200", st.EventsRecorded)
	}
	if got := len(readTraceLines(t, r)); got != 200 {
		t.Fatalf("lines = %d, want 200", got)
	}
}

func TestRecordedChunkPayloadDropped(t *testing.T) {
	r, _ := newTestRecorder(t, DefaultConfig())
	r.Record(hooks.TraceEvent{Type: EventLLMChunk, Payload: ChunkPayload{Content: "secret chunk"}})
	if err := r.Flush(); err != nil {
		t.Fatal(err)
	}
	lines := readTraceLines(t, r)
	if len(lines) != 1 {
		t.Fatalf("lines = %d", len(lines))
	}
	var ev TraceEvent
	if err := json.Unmarshal(lines[0], &ev); err != nil {
		t.Fatal(err)
	}
	if string(ev.Payload) != "null" {
		t.Fatalf("payload = %q, want null", ev.Payload)
	}
}
