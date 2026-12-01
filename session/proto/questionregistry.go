package sessionproto

import (
	"errors"
	"sync"
	"time"
)

// ErrQuestionExpired is returned when a question is unknown, already answered,
// being answered, owned by someone else, or past its TTL. Callers should map it
// to their own "question expired" error without revealing which case occurred.
var ErrQuestionExpired = errors.New("sessionproto: question expired")

const (
	QuestionStatePending   = "pending"
	QuestionStateAnswering = "answering"
)

// QuestionRegistry tracks questions that are waiting for a user answer.
//
// A question is not message content: until it is answered the host must
// remember which user/conversation/tool call it belongs to. The registry lives
// in memory only — after a restart unanswered cards are stale and clients get
// "expired" when they try to answer.
type QuestionRegistry struct {
	mu    sync.Mutex
	items map[string]*PendingQuestion
	now   func() time.Time
}

// NewQuestionRegistry returns an empty in-process registry.
func NewQuestionRegistry() *QuestionRegistry {
	return &QuestionRegistry{
		items: make(map[string]*PendingQuestion),
		now:   time.Now,
	}
}

// PendingCount is the number of questions still waiting for an answer.
func (r *QuestionRegistry) PendingCount() int {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, q := range r.items {
		if q != nil && q.State == QuestionStatePending {
			n++
		}
	}
	return n
}

// Register records a question. The same ID overwrites (replayed
// question.request), but never downgrades an answering entry: a late replay
// must not allow a second answer.
func (r *QuestionRegistry) Register(q *PendingQuestion) {
	if r == nil || q == nil || q.QuestionID == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if existing, ok := r.items[q.QuestionID]; ok && existing.State == QuestionStateAnswering {
		return
	}
	if q.State == "" {
		q.State = QuestionStatePending
	}
	r.items[q.QuestionID] = q
}

// Take atomically removes a pending question and marks it answering.
// Ownership mismatch, already answered, answering, and expiry all return
// ErrQuestionExpired.
func (r *QuestionRegistry) Take(questionID, convID, userID string) (*PendingQuestion, error) {
	if r == nil {
		return nil, ErrQuestionExpired
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	q, ok := r.items[questionID]
	if !ok || q.State != QuestionStatePending ||
		q.ConvID != convID || q.UserID != userID {
		return nil, ErrQuestionExpired
	}
	if !q.ExpiresAt.IsZero() && r.now().After(q.ExpiresAt) {
		delete(r.items, questionID)
		return nil, ErrQuestionExpired
	}
	q.State = QuestionStateAnswering
	return q, nil
}

// Restore puts a question back after the answer failed to start (quota,
// session, injection), so the user can retry.
func (r *QuestionRegistry) Restore(q *PendingQuestion) {
	if r == nil || q == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if current, ok := r.items[q.QuestionID]; ok && current == q {
		q.State = QuestionStatePending
	}
}

// Resolve drops a question after its answer was accepted.
func (r *QuestionRegistry) Resolve(questionID string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	delete(r.items, questionID)
	r.mu.Unlock()
}

// ClearSession drops every pending question belonging to a session.
func (r *QuestionRegistry) ClearSession(sessionID string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	for id, q := range r.items {
		if q.ConvID == sessionID {
			delete(r.items, id)
		}
	}
	r.mu.Unlock()
}

// ClearMessage drops questions carried by one assistant message. Keying by
// message instead of session matters: an older question can still be valid
// when the user cancels a later round.
func (r *QuestionRegistry) ClearMessage(messageID string) {
	if r == nil || messageID == "" {
		return
	}
	r.mu.Lock()
	for id, q := range r.items {
		if q.MessageID == messageID {
			delete(r.items, id)
		}
	}
	r.mu.Unlock()
}

// Get returns a question without changing its state (tests/diagnostics).
func (r *QuestionRegistry) Get(questionID string) (*PendingQuestion, bool) {
	if r == nil {
		return nil, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	q, ok := r.items[questionID]
	return q, ok
}

// SetClock overrides the clock used for expiry checks (tests only).
func (r *QuestionRegistry) SetClock(now func() time.Time) {
	if r == nil || now == nil {
		return
	}
	r.mu.Lock()
	r.now = now
	r.mu.Unlock()
}
