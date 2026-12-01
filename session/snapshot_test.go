package session

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/xichan96/cortex/agent/engine"
	"github.com/xichan96/cortex/agent/types"
)

// replayMemory is sessionFakeMemory plus the MemoryReplay capability the
// snapshot restore path requires.
type replayMemory struct {
	sessionFakeMemory
	replayed  []types.Message
	replayErr error
}

func (m *replayMemory) ReplayMessages(_ context.Context, msgs []types.Message) error {
	if m.replayErr != nil {
		return m.replayErr
	}
	m.replayed = append([]types.Message(nil), msgs...)
	return nil
}

func TestFileSnapshotRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "snap.json")
	want := &FileSnapshot{
		Version:              FileSnapshotVersion,
		SessionID:            "s1",
		Messages:             []types.Message{{Role: "user", Content: "hi"}},
		Usage:                types.Usage{TotalTokens: 12},
		MemoryCompletedTurns: 2,
	}
	if err := SaveFileSnapshot(path, want); err != nil {
		t.Fatalf("SaveFileSnapshot: %v", err)
	}
	got, err := LoadFileSnapshot(path)
	if err != nil {
		t.Fatalf("LoadFileSnapshot: %v", err)
	}
	if got.SessionID != want.SessionID || got.Version != want.Version ||
		got.Usage.TotalTokens != want.Usage.TotalTokens ||
		got.MemoryCompletedTurns != want.MemoryCompletedTurns ||
		len(got.Messages) != 1 || got.Messages[0].Content != "hi" {
		t.Fatalf("snapshot = %+v, want %+v", got, want)
	}
}

func TestFileSnapshotErrors(t *testing.T) {
	dir := t.TempDir()

	if err := SaveFileSnapshot(filepath.Join(dir, "nil.json"), nil); err == nil {
		t.Error("SaveFileSnapshot(nil) must fail")
	}
	if _, err := LoadFileSnapshot(filepath.Join(dir, "missing.json")); err == nil {
		t.Error("LoadFileSnapshot(missing) must fail")
	}

	badJSON := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(badJSON, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadFileSnapshot(badJSON); err == nil {
		t.Error("LoadFileSnapshot(invalid JSON) must fail")
	}

	oldVersion := filepath.Join(dir, "old.json")
	if err := os.WriteFile(oldVersion, []byte(`{"version":99}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadFileSnapshot(oldVersion); err == nil {
		t.Error("LoadFileSnapshot(unsupported version) must fail")
	}
}

func TestBuildAndApplySnapshot(t *testing.T) {
	ctx := context.Background()
	mem := &replayMemory{}
	mem.msgs = []types.Message{
		{Role: "user", Content: "one"},
		{Role: "assistant", Content: "two"},
	}
	eng := mustEngine(t, nil, engine.Options{Memory: mem})
	sess := NewSession(SessionOptions{ID: "snap", Agent: eng, Config: DefaultConfig()})
	t.Cleanup(sess.Close)

	snap, err := BuildSnapshotFromSession(ctx, sess)
	if err != nil {
		t.Fatalf("BuildSnapshotFromSession: %v", err)
	}
	if snap.SessionID != "snap" || snap.Version != FileSnapshotVersion || len(snap.Messages) != 2 {
		t.Fatalf("snapshot = %+v", snap)
	}

	mem2 := &replayMemory{}
	eng2 := mustEngine(t, nil, engine.Options{Memory: mem2})
	sess2 := NewSession(SessionOptions{ID: "snap", Agent: eng2, Config: DefaultConfig()})
	t.Cleanup(sess2.Close)

	if err := ApplySnapshotToSession(ctx, sess2, snap); err != nil {
		t.Fatalf("ApplySnapshotToSession: %v", err)
	}
	if len(mem2.replayed) != 2 || mem2.replayed[0].Content != "one" {
		t.Fatalf("replayed = %+v", mem2.replayed)
	}
}

func TestApplySnapshotWithoutMessages(t *testing.T) {
	eng := mustEngine(t, nil, engine.Options{})
	sess := NewSession(SessionOptions{ID: "snap-empty", Agent: eng, Config: DefaultConfig()})
	t.Cleanup(sess.Close)

	snap := &FileSnapshot{Version: FileSnapshotVersion, SessionID: "snap-empty"}
	if err := ApplySnapshotToSession(context.Background(), sess, snap); err != nil {
		t.Fatalf("ApplySnapshotToSession: %v", err)
	}
}

func TestSnapshotErrors(t *testing.T) {
	ctx := context.Background()

	if _, err := BuildSnapshotFromSession(ctx, nil); err == nil {
		t.Error("BuildSnapshotFromSession(nil) must fail")
	}

	snap := &FileSnapshot{Version: FileSnapshotVersion, SessionID: "s"}

	eng := mustEngine(t, nil, engine.Options{})
	sess := NewSession(SessionOptions{ID: "s", Agent: eng, Config: DefaultConfig()})
	t.Cleanup(sess.Close)

	if err := ApplySnapshotToSession(ctx, nil, snap); err == nil {
		t.Error("nil session must fail")
	}
	if err := ApplySnapshotToSession(ctx, sess, nil); err == nil {
		t.Error("nil snapshot must fail")
	}
	if err := ApplySnapshotToSession(ctx, sess, &FileSnapshot{SessionID: "other"}); err == nil {
		t.Error("session id mismatch must fail")
	}

	noAgent := NewSession(SessionOptions{ID: "s", Config: DefaultConfig()})
	t.Cleanup(noAgent.Close)
	if err := ApplySnapshotToSession(ctx, noAgent, snap); err == nil {
		t.Error("session without agent must fail")
	}

	withMsgs := &FileSnapshot{Version: FileSnapshotVersion, SessionID: "s",
		Messages: []types.Message{{Role: "user", Content: "x"}}}
	if err := ApplySnapshotToSession(ctx, sess, withMsgs); err == nil {
		t.Error("messages without memory must fail")
	}

	plainMem := &sessionFakeMemory{msgs: []types.Message{{Role: "user", Content: "x"}}}
	plainEng := mustEngine(t, nil, engine.Options{Memory: plainMem})
	plainSess := NewSession(SessionOptions{ID: "s", Agent: plainEng, Config: DefaultConfig()})
	t.Cleanup(plainSess.Close)
	if err := ApplySnapshotToSession(ctx, plainSess, withMsgs); err == nil {
		t.Error("memory without MemoryReplay must fail")
	}

	brokenMem := &replayMemory{replayErr: errors.New("replay down")}
	brokenEng := mustEngine(t, nil, engine.Options{Memory: brokenMem})
	brokenSess := NewSession(SessionOptions{ID: "s", Agent: brokenEng, Config: DefaultConfig()})
	t.Cleanup(brokenSess.Close)
	if err := ApplySnapshotToSession(ctx, brokenSess, withMsgs); err == nil {
		t.Error("replay error must surface")
	}
}
