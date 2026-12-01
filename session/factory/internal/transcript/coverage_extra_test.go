package transcript

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xichan96/cortex/agent/transcript"
	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/session"
)

type failingMemory struct {
	fakeHistoryMemory
	err error
}

func (f *failingMemory) GetChatHistory(context.Context) ([]types.Message, error) {
	return nil, f.err
}

func TestExportErrors(t *testing.T) {
	ctx := context.Background()
	m := NewManager(Options{Dir: t.TempDir()})
	if _, err := m.Export(ctx, "s", &failingMemory{err: errors.New("history")}); err == nil ||
		!strings.Contains(err.Error(), "read history") {
		t.Fatalf("history error = %v", err)
	}

	// Dir cannot be created because it is a file.
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	broken := NewManager(Options{Dir: file})
	if _, err := broken.Export(ctx, "s", &fakeHistoryMemory{}); err == nil ||
		!strings.Contains(err.Error(), "create dir") {
		t.Fatalf("mkdir error = %v", err)
	}
}

func TestExportWhileLiveFlushesWriter(t *testing.T) {
	dir := t.TempDir()
	m := NewManager(Options{Enabled: true, Dir: dir})
	sess := session.NewSession(session.SessionOptions{ID: "live"})
	t.Cleanup(sess.Close)
	m.StartLive(sess, "live")
	t.Cleanup(func() { m.StopLive("live", sess) })

	mem := &fakeHistoryMemory{}
	mem.set(types.Message{Role: "user", Content: "live message"})
	path, err := m.Export(context.Background(), "live", mem)
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if path != filepath.Join(dir, "live.jsonl") {
		t.Fatalf("path = %q", path)
	}
	msgs := readLiveTranscript(t, path)
	if len(msgs) != 1 || msgs[0].Message.Content != "live message" {
		t.Fatalf("live transcript = %+v", msgs)
	}
}

func TestExportWithRegisteredSourceError(t *testing.T) {
	dir := t.TempDir()
	m := NewManager(Options{Dir: dir})
	p, err := OpenProvider(dir, "src", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.RegisterSource("src", p); err != nil {
		t.Fatal(err)
	}
	defer m.StopSource("src")
	path, err := m.Export(context.Background(), "src", p)
	if err != nil || path != p.Path() {
		t.Fatalf("source export = %q, %v", path, err)
	}
}

func TestStartLiveGuards(t *testing.T) {
	var nilManager *Manager
	nilManager.StartLive(nil, "s")
	m := NewManager(Options{Enabled: false, Dir: t.TempDir()})
	m.StartLive(nil, "s")

	sess := session.NewSession(session.SessionOptions{ID: "s"})
	t.Cleanup(sess.Close)
	m.StartLive(sess, "s") // disabled manager: no-op
	if _, err := os.Stat(filepath.Join(m.Dir(), "s.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("disabled manager created a file: %v", err)
	}

	sot := NewManager(Options{Enabled: true, SourceOfTruth: true, Dir: t.TempDir()})
	sot.StartLive(sess, "s") // source-of-truth mode never mirrors
	if _, err := os.Stat(filepath.Join(sot.Dir(), "s.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("source-of-truth manager created a live file: %v", err)
	}
}

func TestStartLiveInvalidDir(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	m := NewManager(Options{Enabled: true, Dir: file})
	sess := session.NewSession(session.SessionOptions{ID: "s"})
	t.Cleanup(sess.Close)
	m.StartLive(sess, "s")
	if m.liveFor("s") != nil {
		t.Fatal("live writer registered despite an unusable dir")
	}
}

func TestStartStopLiveLifecycle(t *testing.T) {
	dir := t.TempDir()
	m := NewManager(Options{Enabled: true, Dir: dir})
	sess := session.NewSession(session.SessionOptions{ID: "sess"})
	t.Cleanup(sess.Close)

	m.StartLive(sess, "sess")
	if m.liveFor("sess") == nil {
		t.Fatal("live writer not registered")
	}
	if _, err := os.Stat(filepath.Join(dir, "sess.jsonl")); err != nil {
		t.Fatalf("live file missing: %v", err)
	}
	// A duplicate start must not replace or leak the first writer.
	m.StartLive(sess, "sess")
	if m.liveFor("sess") == nil {
		t.Fatal("duplicate start dropped the live writer")
	}

	m.StopLive("sess", nil) // nil session is allowed
	if m.liveFor("sess") != nil {
		t.Fatal("StopLive left the writer registered")
	}
	m.StopLive("sess", sess) // idempotent
	m.StopAllLive()          // no writers left
	_ = m.SourceFor("sess")

	// Two live writers stop together.
	for _, id := range []string{"a", "b"} {
		m.StartLive(sess, id)
	}
	m.StopAllLive()
	if m.liveFor("a") != nil || m.liveFor("b") != nil {
		t.Fatal("StopAllLive left writers behind")
	}
}

func TestLiveSyncEdgeCases(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "x.jsonl")
	log, err := transcript.Open(path, transcript.OpenOptions{
		Create: true,
		Header: transcript.Header{ID: "x"},
	})
	if err != nil {
		t.Fatal(err)
	}
	lt := &liveTranscript{log: log, path: path}
	lt.sync(context.Background(), nil) // nil memory: no-op
	lt.sync(context.Background(), &failingMemory{err: errors.New("read")})

	if _, ok, err := (&liveTranscript{}).exportPath(context.Background(), &fakeHistoryMemory{}); ok || err != nil {
		t.Fatalf("closed exportPath = %v/%v", ok, err)
	}
	if err := lt.close(context.Background(), nil); err != nil {
		t.Fatalf("close: %v", err)
	}
	if err := lt.close(context.Background(), nil); err != nil {
		t.Fatalf("second close: %v", err)
	}
}

func TestMessagesEqual(t *testing.T) {
	base := types.Message{Role: "user", Content: "x"}
	cases := []struct {
		name string
		a, b types.Message
		want bool
	}{
		{"equal", base, base, true},
		{"role", base, types.Message{Role: "assistant", Content: "x"}, false},
		{"content", base, types.Message{Role: "user", Content: "y"}, false},
		{"name", types.Message{Role: "user", Name: "n"}, base, false},
		{"tool call id", types.Message{Role: "user", ToolCallID: "t"}, base, false},
		{"tool calls", types.Message{Role: "user", ToolCalls: []types.ToolCall{{ID: "x"}}}, base, false},
	}
	for _, tc := range cases {
		if got := messagesEqual(tc.a, tc.b); got != tc.want {
			t.Fatalf("%s: messagesEqual = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestProviderMisc(t *testing.T) {
	dir := t.TempDir()
	p, err := OpenProvider(dir, "misc", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()
	ctx := context.Background()

	vars, err := p.LoadMemoryVariables(ctx)
	if err != nil || vars != nil {
		t.Fatalf("LoadMemoryVariables = %v, %v", vars, err)
	}
	if err := p.CompressMemory(ctx, nil, 10); err != nil {
		t.Fatalf("CompressMemory = %v", err)
	}
	if err := p.AddMessage(context.Background(), types.Message{Role: "user", Content: "x"}); err != nil {
		t.Fatal(err)
	}
	if err := p.Sync(); err != nil {
		t.Fatalf("Sync = %v", err)
	}

	// Cancelled contexts are rejected by AddMessage.
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := p.AddMessage(cancelled, types.Message{Role: "user", Content: "x"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled AddMessage = %v", err)
	}

	// Replay with a cancelled context fails after clearing.
	if err := p.ReplayMessages(cancelled, []types.Message{{Role: "user", Content: "x"}}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled ReplayMessages = %v", err)
	}

	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	if err := p.Sync(); err != nil {
		t.Fatalf("Sync after close = %v", err)
	}
	if err := p.Close(); err != nil {
		t.Fatalf("second Close = %v", err)
	}
	// A closed provider cannot supply history for an export.
	m := NewManager(Options{Dir: dir})
	if _, err := m.Export(ctx, "misc", p); err == nil {
		t.Fatal("export with a closed provider must fail")
	}
}

func TestOpenProviderErrors(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenProvider(file, "s", "", 0); err == nil {
		t.Fatal("dir that is a file must fail")
	}

	dir := t.TempDir()
	// The target transcript path exists as a directory, so opening fails.
	if err := os.Mkdir(filepath.Join(dir, "corrupt.jsonl"), 0o750); err != nil {
		t.Fatal(err)
	}
	if p, err := OpenProvider(dir, "corrupt", "", 0); err == nil {
		_ = p.Close()
		t.Fatal("opening a transcript that is a directory must fail")
	}
}

func TestNilManagerHelpers(t *testing.T) {
	var m *Manager
	m.StopLive("s", nil)
	m.StopAllLive()
	m.StopSource("s")
	m.StopAllSources()
	if m.SourceFor("s") != nil || m.liveFor("s") != nil {
		t.Fatal("nil manager returned a writer/source")
	}
	if err := m.RegisterSource("s", nil); err == nil {
		t.Fatal("nil manager RegisterSource must fail")
	}
}

func TestManagerExportSkipsLiveWhenClosed(t *testing.T) {
	dir := t.TempDir()
	m := NewManager(Options{Enabled: true, Dir: dir})
	sess := session.NewSession(session.SessionOptions{ID: "closed"})
	t.Cleanup(sess.Close)
	m.StartLive(sess, "closed")
	m.StopLive("closed", sess)

	mem := &fakeHistoryMemory{}
	mem.set(types.Message{Role: "user", Content: "after close"})
	path, err := m.Export(context.Background(), "closed", mem)
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	msgs := readLiveTranscript(t, path)
	if len(msgs) != 1 || msgs[0].Message.Content != "after close" {
		t.Fatalf("point-in-time export = %+v", msgs)
	}
}
