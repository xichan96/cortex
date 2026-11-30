package sessionproto

import (
	"encoding/json"
	"testing"

	"github.com/xichan96/cortex/agent/types"
	cortexsession "github.com/xichan96/cortex/dino/session"
)

func decodeData[T any](t *testing.T, env AgentEnvelope) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(env.Data, &out); err != nil {
		t.Fatalf("decode %s data: %v", env.Type, err)
	}
	return out
}

type mapperRecorder struct {
	created   int
	persisted []persistedRound
	ended     []string
	started   []string
	failures  []FailureInfo
}

type persistedRound struct {
	id, content, parts, state, reason string
}

func (r *mapperRecorder) ctx() MapperContext {
	return MapperContext{
		Create: func(parts []AgentMessagePart) (*OutboundMessage, error) {
			r.created++
			return &OutboundMessage{ID: "m1", Seq: 7}, nil
		},
		Persist: func(id, content, parts, state, reason string) error {
			r.persisted = append(r.persisted, persistedRound{id, content, parts, state, reason})
			return nil
		},
		OnRoundEnd:   func(state, reason string) { r.ended = append(r.ended, state+"/"+reason) },
		OnRoundStart: func(id string) { r.started = append(r.started, id) },
		OnFailure: func(info FailureInfo) {
			r.failures = append(r.failures, info)
		},
	}
}

func collectFrames(frames *[]AgentEnvelope) func(AgentEnvelope) {
	return func(env AgentEnvelope) { *frames = append(*frames, env) }
}

func frameTypes(frames []AgentEnvelope) []string {
	out := make([]string, 0, len(frames))
	for _, env := range frames {
		out = append(out, env.Type)
	}
	return out
}

func TestEventMapperTextRound(t *testing.T) {
	rec := &mapperRecorder{}
	m := NewEventMapper("conv-1", "u1")
	m.Bind(rec.ctx())

	var frames []AgentEnvelope
	emit := collectFrames(&frames)
	if !m.StartRound(emit) {
		t.Fatal("StartRound failed")
	}
	m.MapEvent(&cortexsession.Event{Type: cortexsession.EventTypeMessage, Content: "hello"}, emit)
	m.MapEvent(&cortexsession.Event{Type: cortexsession.EventTypeDone}, emit)

	want := []string{AgentEventMessageNew, AgentEventMessageDelta, AgentEventMessageFinalize}
	if got := frameTypes(frames); !equalStrings(got, want) {
		t.Fatalf("frames = %v, want %v", got, want)
	}
	if len(rec.persisted) != 1 {
		t.Fatalf("persisted = %+v", rec.persisted)
	}
	got := rec.persisted[0]
	if got.id != "m1" || got.content != "hello" || got.state != AgentMessageStateFinal || got.reason != "" {
		t.Fatalf("persisted = %+v", got)
	}
	// 同一消息的 new / delta / finalize 必须共用该消息的 seq。
	for _, env := range frames {
		if env.Seq == nil || *env.Seq != 7 {
			t.Fatalf("%s seq = %v, want 7", env.Type, env.Seq)
		}
	}
	if len(rec.started) != 1 || rec.started[0] != "m1" {
		t.Fatalf("started = %v", rec.started)
	}
	if len(rec.ended) != 1 || rec.ended[0] != AgentMessageStateFinal+"/" {
		t.Fatalf("ended = %v", rec.ended)
	}
	if len(rec.failures) != 0 {
		t.Fatalf("unexpected failures = %+v", rec.failures)
	}
}

func TestEventMapperStripsThinkingFromPersistedParts(t *testing.T) {
	rec := &mapperRecorder{}
	m := NewEventMapper("conv-1", "u1")
	m.Bind(rec.ctx())

	var frames []AgentEnvelope
	emit := collectFrames(&frames)
	m.StartRound(emit)
	m.MapEvent(&cortexsession.Event{Type: cortexsession.EventTypeThinking, Content: "先想"}, emit)
	m.MapEvent(&cortexsession.Event{Type: cortexsession.EventTypeMessage, Content: "答案"}, emit)
	m.MapEvent(&cortexsession.Event{Type: cortexsession.EventTypeDone}, emit)

	if len(rec.persisted) != 1 {
		t.Fatalf("persisted = %+v", rec.persisted)
	}
	if rec.persisted[0].content != "答案" {
		t.Fatalf("content = %q, want only the answer", rec.persisted[0].content)
	}
	parts := UnrollParts(rec.persisted[0].parts)
	if len(parts) != 1 || parts[0].Content != "答案" {
		t.Fatalf("persisted parts = %+v", parts)
	}
	// 流式帧仍然把思考标出来，客户端才能折叠展示。
	var sawThinking bool
	for _, env := range frames {
		if env.Type != AgentEventMessageDelta {
			continue
		}
		data := decodeData[MessageDeltaData](t, env)
		if data.Thinking != nil && *data.Thinking {
			sawThinking = true
		}
	}
	if !sawThinking {
		t.Fatal("thinking delta frame missing")
	}
}

func TestEventMapperEmptyRoundBecomesFailure(t *testing.T) {
	rec := &mapperRecorder{}
	m := NewEventMapper("conv-1", "u1")
	m.Bind(rec.ctx())

	var frames []AgentEnvelope
	m.StartRound(collectFrames(&frames))
	m.MapEvent(&cortexsession.Event{Type: cortexsession.EventTypeDone}, collectFrames(&frames))

	if len(rec.persisted) != 1 {
		t.Fatalf("persisted = %+v", rec.persisted)
	}
	got := rec.persisted[0]
	if got.state != AgentMessageStateFailed || got.reason != AgentFailReasonUnknown {
		t.Fatalf("state/reason = %s/%s", got.state, got.reason)
	}
	// 空轮次也要留一个 text 槽位，协议要求 parts 非空。
	parts := UnrollParts(got.parts)
	if len(parts) != 1 || parts[0].Type != AgentPartTypeText {
		t.Fatalf("parts = %+v", parts)
	}
}

func TestEventMapperCancelledRound(t *testing.T) {
	rec := &mapperRecorder{}
	m := NewEventMapper("conv-1", "u1")
	m.Bind(rec.ctx())

	var frames []AgentEnvelope
	emit := collectFrames(&frames)
	m.StartRound(emit)
	m.MarkCancelled()
	m.MapEvent(&cortexsession.Event{Type: cortexsession.EventTypeDone}, emit)

	if len(rec.persisted) != 1 || rec.persisted[0].state != AgentMessageStateCancelled {
		t.Fatalf("persisted = %+v", rec.persisted)
	}
	// 取消不是失败：不记录失败归因。
	if len(rec.failures) != 0 {
		t.Fatalf("failures = %+v", rec.failures)
	}
}

func TestEventMapperToolCallLifecycle(t *testing.T) {
	rec := &mapperRecorder{}
	m := NewEventMapper("conv-1", "u1")
	m.Bind(rec.ctx())

	var frames []AgentEnvelope
	emit := collectFrames(&frames)
	m.StartRound(emit)
	m.MapEvent(&cortexsession.Event{
		Type:       cortexsession.EventTypeToolCall,
		ToolCallID: "call-1",
		ToolName:   "Bash",
		ToolInput:  map[string]any{"command": "ls"},
	}, emit)
	m.MapEvent(&cortexsession.Event{
		Type:       cortexsession.EventTypeToolResult,
		ToolCallID: "call-1",
		ToolName:   "Bash",
		ToolOutput: "ok",
	}, emit)
	m.MapEvent(&cortexsession.Event{Type: cortexsession.EventTypeDone}, emit)

	var sawCall, sawResult bool
	for _, env := range frames {
		if env.Type != AgentEventToolCall {
			continue
		}
		data := decodeData[ToolCallData](t, env)
		switch data.State {
		case AgentToolStatePending:
			sawCall = true
		case AgentToolStateCompleted:
			sawResult = true
		}
	}
	if !sawCall || !sawResult {
		t.Fatalf("tool frames missing: %v", frameTypes(frames))
	}
	if len(rec.persisted) != 1 {
		t.Fatalf("persisted = %+v", rec.persisted)
	}
	parts := UnrollParts(rec.persisted[0].parts)
	if len(parts) != 1 || parts[0].Type != AgentPartTypeToolCall ||
		parts[0].Status == nil || *parts[0].Status != AgentToolStateCompleted {
		t.Fatalf("parts = %+v", parts)
	}
}

func TestEventMapperDoomLoopStopCause(t *testing.T) {
	rec := &mapperRecorder{}
	m := NewEventMapper("conv-1", "u1")
	m.Bind(rec.ctx())

	var frames []AgentEnvelope
	emit := collectFrames(&frames)
	m.StartRound(emit)
	m.MapEvent(&cortexsession.Event{
		Type:      cortexsession.EventTypeDone,
		StopCause: string(types.AgentStopCauseDoomLoop),
	}, emit)

	if len(rec.persisted) != 1 {
		t.Fatalf("persisted = %+v", rec.persisted)
	}
	got := rec.persisted[0]
	if got.state != AgentMessageStateFailed || got.reason == "" {
		t.Fatalf("state/reason = %s/%s", got.state, got.reason)
	}
	if len(rec.failures) != 1 || rec.failures[0].StopCause != string(types.AgentStopCauseDoomLoop) {
		t.Fatalf("failures = %+v", rec.failures)
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
