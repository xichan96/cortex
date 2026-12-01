package sessionproto

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/session"
)

// flexibleRecorder extends mapperRecorder with question registration and
// injectable create/persist failures.
type flexibleRecorder struct {
	mapperRecorder
	questions []*PendingQuestion
	cleared   []string
	usages    []int64
	createErr error
	persistEr error
}

func (r *flexibleRecorder) ctx() MapperContext {
	return MapperContext{
		Create: func([]AgentMessagePart) (*OutboundMessage, error) {
			r.created++
			if r.createErr != nil {
				return nil, r.createErr
			}
			return &OutboundMessage{ID: "m1", Seq: 7}, nil
		},
		Persist: func(id, content, parts, state, reason string) error {
			r.persisted = append(r.persisted, persistedRound{id, content, parts, state, reason})
			return r.persistEr
		},
		OnUsage:          func(tokens int64) { r.usages = append(r.usages, tokens) },
		OnRoundEnd:       func(state, reason string) { r.ended = append(r.ended, state+"/"+reason) },
		OnRoundStart:     func(id string) { r.started = append(r.started, id) },
		OnFailure:        func(info FailureInfo) { r.failures = append(r.failures, info) },
		RegisterQuestion: func(q *PendingQuestion) { r.questions = append(r.questions, q) },
		ClearQuestions:   func(id string) { r.cleared = append(r.cleared, id) },
	}
}

func newBoundMapper(rec *flexibleRecorder) *EventMapper {
	m := NewEventMapper("conv-1", "u1")
	m.Bind(rec.ctx())
	return m
}

func TestMapperIdleMessageIDAndAbort(t *testing.T) {
	var nilMapper *EventMapper
	if _, ok := nilMapper.TryIdleFor(time.Now()); ok {
		t.Fatal("nil mapper must not report idle")
	}

	rec := &flexibleRecorder{}
	m := newBoundMapper(rec)
	if got := m.MessageID(); got != "" {
		t.Fatalf("MessageID before start = %q", got)
	}
	if !m.StartRound(func(AgentEnvelope) {}) {
		t.Fatal("StartRound failed")
	}
	if got := m.MessageID(); got != "m1" {
		t.Fatalf("MessageID = %q", got)
	}

	m.StartedAt = time.Now().Add(-2 * time.Second)
	m.LastEventAt = time.Time{}
	if idle := m.IdleFor(time.Now()); idle < time.Second {
		t.Fatalf("idle from StartedAt = %v", idle)
	}
	if idle, ok := m.TryIdleFor(m.StartedAt.Add(-time.Hour)); !ok || idle != 0 {
		t.Fatalf("TryIdleFor past ref = %v/%v", idle, ok)
	}
	m.Mu.Lock()
	if _, ok := m.TryIdleFor(time.Now()); ok {
		t.Fatal("TryIdleFor must fail fast while the lock is held")
	}
	m.Mu.Unlock()

	rec2 := &flexibleRecorder{}
	m2 := newBoundMapper(rec2)
	m2.StartRound(collectFrames(new([]AgentEnvelope)))
	m2.LastEventAt = time.Now()
	if m2.FinalizeIfIdle(time.Now(), time.Second, func(AgentEnvelope) {}, AgentMessageStateFinal, "") {
		t.Fatal("recent activity must not finalize")
	}
	m2.LastEventAt = time.Now().Add(-5 * time.Second)
	if !m2.FinalizeIfIdle(time.Now(), time.Second, func(AgentEnvelope) {}, AgentMessageStateFinal, "") {
		t.Fatal("stale round should finalize")
	}
	if m2.FinalizeIfIdle(time.Now(), time.Second, func(AgentEnvelope) {}, AgentMessageStateFinal, "") {
		t.Fatal("already finalized round must not finalize twice")
	}

	rec3 := &flexibleRecorder{}
	m3 := newBoundMapper(rec3)
	m3.StartRound(collectFrames(new([]AgentEnvelope)))
	m3.AbortRound(func(AgentEnvelope) {}, "delivery failed")
	if len(rec3.persisted) != 1 || rec3.persisted[0].state != AgentMessageStateFailed ||
		rec3.persisted[0].reason != "delivery failed" {
		t.Fatalf("abort persisted = %+v", rec3.persisted)
	}
}

func TestMapperCreateFailure(t *testing.T) {
	rec := &flexibleRecorder{createErr: errors.New("db down")}
	m := newBoundMapper(rec)
	if m.StartRound(func(AgentEnvelope) {}) {
		t.Fatal("StartRound must fail when Create fails")
	}
	var frames []AgentEnvelope
	m.MapEvent(&session.Event{Type: session.EventTypeMessage, Content: "hi"}, collectFrames(&frames))
	if len(frames) != 0 {
		t.Fatalf("frames on create failure = %+v", frames)
	}
	// Finalize with no message: create fails, round still ends.
	m.Finalize(collectFrames(&frames), AgentMessageStateFinal, "")
	if len(rec.persisted) != 0 {
		t.Fatalf("persisted = %+v", rec.persisted)
	}
	if len(rec.ended) != 1 {
		t.Fatalf("ended = %+v", rec.ended)
	}
}

func TestMapperToolInputDeltaAndToolArgs(t *testing.T) {
	rec := &flexibleRecorder{}
	m := newBoundMapper(rec)
	var frames []AgentEnvelope
	emit := collectFrames(&frames)
	if !m.StartRound(emit) {
		t.Fatal("StartRound")
	}
	m.MapEvent(&session.Event{Type: session.EventTypeToolInputDelta, ToolCallID: "tc", ToolName: "Bash", Content: `{"cmd"`}, emit)
	m.MapEvent(&session.Event{Type: session.EventTypeToolInputDelta, ToolCallID: "tc", ToolName: "Bash", Content: `:"ls"}`}, emit)
	if len(frames) != 3 {
		t.Fatalf("frames = %v", frameTypes(frames))
	}
	for _, env := range frames[1:] {
		if env.Type != AgentEventToolCall {
			t.Fatalf("frame type = %s", env.Type)
		}
	}
	data := decodeData[ToolCallData](t, frames[2])
	if data.Args == nil || *data.Args != `{"cmd":"ls"}` {
		t.Fatalf("accumulated args = %v", data.Args)
	}

	idx := 0
	if got := m.ArgsSoFar(idx); got != `{"cmd":"ls"}` {
		t.Fatalf("ArgsSoFar = %q", got)
	}
	m.SetToolArgs(idx, "override")
	if got := m.ArgsSoFar(idx); got != "override" {
		t.Fatalf("SetToolArgs = %q", got)
	}
	m.SetToolArgs(-1, "x")
	m.SetToolArgs(99, "x")
	if got := m.ArgsSoFar(99); got != "" {
		t.Fatalf("out-of-range ArgsSoFar = %q", got)
	}
	m.UpdateTool(-1, "x", "", "")
	m.UpdateTool(99, "x", "", "")
	if len(m.Parts) == 0 || m.Parts[0].Args == nil || *m.Parts[0].Args != "override" {
		t.Fatalf("unexpected parts after out-of-range update: %+v", m.Parts)
	}
}

func TestMapperPartsViewAndMarkers(t *testing.T) {
	m := NewEventMapper("c", "u")
	m.AppendText("plain", false)
	m.AppendText(ThinkingPrefix+"think", true)
	view := m.NewPartsView()
	if len(view) != 2 || view[1].Content != "" || view[0].Content != "plain" {
		t.Fatalf("view = %+v", view)
	}
	if m.TextMarker(0) != TextPartMarker || m.TextMarker(1) != ThinkingPartMarker {
		t.Fatal("text markers wrong")
	}
	if !strings.HasPrefix(m.Parts[1].Content, ThinkingPrefix) {
		t.Fatal("thinking prefix missing")
	}
}

func TestMapperQuestionApprovalCompaction(t *testing.T) {
	rec := &flexibleRecorder{}
	m := newBoundMapper(rec)
	var frames []AgentEnvelope
	emit := collectFrames(&frames)
	m.StartRound(emit)

	m.MapEvent(&session.Event{
		Type: session.EventTypeQuestion, Question: "Which?", QuestionID: "qid",
		ToolCallID: "tc", ToolName: "question", QuestionPending: true,
		Content: "user asked", Source: session.EventSourceUser,
	}, emit)
	if len(rec.questions) != 1 || rec.questions[0].QuestionID != "qid" {
		t.Fatalf("registered questions = %+v", rec.questions)
	}
	var sawQuestion bool
	for _, env := range frames {
		if env.Type == AgentEventQuestionRequest {
			sawQuestion = true
			d := decodeData[QuestionRequestData](t, env)
			if d.QuestionID != "qid" || !d.QuestionPending || len(d.Questions) != 1 {
				t.Fatalf("question data = %+v", d)
			}
		}
	}
	if !sawQuestion {
		t.Fatal("question.request frame missing")
	}

	// Non-pending approval is policy noise; suppressed approval is auto mode.
	m.MapEvent(&session.Event{Type: session.EventTypeApproval, ToolName: "Bash"}, emit)
	m.SuppressApprovalUI = true
	m.MapEvent(&session.Event{Type: session.EventTypeApproval, ApprovalPending: true, ToolName: "Bash", Content: "{}"}, emit)
	m.SuppressApprovalUI = false
	m.MapEvent(&session.Event{Type: session.EventTypeApproval, ApprovalPending: true, ToolName: "Bash", Content: "{}", RequestID: "req-1"}, emit)
	var approval *ApprovalRequestData
	for _, env := range frames {
		if env.Type == AgentEventApprovalRequest {
			d := decodeData[ApprovalRequestData](t, env)
			approval = &d
		}
	}
	if approval == nil || approval.ApprovalID != "req-1" || approval.Tool != "Bash" {
		t.Fatalf("approval = %+v", approval)
	}

	m.MapEvent(&session.Event{Type: session.EventTypeCompaction}, emit)
	m.MapEvent(&session.Event{Type: session.EventTypeCompaction, Compaction: &session.CompactionInfo{
		Reason: "threshold", Compacted: 3, Kept: 2, SummaryLen: 10, UsedLLM: true,
	}}, emit)
	var sawCompaction bool
	for _, env := range frames {
		if env.Type == AgentEventCompaction {
			sawCompaction = true
			d := decodeData[AgentCompactionData](t, env)
			if d.Reason != "threshold" || d.Compacted != 3 || d.Kept != 2 || !d.UsedLLM {
				t.Fatalf("compaction = %+v", d)
			}
		}
	}
	if !sawCompaction {
		t.Fatal("compaction frame missing")
	}
}

func TestMapperTokenUsage(t *testing.T) {
	rec := &flexibleRecorder{}
	m := newBoundMapper(rec)
	var frames []AgentEnvelope
	emit := collectFrames(&frames)
	m.MapEvent(&session.Event{Type: session.EventTypeTokenUsage}, emit)
	m.MapEvent(&session.Event{Type: session.EventTypeTokenUsage, Usage: &types.Usage{}}, emit)
	m.MapEvent(&session.Event{Type: session.EventTypeTokenUsage, Usage: &types.Usage{
		PromptTokens: 3, CompletionTokens: 4, CachedTokens: 1, CacheCreationTokens: 2, ReasoningTokens: 1,
	}}, emit)
	if len(frames) != 1 {
		t.Fatalf("frames = %v", frameTypes(frames))
	}
	d := decodeData[AgentUsageData](t, frames[0])
	if d.Tokens != 7 || d.PromptTokens != 3 || d.CompletionTokens != 4 || d.CacheWriteTokens != 2 {
		t.Fatalf("usage = %+v", d)
	}
	if len(rec.usages) != 1 || rec.usages[0] != 7 {
		t.Fatalf("OnUsage = %v", rec.usages)
	}

	// Explicit total wins over the prompt+completion fallback.
	frames = nil
	m.MapEvent(&session.Event{Type: session.EventTypeTokenUsage, Usage: &types.Usage{TotalTokens: 99}}, emit)
	if d := decodeData[AgentUsageData](t, frames[0]); d.Tokens != 99 {
		t.Fatalf("total = %d", d.Tokens)
	}
}

func TestMapperToolResultVariants(t *testing.T) {
	rec := &flexibleRecorder{}
	m := newBoundMapper(rec)
	var frames []AgentEnvelope
	emit := collectFrames(&frames)

	// No assistant message yet: tool results are ignored.
	m.MapEvent(&session.Event{Type: session.EventTypeToolResult, ToolName: "Bash", ToolOutput: "x"}, emit)
	if len(frames) != 0 {
		t.Fatalf("frames before message = %v", frameTypes(frames))
	}
	m.StartRound(emit)

	// Legacy question sentinel result is not a real answer.
	m.MapEvent(&session.Event{Type: session.EventTypeToolResult, ToolName: "question", ToolCallID: "q1", ToolOutput: `{"ok":true,"question":"?"}`}, emit)
	if len(frames) != 1 { // only message.new
		t.Fatalf("frames = %v", frameTypes(frames))
	}

	// Blocking-mode answers are persisted as a tool result.
	m.MapEvent(&session.Event{Type: session.EventTypeToolResult, ToolName: "question", ToolCallID: "q2",
		ToolOutput: `{"answers":{"q":["a"]}}`}, emit)
	last := frames[len(frames)-1]
	d := decodeData[ToolCallData](t, last)
	if d.State != AgentToolStateCompleted || d.Result == nil || !strings.Contains(*d.Result, "answers") {
		t.Fatalf("answer result = %+v", d)
	}

	// Declined answers are normalized.
	m.MapEvent(&session.Event{Type: session.EventTypeToolResult, ToolName: "question", ToolCallID: "q3",
		ToolOutput: `{"answers":{"q":["` + QuestionDeclinedAnswer + `"]}}`}, emit)
	d = decodeData[ToolCallData](t, frames[len(frames)-1])
	if d.Result == nil || *d.Result != MarshalQuestionDeclined() {
		t.Fatalf("declined result = %v", d.Result)
	}

	// Regular tool result with non-string output.
	m.MapEvent(&session.Event{Type: session.EventTypeToolResult, ToolName: "Bash", ToolCallID: "b1",
		ToolOutput: map[string]any{"k": "v"}}, emit)
	d = decodeData[ToolCallData](t, frames[len(frames)-1])
	if d.Result == nil || *d.Result != `{"k":"v"}` {
		t.Fatalf("map result = %v", d.Result)
	}
}

func TestMapperErrorsAndFinalizedState(t *testing.T) {
	rec := &flexibleRecorder{}
	m := newBoundMapper(rec)
	var frames []AgentEnvelope
	emit := collectFrames(&frames)

	// Tool error before the message exists is ignored.
	m.MapEvent(&session.Event{Type: session.EventTypeError, ToolName: "Bash", Error: "boom"}, emit)
	if len(frames) != 0 {
		t.Fatalf("frames = %v", frameTypes(frames))
	}

	m.StartRound(emit)
	m.MapEvent(&session.Event{Type: session.EventTypeToolCall, ToolCallID: "tc", ToolName: "Bash"}, emit)
	m.MapEvent(&session.Event{Type: session.EventTypeError, ToolCallID: "tc", ToolName: "Bash", Content: "failed: ", Error: "boom"}, emit)
	last := decodeData[ToolCallData](t, frames[len(frames)-1])
	if last.State != AgentToolStateFailed || last.Result == nil || *last.Result != "failed: boom" {
		t.Fatalf("tool error frame = %+v", last)
	}

	// A late event after Finalize is dropped.
	m.MapEvent(&session.Event{Type: session.EventTypeDone}, emit)
	before := len(frames)
	m.MapEvent(&session.Event{Type: session.EventTypeMessage, Content: "late"}, emit)
	if len(frames) != before {
		t.Fatal("finalized mapper must ignore late events")
	}
}

func TestMapperFailurePaths(t *testing.T) {
	t.Run("cancelled error", func(t *testing.T) {
		rec := &flexibleRecorder{}
		m := newBoundMapper(rec)
		var frames []AgentEnvelope
		emit := collectFrames(&frames)
		m.StartRound(emit)
		m.MarkCancelled()
		m.MapEvent(&session.Event{Type: session.EventTypeError, Error: "cancelled"}, emit)
		if rec.persisted[0].state != AgentMessageStateCancelled {
			t.Fatalf("state = %s", rec.persisted[0].state)
		}
	})
	t.Run("empty round keeps error text", func(t *testing.T) {
		rec := &flexibleRecorder{}
		m := newBoundMapper(rec)
		var frames []AgentEnvelope
		emit := collectFrames(&frames)
		m.StartRound(emit)
		m.MapEvent(&session.Event{Type: session.EventTypeError, Error: "upstream timeout"}, emit)
		if len(rec.persisted) != 1 || rec.persisted[0].state != AgentMessageStateFailed {
			t.Fatalf("persisted = %+v", rec.persisted)
		}
		if !strings.Contains(rec.persisted[0].content, "upstream timeout") {
			t.Fatalf("content = %q", rec.persisted[0].content)
		}
		if rec.persisted[0].reason != AgentFailReasonTimeout {
			t.Fatalf("reason = %q", rec.persisted[0].reason)
		}
		if len(rec.cleared) != 1 || rec.cleared[0] != "m1" {
			t.Fatalf("cleared = %v", rec.cleared)
		}
	})
	t.Run("failure without message persists placeholder", func(t *testing.T) {
		rec := &flexibleRecorder{}
		m := newBoundMapper(rec)
		var frames []AgentEnvelope
		m.Finalize(collectFrames(&frames), AgentMessageStateFailed, AgentFailReasonUnknown)
		if len(rec.persisted) != 1 || rec.persisted[0].content == "" {
			t.Fatalf("persisted = %+v", rec.persisted)
		}
		if len(rec.failures) != 1 {
			t.Fatalf("failures = %+v", rec.failures)
		}
	})
	t.Run("persist failure marks failed", func(t *testing.T) {
		rec := &flexibleRecorder{persistEr: errors.New("disk full")}
		m := newBoundMapper(rec)
		var frames []AgentEnvelope
		emit := collectFrames(&frames)
		m.StartRound(emit)
		m.MapEvent(&session.Event{Type: session.EventTypeMessage, Content: "answer"}, emit)
		m.MapEvent(&session.Event{Type: session.EventTypeDone}, emit)
		if len(rec.persisted) != 2 {
			t.Fatalf("persisted = %+v", rec.persisted)
		}
		if rec.persisted[1].state != AgentMessageStateFailed || rec.persisted[1].reason != AgentFailReasonUnknown {
			t.Fatalf("repair persist = %+v", rec.persisted[1])
		}
		last := decodeData[MessageFinalizeData](t, frames[len(frames)-1])
		if last.State != AgentMessageStateFailed {
			t.Fatalf("finalize state = %s", last.State)
		}
	})
	t.Run("max iterations truncates", func(t *testing.T) {
		rec := &flexibleRecorder{}
		m := newBoundMapper(rec)
		var frames []AgentEnvelope
		emit := collectFrames(&frames)
		m.StartRound(emit)
		m.MapEvent(&session.Event{Type: session.EventTypeMessage, Content: "partial"}, emit)
		m.MapEvent(&session.Event{Type: session.EventTypeDone, StopCause: string(types.AgentStopCauseMaxIterations)}, emit)
		if rec.persisted[0].state != AgentMessageStateFailed || rec.persisted[0].reason != AgentFailReasonTimeout {
			t.Fatalf("persisted = %+v", rec.persisted[0])
		}
		if rec.persisted[0].content != "partial" {
			t.Fatalf("content = %q", rec.persisted[0].content)
		}
	})
}

func TestMapperMessageAndThinkingSources(t *testing.T) {
	rec := &flexibleRecorder{}
	m := newBoundMapper(rec)
	var frames []AgentEnvelope
	emit := collectFrames(&frames)
	m.StartRound(emit)
	m.MapEvent(&session.Event{Type: session.EventTypeMessage, Source: session.EventSourceUser, Content: "echo"}, emit)
	m.MapEvent(&session.Event{Type: session.EventTypeMessage, Source: session.EventSourceSubagent, Content: "echo"}, emit)
	m.MapEvent(&session.Event{Type: session.EventTypeThinking, Thinking: "deep"}, emit)
	if len(frames) != 2 { // one thinking delta after the start frame; echoes skipped
		t.Fatalf("frames = %v", frameTypes(frames))
	}
	d := decodeData[MessageDeltaData](t, frames[1])
	if d.Delta != "deep" || d.Thinking == nil || !*d.Thinking {
		t.Fatalf("thinking delta = %+v", d)
	}
}

func TestMarshalHelpersAndHooks(t *testing.T) {
	if marshalToolInput(nil) != "" {
		t.Fatal("nil input must marshal to empty")
	}
	if got := marshalToolInput(map[string]any{"a": 1}); got != `{"a":1}` {
		t.Fatalf("marshalToolInput = %q", got)
	}
	if got := marshalToolInput(map[string]any{"bad": make(chan int)}); got != "" {
		t.Fatalf("unmarshalable input = %q", got)
	}
	if stringifyToolOutput(nil) != "" || stringifyToolOutput("x") != "x" {
		t.Fatal("stringify scalar")
	}
	if got := stringifyToolOutput(map[string]int{"a": 1}); got != `{"a":1}` {
		t.Fatalf("stringify map = %q", got)
	}
	if got := stringifyToolOutput(make(chan int)); got == "" {
		t.Fatal("stringify unmarshalable fell back to empty")
	}
	if optStr("") != nil || optStr("x") == nil {
		t.Fatal("optStr mapping wrong")
	}
	if got := boolPtr(true); got == nil || !*got {
		t.Fatal("boolPtr")
	}
	if got := serverClientMsgID("m1"); got != "srv:m1" {
		t.Fatalf("serverClientMsgID = %q", got)
	}

	// Nil mapper / empty URL / empty tool are all no-ops.
	var nilMapper *EventMapper
	nilMapper.fireToolHook("Bash", AgentToolStateCompleted, "{}")
	m := NewEventMapper("c", "u")
	m.fireToolHook("", AgentToolStateCompleted, "{}")
	m.fireToolHook("Bash", AgentToolStateCompleted, "{}")

	delivered := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case delivered <- struct{}{}:
		default:
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	m.ToolHookURL = srv.URL
	m.fireToolHook("Bash", AgentToolStateCompleted, `{"a":1}`)
	select {
	case <-delivered:
	case <-time.After(2 * time.Second):
		t.Fatal("tool hook not delivered")
	}
}

func TestMapperConcurrentMapEvent(t *testing.T) {
	rec := &flexibleRecorder{}
	m := newBoundMapper(rec)
	m.StartRound(func(AgentEnvelope) {})
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				m.MapEvent(&session.Event{Type: session.EventTypeMessage, Content: "x"}, func(AgentEnvelope) {})
			}
		}()
	}
	wg.Wait()
	if len(m.Parts) == 0 {
		t.Fatal("no parts accumulated")
	}
	// Finalize after the concurrent wave still produces one persisted round.
	m.MapEvent(&session.Event{Type: session.EventTypeDone}, func(AgentEnvelope) {})
	if len(rec.persisted) != 1 {
		t.Fatalf("persisted = %+v", rec.persisted)
	}
}

func TestMapperMapEventIgnoresNil(t *testing.T) {
	m := NewEventMapper("c", "u")
	m.MapEvent(nil, func(AgentEnvelope) {})
	if m.LastEventAt.IsZero() == false {
		t.Fatal("nil event must not update LastEventAt")
	}
}

func TestMapperArgsSoFarNilArgs(t *testing.T) {
	m := NewEventMapper("c", "u")
	m.Parts = []AgentMessagePart{{Idx: 0, Type: AgentPartTypeToolCall, Content: "Bash"}}
	if got := m.ArgsSoFar(0); got != "" {
		t.Fatalf("nil args = %q", got)
	}
}

func TestNewPartsViewEmptyAndSnapshotFallback(t *testing.T) {
	m := NewEventMapper("c", "u")
	m.Msg = &OutboundMessage{ID: "m1", Seq: 1}
	view := m.NewPartsView()
	if len(view) != 1 || view[0].Type != AgentPartTypeText || view[0].Content != "" {
		t.Fatalf("empty view = %+v", view)
	}
	snap := m.Snapshot(AgentMessageStateStreaming)
	if len(snap.Parts) != 1 || snap.Parts[0].Type != AgentPartTypeText {
		t.Fatalf("snapshot = %+v", snap)
	}
	if snap.ClientMsgID != "srv:m1" {
		t.Fatalf("client_msg_id = %q", snap.ClientMsgID)
	}
}
