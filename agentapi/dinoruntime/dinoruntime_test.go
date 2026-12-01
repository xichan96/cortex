package dinoruntime

import (
	"context"
	"errors"
	"testing"

	cortextypes "github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/agentapi"
	cortexsession "github.com/xichan96/cortex/dino/session"
	sessionproto "github.com/xichan96/cortex/dino/session/proto"
)

type fakeMemory struct{ cleared bool }

func (m *fakeMemory) LoadMemoryVariables(context.Context) (map[string]interface{}, error) {
	return nil, nil
}
func (m *fakeMemory) SaveContext(context.Context, map[string]interface{}, map[string]interface{}) error {
	return nil
}
func (m *fakeMemory) Clear(context.Context) error {
	m.cleared = true
	return nil
}
func (m *fakeMemory) GetChatHistory(context.Context) ([]cortextypes.Message, error) {
	return nil, nil
}
func (m *fakeMemory) CompressMemory(context.Context, cortextypes.LLMProvider, int) error {
	return nil
}

type fakeSession struct {
	input     chan interface{}
	output    chan *cortexsession.Event
	memory    *fakeMemory
	canceled  bool
	closed    bool
	compact   *cortexsession.CompactResult
	notified  string
	question  string
	answers   map[string][]string
	closeHook []string
}

func newFakeSession() *fakeSession {
	return &fakeSession{
		input:  make(chan interface{}, 1),
		output: make(chan *cortexsession.Event),
		memory: &fakeMemory{},
	}
}

func (s *fakeSession) Input() chan<- interface{}             { return s.input }
func (s *fakeSession) CancelCurrentTurn()                    { s.canceled = true }
func (s *fakeSession) Output() <-chan *cortexsession.Event   { return s.output }
func (s *fakeSession) Close()                                { s.closed = true; s.closeHook = append(s.closeHook, "session") }
func (s *fakeSession) Context() context.Context              { return context.Background() }
func (s *fakeSession) GetMemory() cortextypes.MemoryProvider { return s.memory }
func (s *fakeSession) Compact(context.Context) (*cortexsession.CompactResult, error) {
	return s.compact, nil
}
func (s *fakeSession) CompactWithInstructions(context.Context, string) (*cortexsession.CompactResult, error) {
	return s.compact, nil
}
func (s *fakeSession) NotifyCompaction(reason string, _ cortexsession.CompactResult) {
	s.notified = reason
}
func (s *fakeSession) AnswerQuestionWithData(id string, answers map[string][]string) error {
	s.question = id
	s.answers = answers
	return nil
}

func newConfig(sess *fakeSession) agentapi.SessionConfig {
	return agentapi.SessionConfig{Conversation: &agentapi.Conversation{ID: "c1"}, UserID: "u1"}
}

func TestNewSessionRequiresOpen(t *testing.T) {
	if _, err := NewFactory(Config{}).NewSession(context.Background(), newConfig(nil)); err == nil {
		t.Fatal("nil Open must fail")
	}
	if _, err := NewFactory(Config{
		Open: func(context.Context, agentapi.SessionConfig) (Session, error) { return nil, nil },
	}).NewSession(context.Background(), newConfig(nil)); err == nil {
		t.Fatal("nil session must fail")
	}
}

func TestSendCancelAndEvents(t *testing.T) {
	sess := newFakeSession()
	rt, err := NewFactory(Config{
		Open: func(context.Context, agentapi.SessionConfig) (Session, error) { return sess, nil },
	}).NewSession(context.Background(), newConfig(nil))
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	if rt.ID() != "c1" {
		t.Fatalf("ID = %q", rt.ID())
	}
	if _, err := rt.Send(context.Background(), nil); err == nil {
		t.Fatal("empty input must fail")
	}
	parts := []sessionproto.AgentMessagePart{{Type: sessionproto.AgentPartTypeText, Content: "hi"}}
	if _, err := rt.Send(context.Background(), parts); err != nil {
		t.Fatalf("Send: %v", err)
	}
	select {
	case <-sess.input:
	default:
		t.Fatal("input was not forwarded")
	}
	_ = rt.Cancel(context.Background())
	if !sess.canceled {
		t.Fatal("Cancel did not reach the session")
	}
	if rt.Events() != sess.output {
		t.Fatal("Events must expose the session output channel")
	}
}

func TestCloseRunsHookBeforeSession(t *testing.T) {
	sess := newFakeSession()
	var order []string
	rt, err := NewFactory(Config{
		Open: func(context.Context, agentapi.SessionConfig) (Session, error) { return sess, nil },
		Closed: func(id string) {
			if id != "c1" {
				t.Fatalf("Closed id = %q", id)
			}
			order = append(order, "hook")
		},
	}).NewSession(context.Background(), newConfig(nil))
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	if err := rt.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	order = append(order, sess.closeHook...)
	if len(order) != 2 || order[0] != "hook" || order[1] != "session" {
		t.Fatalf("close order = %v", order)
	}
}

func TestApprovalQuestionAndCompact(t *testing.T) {
	sess := newFakeSession()
	var approved bool
	rt, err := NewFactory(Config{
		Open: func(context.Context, agentapi.SessionConfig) (Session, error) { return sess, nil },
		Approve: func(requestID string, ok bool) bool {
			if requestID != "r1" {
				t.Fatalf("requestID = %q", requestID)
			}
			approved = ok
			return true
		},
	}).NewSession(context.Background(), newConfig(nil))
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	if !rt.(interface{ RespondApproval(string, bool) bool }).RespondApproval("r1", true) || !approved {
		t.Fatal("approval hook was not called")
	}
	if rt.(interface{ RespondApproval(string, bool) bool }).RespondApproval("", true) {
		t.Fatal("empty request must be rejected")
	}

	qr := interface {
		RespondQuestion(context.Context, *sessionproto.QuestionRespondData) error
	}(rt.(interface {
		RespondQuestion(context.Context, *sessionproto.QuestionRespondData) error
	}))
	if err := qr.RespondQuestion(context.Background(), &sessionproto.QuestionRespondData{}); err == nil {
		t.Fatal("empty question id must fail")
	}
	req := &sessionproto.QuestionRespondData{QuestionID: "q1", Answers: map[string][]string{"a": {"x"}}}
	if err := qr.RespondQuestion(context.Background(), req); err != nil {
		t.Fatalf("RespondQuestion: %v", err)
	}
	if sess.question != "q1" || len(sess.answers["a"]) != 1 {
		t.Fatalf("question not forwarded: %+v %+v", sess.question, sess.answers)
	}

	sess.compact = &cortexsession.CompactResult{Compacted: 2, SummaryLen: 10}
	if _, err := rt.(agentapi.CompactRuntime).Compact(context.Background(), "summarize"); err != nil {
		t.Fatalf("Compact: %v", err)
	}
	if sess.notified != "manual" {
		t.Fatalf("compaction not notified: %q", sess.notified)
	}

	mem := interface{ ClearMemory(context.Context) error }(rt.(interface{ ClearMemory(context.Context) error }))
	if err := mem.ClearMemory(context.Background()); err != nil {
		t.Fatalf("ClearMemory: %v", err)
	}
	if !sess.memory.cleared {
		t.Fatal("memory was not cleared")
	}
}

func TestAutoCompactWithoutCompactorIsNoop(t *testing.T) {
	sess := newFakeSession()
	rt, err := NewFactory(Config{
		Open: func(context.Context, agentapi.SessionConfig) (Session, error) { return sess, nil },
	}).NewSession(context.Background(), newConfig(nil))
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	if err := rt.(interface{ AutoCompact(context.Context) error }).AutoCompact(context.Background()); err != nil {
		t.Fatalf("AutoCompact: %v", err)
	}
}

func TestOpenErrorPropagates(t *testing.T) {
	want := errors.New("boom")
	_, err := NewFactory(Config{
		Open: func(context.Context, agentapi.SessionConfig) (Session, error) { return nil, want },
	}).NewSession(context.Background(), newConfig(nil))
	if !errors.Is(err, want) {
		t.Fatalf("err = %v", err)
	}
}
