package sessionproto_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	sessionproto "github.com/xichan96/cortex/dino/session/proto"
	"github.com/xichan96/cortex/dino/session/store"
)

func openSyncGapStore(t *testing.T) *store.SQLite {
	t.Helper()
	s, err := store.OpenSQLite(filepath.Join(t.TempDir(), "protocol.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestSyncGapFromSQLite(t *testing.T) {
	ctx := context.Background()
	s := openSyncGapStore(t)
	user := &sessionproto.Message{ConversationID: "c1", Role: "user", Content: "hi", Parts: `[{"idx":0,"type":"text","content":"hi"}]`, State: "final", ClientMsgID: "cm1"}
	asst := &sessionproto.Message{ConversationID: "c1", Role: "assistant", Content: "ok", Parts: `[{"idx":0,"type":"text","content":"ok"},{"idx":1,"type":"tool_call","content":"Bash","status":"completed"}]`, State: "final"}
	if err := s.Append(ctx, user); err != nil {
		t.Fatal(err)
	}
	if err := s.Append(ctx, asst); err != nil {
		t.Fatal(err)
	}

	frames := sessionproto.SyncGap(ctx, s, "c1", 0, 10)
	if len(frames) != 3 {
		t.Fatalf("frames = %d, want 2 messages + done", len(frames))
	}
	var first sessionproto.MessageNewData
	if err := json.Unmarshal(frames[0].Data, &first); err != nil {
		t.Fatal(err)
	}
	if first.Message.Sender.Type != sessionproto.AgentPrincipalUser || first.Message.ClientMsgID != "cm1" {
		t.Fatalf("first = %+v", first.Message)
	}
	var second sessionproto.MessageNewData
	_ = json.Unmarshal(frames[1].Data, &second)
	if len(second.Message.Parts) != 2 || second.Message.Parts[1].Type != sessionproto.AgentPartTypeToolCall {
		t.Fatalf("parts = %+v", second.Message.Parts)
	}
	var done sessionproto.SyncGapDoneData
	_ = json.Unmarshal(frames[2].Data, &done)
	if done.NextSeq != 3 || done.HasMore {
		t.Fatalf("done = %+v", done)
	}

	// Only the tail after seq 1.
	frames = sessionproto.SyncGap(ctx, s, "c1", 1, 10)
	if len(frames) != 2 {
		t.Fatalf("tail frames = %d", len(frames))
	}
}

func TestSyncGapErrorReturnsDone(t *testing.T) {
	s := openSyncGapStore(t)
	_ = s.Close()
	frames := sessionproto.SyncGap(context.Background(), s, "c1", 4, 10)
	if len(frames) != 1 || frames[0].Type != sessionproto.AgentEventSyncGapDone {
		t.Fatalf("frames = %+v", frames)
	}
	var done sessionproto.SyncGapDoneData
	_ = json.Unmarshal(frames[0].Data, &done)
	if done.NextSeq != 5 || done.HasMore {
		t.Fatalf("done = %+v", done)
	}
}
