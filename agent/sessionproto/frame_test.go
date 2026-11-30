package sessionproto

import (
	"encoding/json"
	"testing"
)

func TestFramePersistenceShape(t *testing.T) {
	p := Persistent(AgentEventMessageNew, "c1", 3, MessageNewData{})
	if p.Seq == nil || *p.Seq != 3 || p.ConvID == nil || *p.ConvID != "c1" {
		t.Fatalf("persistent = %+v", p)
	}
	tr := Transient(AgentEventUsage, "c1", AgentUsageData{Tokens: 1})
	if tr.Seq != nil || tr.ConvID == nil {
		t.Fatalf("transient = %+v", tr)
	}
	noConv := TransientNoConv(AgentEventAuthExpired, AuthExpiredData{Reason: "x"})
	if noConv.ConvID != nil || noConv.Seq != nil {
		t.Fatalf("noConv = %+v", noConv)
	}
	raw, _ := json.Marshal(tr)
	if string(raw) == "" {
		t.Fatal("empty frame")
	}
}

func TestSyncGapFrames(t *testing.T) {
	frames := SyncGapFrames("c1", 1, []AgentMessage{
		{ID: "m2", ConvID: "c1", Seq: 2},
		{ID: "m3", ConvID: "c1", Seq: 3},
	}, false)
	if len(frames) != 3 {
		t.Fatalf("frames = %d, want 3", len(frames))
	}
	if frames[0].Type != AgentEventMessageNew || *frames[0].Seq != 2 {
		t.Fatalf("first = %+v", frames[0])
	}
	var done SyncGapDoneData
	if err := json.Unmarshal(frames[2].Data, &done); err != nil {
		t.Fatal(err)
	}
	if done.NextSeq != 4 || done.HasMore {
		t.Fatalf("done = %+v", done)
	}
	// Empty page: next = since + 1.
	frames = SyncGapFrames("c1", 5, nil, false)
	_ = json.Unmarshal(frames[0].Data, &done)
	if done.NextSeq != 6 {
		t.Fatalf("empty page next = %d, want 6", done.NextSeq)
	}
}
