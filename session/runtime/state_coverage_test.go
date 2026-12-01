package sessionruntime

import (
	"testing"
	"time"

	"github.com/xichan96/cortex/session"
)

func TestStateNilReceiverIsInert(t *testing.T) {
	var s *State

	if got := s.Begin(&fakeRound{}, nil); got {
		t.Error("nil Begin = true, want false")
	}
	if got := s.Current(); got != nil {
		t.Errorf("nil Current = %v, want nil", got)
	}
	if _, ok := s.TryCurrent(); ok {
		t.Error("nil TryCurrent = ok, want false")
	}
	if s.Busy() {
		t.Error("nil Busy = true, want false")
	}
	s.SetRoundMessage(nil, "m", 1) // must not panic
	if id, seq := s.RoundMessage(); id != "" || seq != 0 {
		t.Errorf("nil RoundMessage = %q, %d; want empty", id, seq)
	}
	if release := s.End(nil); release != nil {
		t.Error("nil End returned a release callback")
	}
	s.Release() // must not panic
	s.Close()   // must not panic
	select {
	case <-s.Done():
	default:
		t.Error("nil Done channel must be closed")
	}
	if got := s.NoteLockStrike(); got != 0 {
		t.Errorf("nil NoteLockStrike = %d, want 0", got)
	}
	s.ResetLockStrikes() // must not panic
}

func TestStateTryCurrentReportsContention(t *testing.T) {
	s := NewState()
	s.mu.Lock()
	if _, ok := s.TryCurrent(); ok {
		t.Error("TryCurrent must report failure while the lock is held")
	}
	s.mu.Unlock()

	r := &fakeRound{id: "r"}
	s.Begin(r, nil)
	if got, ok := s.TryCurrent(); !ok || got != Round(r) {
		t.Fatalf("TryCurrent = %v, %v; want the registered round", got, ok)
	}
}

func TestStateSetRoundMessageTracksOnlyCurrentRound(t *testing.T) {
	s := NewState()
	r := &fakeRound{}
	other := &fakeRound{}
	s.Begin(r, nil)

	s.SetRoundMessage(r, "msg-1", 7)
	if id, seq := s.RoundMessage(); id != "msg-1" || seq != 7 {
		t.Fatalf("RoundMessage = %q, %d; want msg-1/7", id, seq)
	}

	// A late callback from an older round must not overwrite the coordinates.
	s.SetRoundMessage(other, "msg-old", 1)
	if id, seq := s.RoundMessage(); id != "msg-1" || seq != 7 {
		t.Fatalf("stale SetRoundMessage changed coordinates: %q, %d", id, seq)
	}

	// End with the wrong round is a no-op.
	if release := s.End(other); release != nil {
		t.Error("End(other) returned a release callback")
	}
	if s.Current() != Round(r) {
		t.Error("End(other) cleared the live round")
	}
	if release := s.End(r); release != nil {
		t.Error("End with nil release returned a callback")
	}
	if s.Busy() {
		t.Error("End left the state busy")
	}
	// Coordinates persist after End (they describe the last round).
	if id, _ := s.RoundMessage(); id != "msg-1" {
		t.Errorf("RoundMessage after End = %q, want msg-1", id)
	}
}

func TestStateReleaseIsIdempotent(t *testing.T) {
	s := NewState()
	released := 0
	s.Begin(&fakeRound{}, func() { released++ })

	s.Release()
	s.Release()
	if released != 1 {
		t.Fatalf("release callback ran %d times, want 1", released)
	}
	if s.Busy() {
		t.Fatal("Release left the state busy")
	}
}

func TestStateCloseReleasesAndClosesOnce(t *testing.T) {
	s := NewState()
	released := 0
	s.Begin(&fakeRound{}, func() { released++ })

	s.Close()
	s.Close()
	if released != 1 {
		t.Fatalf("release callback ran %d times, want 1", released)
	}
	select {
	case <-s.Done():
	default:
		t.Fatal("Done is not closed after Close")
	}

	// A second state's Done channel is distinct and also closes.
	other := NewState()
	other.Close()
	<-other.Done()
}

func TestStateLockStrikeCounter(t *testing.T) {
	s := NewState()
	if got := s.NoteLockStrike(); got != 1 {
		t.Fatalf("first strike = %d, want 1", got)
	}
	if got := s.NoteLockStrike(); got != 2 {
		t.Fatalf("second strike = %d, want 2", got)
	}
	s.ResetLockStrikes()
	if got := s.NoteLockStrike(); got != 1 {
		t.Fatalf("strike after reset = %d, want 1", got)
	}
}

func TestPumpWithoutRoundStillCloses(t *testing.T) {
	s := NewState()
	events := make(chan *session.Event, 1)
	close(events)
	s.Pump(events, nil)
	select {
	case <-s.Done():
	default:
		t.Fatal("Pump must close the state")
	}
}

func TestCollectSkipsNilEntriesAndUsesRoundMessageID(t *testing.T) {
	now := time.Now()

	// A round without registered coordinates falls back to Round.MessageID and
	// records the message id as active.
	st := NewState()
	round := &fakeRound{id: "fallback", idle: time.Minute, idleOK: true}
	st.Begin(round, nil)

	keep, stale, locked := Collect([]Tracked{nil, &fakeTracked{key: "nil-state", st: nil}, &fakeTracked{key: "a", st: st}}, now, time.Hour)
	if len(keep) != 1 || keep[0] != "fallback" {
		t.Fatalf("keep = %v, want [fallback]", keep)
	}
	if len(stale) != 0 || len(locked) != 0 {
		t.Fatalf("stale = %v locked = %v, want none", stale, locked)
	}

	// Coordinates set with a sequence number are reported in Stale.
	staleState := NewState()
	staleRound := &fakeRound{id: "with-seq", idle: 2 * time.Hour, idleOK: true}
	staleState.Begin(staleRound, nil)
	staleState.SetRoundMessage(staleRound, "msg-9", 42)
	_, stale, _ = Collect([]Tracked{&fakeTracked{key: "b", st: staleState}}, now, time.Hour)
	if len(stale) != 1 {
		t.Fatalf("stale = %+v, want one entry", stale)
	}
	if stale[0].MessageID != "msg-9" || stale[0].MessageSeq != 42 {
		t.Fatalf("stale entry = %+v, want msg-9/42", stale[0])
	}
	if stale[0].Idle != 2*time.Hour {
		t.Fatalf("stale idle = %v, want 2h", stale[0].Idle)
	}
}

func TestCollectIdleUnavailableResetsAfterRecovery(t *testing.T) {
	now := time.Now()
	st := NewState()
	round := &fakeRound{id: "flaky", idleOK: false}
	st.Begin(round, nil)
	tracked := &fakeTracked{key: "flaky", st: st}

	Collect([]Tracked{tracked}, now, time.Hour) // strike 1
	round.idleOK = true
	round.idle = time.Minute
	keep, stale, locked := Collect([]Tracked{tracked}, now, time.Hour)
	if len(locked) != 0 {
		t.Fatalf("locked = %+v, want none after recovery", locked)
	}
	if len(keep) != 1 || keep[0] != "flaky" {
		t.Fatalf("keep = %v, want [flaky]", keep)
	}
	if len(stale) != 0 {
		t.Fatalf("stale = %+v, want none", stale)
	}
}
