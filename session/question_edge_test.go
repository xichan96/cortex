package session

import (
	"context"
	"errors"
	"testing"

	"github.com/xichan96/cortex/agent/question"
)

func TestQuestionNilAndEmptyInputs(t *testing.T) {
	var nilSession *Session
	if err := nilSession.AnswerQuestion("call", "answer"); err == nil {
		t.Error("AnswerQuestion on nil session must fail")
	}
	if err := nilSession.AnswerQuestionWithData("id", nil); err == nil {
		t.Error("AnswerQuestionWithData on nil session must fail")
	}
	if ids := nilSession.PendingQuestionIDs(); ids != nil {
		t.Errorf("PendingQuestionIDs on nil session = %v", ids)
	}

	s := newQuestionOnlySession(t, "q-nil-inputs", func(c *Config) { c.QuestionBlocking = true })
	if err := s.AnswerQuestionWithData("   ", nil); err == nil {
		t.Error("blank request id must fail")
	}

	asker := &sessionQuestionAsker{}
	if _, err := asker.Ask(context.Background(), question.Request{}); !errors.Is(err, question.ErrQuestionUnavailable) {
		t.Errorf("nil asker err = %v, want ErrQuestionUnavailable", err)
	}

	if _, err := s.askQuestion(context.Background(), question.Request{}); err == nil {
		t.Error("question request without questions must fail")
	}
}

// TestNoWakeSource pins the no-op wake implementation used as the default.
func TestNoWakeSource(t *testing.T) {
	w := NoWakeSource()
	if w == nil {
		t.Fatal("NoWakeSource must not be nil")
	}
	if ch := w.Wake(); ch != nil {
		t.Errorf("Wake() = %v, want nil", ch)
	}
	if got := w.Collect(); got != nil {
		t.Errorf("Collect() = %v, want nil", got)
	}
}
