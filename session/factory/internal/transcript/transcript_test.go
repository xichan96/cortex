package transcript

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/xichan96/cortex/agent/transcript"
	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/session/statedir"
)

func readLiveTranscript(t *testing.T, path string) []*transcript.MessageEntry {
	t.Helper()
	log, err := transcript.Open(path, transcript.OpenOptions{ReadOnly: true})
	if err != nil {
		t.Fatalf("open transcript %s: %v", path, err)
	}
	defer log.Close()
	if diags := log.Diagnostics(); len(diags) > 0 {
		t.Fatalf("transcript has diagnostics: %v", diags)
	}
	var msgs []*transcript.MessageEntry
	for _, entry := range log.Entries() {
		if m, ok := entry.(*transcript.MessageEntry); ok {
			msgs = append(msgs, m)
		}
	}
	return msgs
}

// fakeHistoryMemory lets the test drive GetChatHistory directly.
type fakeHistoryMemory struct {
	mu   sync.Mutex
	msgs []types.Message
}

func (f *fakeHistoryMemory) LoadMemoryVariables(context.Context) (map[string]interface{}, error) {
	return nil, nil
}
func (f *fakeHistoryMemory) SaveContext(context.Context, map[string]interface{}, map[string]interface{}) error {
	return nil
}
func (f *fakeHistoryMemory) Clear(context.Context) error { return nil }
func (f *fakeHistoryMemory) GetChatHistory(context.Context) ([]types.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]types.Message, len(f.msgs))
	copy(out, f.msgs)
	return out, nil
}
func (f *fakeHistoryMemory) CompressMemory(context.Context, types.LLMProvider, int) error {
	return nil
}
func (f *fakeHistoryMemory) set(msgs ...types.Message) {
	f.mu.Lock()
	f.msgs = msgs
	f.mu.Unlock()
}

func TestLiveWindowRollback(t *testing.T) {
	path := filepath.Join(t.TempDir(), "window.jsonl")
	log, err := transcript.Open(path, transcript.OpenOptions{
		Create: true,
		Header: transcript.Header{ID: "window"},
	})
	if err != nil {
		t.Fatalf("open transcript: %v", err)
	}
	lt := &liveTranscript{log: log, path: path}
	defer func() {
		if err := lt.close(context.Background(), nil); err != nil {
			t.Fatalf("close: %v", err)
		}
	}()

	mem := &fakeHistoryMemory{}
	ctx := context.Background()

	first := []types.Message{
		{Role: "user", Content: "a"},
		{Role: "assistant", Content: "b"},
	}
	mem.set(first...)
	lt.sync(ctx, mem)
	if got := lt.log.Len(); got != 2 {
		t.Fatalf("after first sync: %d entries, want 2", got)
	}

	// A repeated Done event for unchanged history must not duplicate entries.
	lt.sync(ctx, mem)
	if got := lt.log.Len(); got != 2 {
		t.Fatalf("repeated sync duplicated entries: %d, want 2", got)
	}

	// The window shrank (compression): restart from zero. The old entries stay
	// on disk (append-only) and the visible window is rewritten.
	mem.set(types.Message{Role: "assistant", Content: "b"})
	lt.sync(ctx, mem)
	if got := lt.log.Len(); got != 3 {
		t.Fatalf("after shrink: %d entries, want 3", got)
	}
	if lt.appended != 1 {
		t.Fatalf("appended = %d, want 1 after shrink", lt.appended)
	}

	// Same-length but rolled window: detected via the last-appended snapshot.
	mem.set(
		types.Message{Role: "user", Content: "c"},
		types.Message{Role: "assistant", Content: "d"},
	)
	lt.sync(ctx, mem)
	if got := lt.log.Len(); got != 5 {
		t.Fatalf("after roll: %d entries, want 5", got)
	}
	if lt.appended != 2 {
		t.Fatalf("appended = %d, want 2", lt.appended)
	}

	// Reading the file back yields the full append-only history.
	msgs := readLiveTranscript(t, path)
	if len(msgs) != 5 {
		t.Fatalf("persisted %d message entries, want 5", len(msgs))
	}
	if msgs[len(msgs)-1].Message.Content != "d" {
		t.Fatalf("last persisted message = %q, want d", msgs[len(msgs)-1].Message.Content)
	}
}

func TestSafeName(t *testing.T) {
	cases := map[string]string{
		"plain":          "plain",
		"a/b\\c:d":       "a-b-c-d",
		"  spaced id  ":  "spaced id",
		"":               "session",
		"   ":            "session",
		"ws/with spaces": "ws-with spaces",
	}
	for in, want := range cases {
		if got := SafeName(in); got != want {
			t.Errorf("SafeName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestManagerDirResolution(t *testing.T) {
	base := t.TempDir()
	cases := []struct {
		name string
		opts Options
		want string
	}{
		{
			name: "explicit dir wins",
			opts: Options{Dir: filepath.Join(base, "explicit"), SessionsDir: filepath.Join(base, "home"), PersistDir: filepath.Join(base, "persist")},
			want: filepath.Join(base, "explicit"),
		},
		{
			name: "home sessions dir next",
			opts: Options{SessionsDir: filepath.Join(base, "home"), PersistDir: filepath.Join(base, "persist")},
			want: filepath.Join(base, "home"),
		},
		{
			name: "persist dir transcripts fallback",
			opts: Options{PersistDir: filepath.Join(base, "persist")},
			want: filepath.Join(base, "persist", "transcripts"),
		},
		{
			name: "statedir default",
			opts: Options{},
			want: statedir.TranscriptsDir,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := NewManager(tc.opts).Dir(); got != tc.want {
				t.Errorf("Dir() = %q, want %q", got, tc.want)
			}
		})
	}
	var nilManager *Manager
	if got := nilManager.Dir(); got != statedir.TranscriptsDir {
		t.Errorf("nil Manager Dir() = %q", got)
	}
}

func TestProviderLifecycle(t *testing.T) {
	dir := t.TempDir()
	p, err := OpenProvider(dir, "sess/one", "/workspace", 2)
	if err != nil {
		t.Fatalf("OpenProvider: %v", err)
	}
	wantPath := filepath.Join(dir, "sess-one.jsonl")
	if p.Path() != wantPath {
		t.Fatalf("Path() = %q, want %q", p.Path(), wantPath)
	}
	if _, err := os.Stat(wantPath); err != nil {
		t.Fatalf("transcript file missing: %v", err)
	}

	ctx := context.Background()
	for _, msg := range []types.Message{
		{Role: "user", Content: "one"},
		{Role: "assistant", Content: "two"},
		{Role: "user", Content: "three"},
	} {
		if err := p.AddMessage(ctx, msg); err != nil {
			t.Fatalf("AddMessage: %v", err)
		}
	}
	// maxHistory windows the model-visible history.
	history, err := p.GetChatHistory(ctx)
	if err != nil {
		t.Fatalf("GetChatHistory: %v", err)
	}
	if len(history) != 2 || history[0].Content != "two" || history[1].Content != "three" {
		t.Fatalf("windowed history = %+v, want the last two messages", history)
	}
	if count, err := p.StoredMessageCount(ctx); err != nil || count != len(history) {
		t.Fatalf("StoredMessageCount = %d, %v; want %d", count, err, len(history))
	}

	// SaveContext reuses the shared adapter conversion.
	if err := p.SaveContext(ctx, map[string]interface{}{"input": "from-save", "role": "user"}, nil); err != nil {
		t.Fatalf("SaveContext: %v", err)
	}
	history, err = p.GetChatHistory(ctx)
	if err != nil {
		t.Fatalf("GetChatHistory after save: %v", err)
	}
	if history[len(history)-1].Content != "from-save" {
		t.Fatalf("last message = %+v, want from-save", history[len(history)-1])
	}

	// Replay replaces the log.
	replay := []types.Message{
		{Role: "user", Content: "r1"},
		{Role: "assistant", Content: "r2"},
	}
	if err := p.ReplayMessages(ctx, replay); err != nil {
		t.Fatalf("ReplayMessages: %v", err)
	}
	history, err = p.GetChatHistory(ctx)
	if err != nil {
		t.Fatalf("GetChatHistory after replay: %v", err)
	}
	if len(history) != 2 || history[0].Content != "r1" || history[1].Content != "r2" {
		t.Fatalf("replayed history = %+v", history)
	}

	if err := p.Sync(); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if err := p.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := p.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if _, err := p.GetChatHistory(ctx); err == nil || !strings.Contains(err.Error(), "log is closed") {
		t.Fatalf("GetChatHistory after close error = %v, want log is closed", err)
	}
	if err := p.AddMessage(ctx, types.Message{Role: "user", Content: "after-close"}); err == nil {
		t.Fatal("AddMessage after close must fail")
	}
	if err := p.Clear(ctx); err == nil || !strings.Contains(err.Error(), "log is closed") {
		t.Fatalf("Clear after close error = %v, want log is closed", err)
	}
}

func TestManagerSourceRegistration(t *testing.T) {
	dir := t.TempDir()
	m := NewManager(Options{})
	first, err := OpenProvider(dir, "s1", "", 0)
	if err != nil {
		t.Fatalf("OpenProvider: %v", err)
	}
	if err := m.RegisterSource("s1", first); err != nil {
		t.Fatalf("RegisterSource: %v", err)
	}
	if got := m.SourceFor("s1"); got != first {
		t.Fatalf("SourceFor = %v, want registered provider", got)
	}
	if m.SourceFor("missing") != nil {
		t.Fatal("SourceFor(missing) must be nil")
	}

	second, err := OpenProvider(dir, "s1-dup", "", 0)
	if err != nil {
		t.Fatalf("OpenProvider dup: %v", err)
	}
	if err := m.RegisterSource("s1", second); err == nil || !strings.Contains(err.Error(), "already registered") {
		t.Fatalf("duplicate RegisterSource error = %v, want already registered", err)
	}
	_ = second.Close()

	m.StopSource("s1")
	if m.SourceFor("s1") != nil {
		t.Fatal("SourceFor after StopSource must be nil")
	}
	if err := first.AddMessage(context.Background(), types.Message{Role: "user", Content: "x"}); err == nil {
		t.Fatal("provider must be closed after StopSource")
	}
	// Idempotent.
	m.StopSource("s1")

	a, _ := OpenProvider(dir, "a", "", 0)
	b, _ := OpenProvider(dir, "b", "", 0)
	if err := m.RegisterSource("a", a); err != nil {
		t.Fatalf("RegisterSource a: %v", err)
	}
	if err := m.RegisterSource("b", b); err != nil {
		t.Fatalf("RegisterSource b: %v", err)
	}
	m.StopAllSources()
	if m.SourceFor("a") != nil || m.SourceFor("b") != nil {
		t.Fatal("StopAllSources must clear the registry")
	}
	if err := a.AddMessage(context.Background(), types.Message{Role: "user", Content: "x"}); err == nil {
		t.Fatal("all providers must be closed after StopAllSources")
	}
}

func TestExportPointInTimeAndImport(t *testing.T) {
	dir := t.TempDir()
	m := NewManager(Options{Dir: dir})
	mem := &fakeHistoryMemory{}
	want := []types.Message{
		{Role: "user", Content: "hello"},
		{Role: "assistant", Content: "world"},
	}
	mem.set(want...)

	path, err := m.Export(context.Background(), "sess-export", mem)
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if path != filepath.Join(dir, "sess-export.jsonl") {
		t.Fatalf("export path = %q", path)
	}
	if _, err := os.Stat(path + ".lock"); !os.IsNotExist(err) {
		t.Errorf("temporary lock file should be cleaned up: %v", err)
	}

	got, err := Import(context.Background(), path)
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if len(got) != len(want) {
		t.Fatalf("imported %d messages, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i].Role != want[i].Role || got[i].Content != want[i].Content {
			t.Errorf("message %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// TestExportFlushesRegisteredSource pins the source-of-truth contract: export
// must return the provider's own file (replacing it would orphan the open
// descriptor) after flushing any buffered appends.
func TestExportFlushesRegisteredSource(t *testing.T) {
	dir := t.TempDir()
	m := NewManager(Options{Dir: dir})
	p, err := OpenProvider(dir, "sess-source", "", 0)
	if err != nil {
		t.Fatalf("OpenProvider: %v", err)
	}
	if err := m.RegisterSource("sess-source", p); err != nil {
		t.Fatalf("RegisterSource: %v", err)
	}
	defer m.StopSource("sess-source")
	if err := p.AddMessage(context.Background(), types.Message{Role: "user", Content: "buffered"}); err != nil {
		t.Fatalf("AddMessage: %v", err)
	}

	path, err := m.Export(context.Background(), "sess-source", p)
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if path != p.Path() {
		t.Fatalf("export path = %q, want provider path %q", path, p.Path())
	}
	msgs := readLiveTranscript(t, path)
	if len(msgs) != 1 || msgs[0].Message.Content != "buffered" {
		t.Fatalf("exported entries = %+v, want buffered message", msgs)
	}
}

func TestImportErrors(t *testing.T) {
	if _, err := Import(context.Background(), filepath.Join(t.TempDir(), "nope.jsonl")); err == nil {
		t.Fatal("Import of a missing file must fail")
	}
}
