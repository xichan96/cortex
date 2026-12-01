package sessionproto

import (
	"errors"
	"testing"
	"time"
)

func pendingQuestion(id, conv, user, msg string) *PendingQuestion {
	return &PendingQuestion{
		QuestionID: id,
		ConvID:     conv,
		UserID:     user,
		MessageID:  msg,
		ExpiresAt:  time.Now().Add(time.Minute),
	}
}

func TestQuestionRegistryTakeAndRestore(t *testing.T) {
	r := NewQuestionRegistry()
	r.Register(pendingQuestion("q1", "c1", "u1", "m1"))

	q, err := r.Take("q1", "c1", "u2")
	if !errors.Is(err, ErrQuestionExpired) {
		t.Fatalf("wrong owner err = %v", err)
	}
	q, err = r.Take("q1", "c1", "u1")
	if err != nil || q.State != QuestionStateAnswering {
		t.Fatalf("take = %+v / %v", q, err)
	}
	if r.PendingCount() != 0 {
		t.Fatalf("pending = %d", r.PendingCount())
	}
	r.Restore(q)
	if r.PendingCount() != 1 {
		t.Fatalf("restore pending = %d", r.PendingCount())
	}
	if _, err := r.Take("q1", "c1", "u1"); err != nil {
		t.Fatalf("retake after restore: %v", err)
	}
}

func TestQuestionRegistryExpiry(t *testing.T) {
	r := NewQuestionRegistry()
	now := time.Now()
	r.SetClock(func() time.Time { return now })
	q := pendingQuestion("q1", "c1", "u1", "m1")
	q.ExpiresAt = now.Add(-time.Second)
	r.Register(q)

	if _, err := r.Take("q1", "c1", "u1"); !errors.Is(err, ErrQuestionExpired) {
		t.Fatalf("expired take err = %v", err)
	}
	if _, ok := r.Get("q1"); ok {
		t.Fatal("expired question must be removed")
	}
}

func TestQuestionRegistryReplayKeepsAnsweringState(t *testing.T) {
	r := NewQuestionRegistry()
	q := pendingQuestion("q1", "c1", "u1", "m1")
	r.Register(q)
	if _, err := r.Take("q1", "c1", "u1"); err != nil {
		t.Fatal(err)
	}
	// A replayed question.request must not turn the in-flight answer back into pending.
	r.Register(pendingQuestion("q1", "c1", "u1", "m1"))
	if r.PendingCount() != 0 {
		t.Fatal("replay downgraded answering state")
	}
	if _, err := r.Take("q1", "c1", "u1"); !errors.Is(err, ErrQuestionExpired) {
		t.Fatalf("second take err = %v", err)
	}
}

func TestQuestionRegistryClear(t *testing.T) {
	r := NewQuestionRegistry()
	r.Register(pendingQuestion("q1", "c1", "u1", "m1"))
	r.Register(pendingQuestion("q2", "c1", "u1", "m2"))
	r.Register(pendingQuestion("q3", "c2", "u1", "m3"))

	r.ClearMessage("m2")
	if r.PendingCount() != 2 {
		t.Fatalf("after clear message = %d", r.PendingCount())
	}
	if _, ok := r.Get("q1"); !ok {
		t.Fatal("q1 must survive unrelated message clear")
	}
	r.ClearSession("c1")
	if r.PendingCount() != 1 {
		t.Fatalf("after clear session = %d", r.PendingCount())
	}
	if _, ok := r.Get("q3"); !ok {
		t.Fatal("q3 belongs to c2 and must survive")
	}
}
