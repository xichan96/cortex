package sessionproto

import (
	"context"
	"encoding/json"
	"testing"
)

func TestSyncGapFromSQLite(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	user := &Message{ConversationID: "c1", Role: "user", Content: "hi", Parts: `[{"idx":0,"type":"text","content":"hi"}]`, State: "final", ClientMsgID: "cm1"}
	asst := &Message{ConversationID: "c1", Role: "assistant", Content: "ok", Parts: `[{"idx":0,"type":"text","content":"ok"},{"idx":1,"type":"tool_call","content":"Bash","status":"completed"}]`, State: "final"}
	if err := s.Append(ctx, user); err != nil {
		t.Fatal(err)
	}
	if err := s.Append(ctx, asst); err != nil {
		t.Fatal(err)
	}

	frames := SyncGap(ctx, s, "c1", 0, 10)
	if len(frames) != 3 {
		t.Fatalf("frames = %d, want 2 messages + done", len(frames))
	}
	var first MessageNewData
	if err := json.Unmarshal(frames[0].Data, &first); err != nil {
		t.Fatal(err)
	}
	if first.Message.Sender.Type != AgentPrincipalUser || first.Message.ClientMsgID != "cm1" {
		t.Fatalf("first = %+v", first.Message)
	}
	var second MessageNewData
	_ = json.Unmarshal(frames[1].Data, &second)
	if len(second.Message.Parts) != 2 || second.Message.Parts[1].Type != AgentPartTypeToolCall {
		t.Fatalf("parts = %+v", second.Message.Parts)
	}
	var done SyncGapDoneData
	_ = json.Unmarshal(frames[2].Data, &done)
	if done.NextSeq != 3 || done.HasMore {
		t.Fatalf("done = %+v", done)
	}

	// Only the tail after seq 1.
	frames = SyncGap(ctx, s, "c1", 1, 10)
	if len(frames) != 2 {
		t.Fatalf("tail frames = %d", len(frames))
	}
}

func TestSyncGapErrorReturnsDone(t *testing.T) {
	s := openTestStore(t)
	_ = s.Close()
	frames := SyncGap(context.Background(), s, "c1", 4, 10)
	if len(frames) != 1 || frames[0].Type != AgentEventSyncGapDone {
		t.Fatalf("frames = %+v", frames)
	}
	var done SyncGapDoneData
	_ = json.Unmarshal(frames[0].Data, &done)
	if done.NextSeq != 5 || done.HasMore {
		t.Fatalf("done = %+v", done)
	}
}
