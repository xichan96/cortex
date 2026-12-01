package session

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/xichan96/cortex/agent/question"
	"github.com/xichan96/cortex/agent/tools/builtin/runtime"
	"github.com/xichan96/cortex/agent/types"
	agentutils "github.com/xichan96/cortex/agent/utils"
)

// newTurnHelperSession builds a Session with just enough wiring to exercise the
// helpers extracted from executeWithInput. Its output channel is buffered so
// emit never blocks on a consumer.
func newTurnHelperSession(id string, cfg *Config) *Session {
	if cfg == nil {
		cfg = DefaultConfig()
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Session{
		id:                id,
		ctx:               ctx,
		cancel:            cancel,
		output:            make(chan *Event, 64),
		config:            cfg,
		observers:         map[string]Observer{},
		pendingQuestions:  make(map[string]*pendingQuestion),
		questionToolCalls: make(map[string]string),
	}
}

func drainEvents(s *Session) []*Event {
	var events []*Event
	for {
		select {
		case ev := <-s.output:
			events = append(events, ev)
		default:
			return events
		}
	}
}

func TestBeginTurn_CancelLifecycle(t *testing.T) {
	s := newTurnHelperSession("turn", nil)
	turnCtx, finish := s.beginTurn(context.Background())

	s.turnMu.Lock()
	cancel := s.cancelCurrentTurn
	s.turnMu.Unlock()
	if cancel == nil {
		t.Fatal("turn cancel was not registered")
	}

	cancel()
	select {
	case <-turnCtx.Done():
	default:
		t.Fatal("registered cancel did not cancel the turn context")
	}

	finish()
	s.turnMu.Lock()
	registered := s.cancelCurrentTurn
	s.turnMu.Unlock()
	if registered != nil {
		t.Error("cleanup did not clear the turn cancel registration")
	}
}

func TestBeginTurn_QuestionAskerInjection(t *testing.T) {
	cfg := DefaultConfig()
	cfg.QuestionBlocking = true
	blocking := newTurnHelperSession("blocking", cfg)
	ctx, finish := blocking.beginTurn(context.Background())
	defer finish()
	if _, ok := question.AskerFromContext(ctx); !ok {
		t.Fatal("blocking turn must carry a question asker")
	}

	plain := newTurnHelperSession("plain", DefaultConfig())
	plainCtx, plainFinish := plain.beginTurn(context.Background())
	defer plainFinish()
	if _, ok := question.AskerFromContext(plainCtx); ok {
		t.Error("non-blocking turn must not carry a question asker")
	}
}

type turnBudgetFake struct {
	can    bool
	resets int
}

func (f *turnBudgetFake) CanExecute(string) bool { return f.can }
func (f *turnBudgetFake) Reset(string)           { f.resets++ }

func TestCheckTurnBudget(t *testing.T) {
	t.Run("nil budget allows", func(t *testing.T) {
		s := newTurnHelperSession("budget-nil", nil)
		if resp := s.checkTurnBudget(); resp != nil {
			t.Fatalf("nil budget returned %+v", resp)
		}
		if evs := drainEvents(s); len(evs) != 0 {
			t.Fatalf("unexpected events: %+v", evs)
		}
	})

	t.Run("exhausted budget resets then rejects", func(t *testing.T) {
		s := newTurnHelperSession("budget-no", nil)
		budget := &turnBudgetFake{can: false}
		s.budget = budget
		resp := s.checkTurnBudget()
		if resp == nil || resp.Error == nil || resp.Error.Error() != "budget exceeded" {
			t.Fatalf("response = %+v, want budget error", resp)
		}
		if budget.resets != 1 {
			t.Errorf("resets = %d, want 1", budget.resets)
		}
		evs := drainEvents(s)
		if len(evs) != 1 || evs[0].Type != EventTypeError || evs[0].Error != "Budget exceeded" {
			t.Fatalf("events = %+v", evs)
		}
	})

	t.Run("available budget allows", func(t *testing.T) {
		s := newTurnHelperSession("budget-yes", nil)
		budget := &turnBudgetFake{can: true}
		s.budget = budget
		if resp := s.checkTurnBudget(); resp != nil {
			t.Fatalf("response = %+v", resp)
		}
		if budget.resets != 1 {
			t.Errorf("resets = %d, want 1", budget.resets)
		}
	})
}

func TestEmitTurnMessageSource(t *testing.T) {
	tests := []struct {
		name    string
		display string
		want    EventSource
	}{
		{"user input", "hello", EventSourceUser},
		{"subagent completion", subagentCompletionDisplay, EventSourceSubagent},
		{"question answer", questionAnswerDisplay, EventSourceSubagent},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newTurnHelperSession(tt.name, nil)
			s.emitTurnMessage(tt.display)
			evs := drainEvents(s)
			if len(evs) != 1 {
				t.Fatalf("events = %+v", evs)
			}
			ev := evs[0]
			if ev.Type != EventTypeMessage || ev.Content != tt.display || ev.Source != tt.want {
				t.Fatalf("event = %+v, want message %q source %q", ev, tt.display, tt.want)
			}
		})
	}
}

type scriptedFactory struct {
	result *agentutils.LoopDetectResult
	seen   agentutils.LoopDetectAction
}

func (f *scriptedFactory) RecordLoop(string, agentutils.LoopDetectAction) {}
func (f *scriptedFactory) RecordTokens(context.Context, string, int)      {}
func (f *scriptedFactory) Detect(_ context.Context, _ string, action agentutils.LoopDetectAction) *agentutils.LoopDetectResult {
	f.seen = action
	return f.result
}

func TestDetectInputLoop(t *testing.T) {
	t.Run("nil factory allows", func(t *testing.T) {
		s := newTurnHelperSession("loop-nofactory", nil)
		if resp := s.detectInputLoop(context.Background(), "x"); resp != nil {
			t.Fatalf("response = %+v", resp)
		}
	})

	t.Run("nil detector result allows", func(t *testing.T) {
		s := newTurnHelperSession("loop-nil", nil)
		s.factory = &scriptedFactory{}
		if resp := s.detectInputLoop(context.Background(), "x"); resp != nil {
			t.Fatalf("response = %+v", resp)
		}
	})

	t.Run("loop returns error response", func(t *testing.T) {
		factory := &scriptedFactory{result: &agentutils.LoopDetectResult{IsLoop: true, Suggestion: "stop repeating"}}
		s := newTurnHelperSession("loop-detect", nil)
		s.factory = factory
		resp := s.detectInputLoop(context.Background(), "again")
		if resp == nil || resp.Error == nil || resp.Error.Error() != "stop repeating" {
			t.Fatalf("response = %+v", resp)
		}
		if factory.seen.Type != "input" || factory.seen.Content != "again" {
			t.Errorf("detector saw %+v", factory.seen)
		}
		evs := drainEvents(s)
		if len(evs) != 1 || evs[0].Type != EventTypeError || evs[0].Error != "stop repeating" {
			t.Fatalf("events = %+v", evs)
		}
	})

	t.Run("repeat count without loop allows", func(t *testing.T) {
		s := newTurnHelperSession("loop-count", nil)
		s.factory = &scriptedFactory{result: &agentutils.LoopDetectResult{Count: 3}}
		if resp := s.detectInputLoop(context.Background(), "x"); resp != nil {
			t.Fatalf("response = %+v", resp)
		}
		if evs := drainEvents(s); len(evs) != 0 {
			t.Fatalf("unexpected events: %+v", evs)
		}
	})
}

func TestConsumeStream_CapturesLastResultAndText(t *testing.T) {
	s := newTurnHelperSession("stream", nil)
	want := &types.AgentResult{
		Output:    "hello",
		Usage:     types.Usage{TotalTokens: 7},
		StopCause: types.AgentStopCauseMaxIterations,
	}
	stream := make(chan types.StreamResult, 4)
	stream <- types.StreamResult{Type: "reasoning", Content: "think"}
	stream <- types.StreamResult{Type: "chunk", Content: "hel"}
	stream <- types.StreamResult{Type: "chunk", Content: "lo"}
	stream <- types.StreamResult{Type: "end", Result: want}
	close(stream)

	got, text, early := s.consumeStream(stream)
	if early != nil {
		t.Fatalf("early response = %+v", early)
	}
	if got != want {
		t.Fatalf("result = %+v, want %+v", got, want)
	}
	if text != "hello" {
		t.Fatalf("streamed text = %q, want %q", text, "hello")
	}

	evs := drainEvents(s)
	if len(evs) != 3 {
		t.Fatalf("events = %+v", evs)
	}
	if evs[0].Type != EventTypeThinking || evs[0].Content != "think" {
		t.Errorf("thinking event = %+v", evs[0])
	}
	if evs[1].Type != EventTypeMessage || evs[1].Content != "hel" || evs[2].Content != "lo" {
		t.Errorf("chunk events = %+v / %+v", evs[1], evs[2])
	}
}

func TestConsumeStream_StreamError(t *testing.T) {
	s := newTurnHelperSession("stream-err", nil)
	streamErr := errors.New("boom")
	stream := make(chan types.StreamResult, 2)
	stream <- types.StreamResult{
		Type:      "error",
		Error:     streamErr,
		StopCause: types.AgentStopCauseContextWindow,
	}
	stream <- types.StreamResult{Type: "end", Result: &types.AgentResult{Output: "ignored"}}
	close(stream)

	result, text, early := s.consumeStream(stream)
	if result != nil || text != "" {
		t.Fatalf("result = %+v, text = %q; want nil/empty", result, text)
	}
	if early == nil || !errors.Is(early.Error, streamErr) {
		t.Fatalf("early = %+v, want stream error", early)
	}

	evs := drainEvents(s)
	if len(evs) != 1 {
		t.Fatalf("events = %+v", evs)
	}
	if evs[0].Type != EventTypeError || evs[0].Error != "boom" ||
		evs[0].StopCause != string(types.AgentStopCauseContextWindow) {
		t.Fatalf("error event = %+v", evs[0])
	}
}

func TestForwardStreamResult_ToolEvents(t *testing.T) {
	s := newTurnHelperSession("tool-stream", nil)
	var streamed strings.Builder
	toolEvent := &types.ToolEvent{
		ToolName:   "bash",
		ToolCallID: "c1",
		Input:      map[string]interface{}{"delta": "par"},
	}
	s.forwardStreamResult(types.StreamResult{Type: "tool_call", ToolEvent: toolEvent}, &streamed)
	s.forwardStreamResult(types.StreamResult{Type: "tool_input_delta", ToolEvent: toolEvent}, &streamed)
	s.forwardStreamResult(types.StreamResult{Type: "tool_event", ToolEvent: &types.ToolEvent{
		Event: "tool_input_start", ToolName: "bash", ToolCallID: "c1",
	}}, &streamed)
	s.forwardStreamResult(types.StreamResult{Type: "unhandled", Content: "ignored"}, &streamed)

	if streamed.Len() != 0 {
		t.Errorf("non-chunk events wrote %q into the streamed text", streamed.String())
	}
	evs := drainEvents(s)
	if len(evs) != 3 {
		t.Fatalf("events = %+v", evs)
	}
	if evs[0].Type != EventTypeToolCall || evs[0].ToolName != "bash" {
		t.Errorf("tool_call event = %+v", evs[0])
	}
	if evs[1].Type != EventTypeToolInputDelta || evs[1].Content != "par" || evs[1].ToolCallID != "c1" {
		t.Errorf("tool_input_delta event = %+v", evs[1])
	}
	if evs[2].Type != EventTypeToolCall || evs[2].ToolCallID != "c1" {
		t.Errorf("tool_event call event = %+v", evs[2])
	}
}

func TestForwardToolEvent(t *testing.T) {
	t.Run("nil ignored", func(t *testing.T) {
		s := newTurnHelperSession("tool-nil", nil)
		s.forwardToolEvent(nil)
		if evs := drainEvents(s); len(evs) != 0 {
			t.Fatalf("unexpected events: %+v", evs)
		}
	})

	t.Run("lifecycle events", func(t *testing.T) {
		s := newTurnHelperSession("tool-life", nil)
		s.forwardToolEvent(&types.ToolEvent{Event: "tool_call", ToolName: "bash", ToolCallID: "c1"})
		s.forwardToolEvent(&types.ToolEvent{Event: "tool_result", ToolName: "bash", ToolCallID: "c1", Output: "ok"})
		s.forwardToolEvent(&types.ToolEvent{Event: "tool_error", ToolName: "bash", ToolCallID: "c1", Error: "bad"})
		evs := drainEvents(s)
		if len(evs) != 3 {
			t.Fatalf("events = %+v", evs)
		}
		if evs[0].Type != EventTypeToolCall || evs[0].ToolCallID != "c1" {
			t.Errorf("call event = %+v", evs[0])
		}
		if evs[1].Type != EventTypeToolResult || evs[1].ToolOutput != "ok" {
			t.Errorf("result event = %+v", evs[1])
		}
		if evs[2].Type != EventTypeError || evs[2].Content != "bad" {
			t.Errorf("error event = %+v", evs[2])
		}
	})

	t.Run("question result emits question before result", func(t *testing.T) {
		s := newTurnHelperSession("tool-question", nil)
		s.forwardToolEvent(&types.ToolEvent{
			Event:      "tool_result",
			ToolName:   "question",
			ToolCallID: "q1",
			Output:     runtime.SentinelQuestionResult{Ok: true, AskUser: true, Question: "continue?"},
		})
		evs := drainEvents(s)
		if len(evs) != 2 {
			t.Fatalf("events = %+v", evs)
		}
		if evs[0].Type != EventTypeQuestion || evs[0].Question != "continue?" || evs[0].ToolCallID != "q1" {
			t.Errorf("question event = %+v", evs[0])
		}
		if evs[1].Type != EventTypeToolResult || evs[1].ToolCallID != "q1" {
			t.Errorf("tool result event = %+v", evs[1])
		}
	})
}

func TestFinishTurnWithoutResult(t *testing.T) {
	t.Run("canceled turn surfaces error", func(t *testing.T) {
		s := newTurnHelperSession("finish-cancel", nil)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		resp := s.finishTurnWithoutResult(ctx)
		if !errors.Is(resp.Error, context.Canceled) {
			t.Fatalf("response error = %v, want canceled", resp.Error)
		}
		evs := drainEvents(s)
		if len(evs) != 2 || evs[0].Type != EventTypeError || evs[0].Error != "cancelled" || evs[1].Type != EventTypeDone {
			t.Fatalf("events = %+v", evs)
		}
	})

	t.Run("uncanceled turn emits only done", func(t *testing.T) {
		s := newTurnHelperSession("finish-ok", nil)
		resp := s.finishTurnWithoutResult(context.Background())
		if resp.Error != nil {
			t.Fatalf("response error = %v", resp.Error)
		}
		evs := drainEvents(s)
		if len(evs) != 1 || evs[0].Type != EventTypeDone {
			t.Fatalf("events = %+v", evs)
		}
	})
}

func TestEmitFinalOutput(t *testing.T) {
	tests := []struct {
		name     string
		out      string
		streamed string
		want     []string
	}{
		{"empty output", "", "abc", nil},
		{"nothing streamed", "abc", "", []string{"abc"}},
		{"identical", "abc", "abc", nil},
		{"streamed prefix", "abcdef", "abc", []string{"def"}},
		{"output already streamed", "def", "abcdef", nil},
		{"diverged", "xyz", "abc", []string{"xyz"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newTurnHelperSession(tt.name, nil)
			s.emitFinalOutput(&types.AgentResult{Output: tt.out}, tt.streamed)
			var got []string
			for _, ev := range drainEvents(s) {
				if ev.Type != EventTypeMessage {
					t.Fatalf("unexpected event type %s", ev.Type)
				}
				got = append(got, ev.Content)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("emitted %q, want %q", got, tt.want)
			}
		})
	}
}

func TestEmitTokenUsageAndDone(t *testing.T) {
	s := newTurnHelperSession("usage-none", nil)
	s.emitTokenUsage(&types.Usage{})
	s.emitDone("")
	evs := drainEvents(s)
	if len(evs) != 1 || evs[0].Type != EventTypeDone || evs[0].StopCause != "" {
		t.Fatalf("events = %+v", evs)
	}

	s = newTurnHelperSession("usage-some", nil)
	s.emitTokenUsage(&types.Usage{TotalTokens: 3})
	s.emitDone(types.AgentStopCauseMaxIterations)
	evs = drainEvents(s)
	if len(evs) != 2 {
		t.Fatalf("events = %+v", evs)
	}
	if evs[0].Type != EventTypeTokenUsage || evs[0].Usage == nil || evs[0].Usage.TotalTokens != 3 {
		t.Errorf("usage event = %+v", evs[0])
	}
	if evs[1].Type != EventTypeDone || evs[1].StopCause != string(types.AgentStopCauseMaxIterations) {
		t.Errorf("done event = %+v", evs[1])
	}
}

// plannerTestProvider reuses streamProvider's streaming methods and only
// overrides Chat, which CreatePlan calls.
type plannerTestProvider struct {
	streamProvider
	reply string
	err   error
}

func (p *plannerTestProvider) Chat(context.Context, []types.Message) (types.Message, error) {
	return types.Message{Content: p.reply}, p.err
}

func TestRunPlanner(t *testing.T) {
	const planJSON = `{"plan":{"goal":"g","steps":[{"index":0,"tool":"bash","input":{"cmd":"ls"}}]}}`

	t.Run("disabled planner is a no-op", func(t *testing.T) {
		s := newTurnHelperSession("plan-off", nil)
		if resp := s.runPlanner(context.Background(), "hi"); resp != nil {
			t.Fatalf("response = %+v", resp)
		}
		if evs := drainEvents(s); len(evs) != 0 {
			t.Fatalf("unexpected events: %+v", evs)
		}
	})

	t.Run("approved plan emits plan and steps", func(t *testing.T) {
		planner := NewPlannerHelper(true, "p", true, &plannerTestProvider{reply: planJSON}, nil)
		s := newTurnHelperSession("plan-ok", nil)
		s.planner = planner
		if resp := s.runPlanner(context.Background(), "hi"); resp != nil {
			t.Fatalf("response = %+v", resp)
		}
		evs := drainEvents(s)
		if len(evs) != 2 {
			t.Fatalf("events = %+v", evs)
		}
		if evs[0].Type != EventTypePlan || evs[0].Plan == nil || evs[0].Plan.Goal != "g" {
			t.Errorf("plan event = %+v", evs[0])
		}
		if evs[1].Type != EventTypePlanStep {
			t.Errorf("plan step event = %+v", evs[1])
		}
	})

	t.Run("rejected plan ends turn", func(t *testing.T) {
		planner := NewPlannerHelper(true, "p", false, &plannerTestProvider{reply: planJSON}, nil)
		planner.SetMode(PlanModeNever)
		s := newTurnHelperSession("plan-no", nil)
		s.planner = planner
		resp := s.runPlanner(context.Background(), "hi")
		if resp == nil || resp.Content != "Plan rejected by user" {
			t.Fatalf("response = %+v", resp)
		}
		evs := drainEvents(s)
		if len(evs) != 3 || evs[0].Type != EventTypePlan || evs[2].Type != EventTypeDone {
			t.Fatalf("events = %+v", evs)
		}
	})

	t.Run("plan error is emitted but turn continues", func(t *testing.T) {
		planner := NewPlannerHelper(true, "p", true, &plannerTestProvider{err: errors.New("llm down")}, nil)
		s := newTurnHelperSession("plan-err", nil)
		s.planner = planner
		if resp := s.runPlanner(context.Background(), "hi"); resp != nil {
			t.Fatalf("response = %+v", resp)
		}
		evs := drainEvents(s)
		if len(evs) != 1 || evs[0].Type != EventTypeError || !strings.Contains(evs[0].Error, "llm down") {
			t.Fatalf("events = %+v", evs)
		}
	})
}
