package sessionruntime

import (
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/sessionproto"
	cortexsession "github.com/xichan96/cortex/dino/session"
)

type fakeRound struct {
	id       string
	idle     time.Duration
	idleOK   bool
	started  int
	mapped   int
	aborted  int
	finalize int
}

func (f *fakeRound) StartRound(Emitter) bool { f.started++; return true }
func (f *fakeRound) MapEvent(*cortexsession.Event, Emitter) {
	f.mapped++
}
func (f *fakeRound) TryIdleFor(time.Time) (time.Duration, bool) { return f.idle, f.idleOK }
func (f *fakeRound) MessageID() string                          { return f.id }
func (f *fakeRound) FinalizeIfIdle(time.Time, time.Duration, Emitter, string, string) bool {
	f.finalize++
	return true
}
func (f *fakeRound) AbortRound(Emitter, string) { f.aborted++ }

func TestStateBeginPumpRelease(t *testing.T) {
	s := NewState()
	r := &fakeRound{id: "m1"}
	released := 0
	if !s.Begin(r, func() { released++ }) {
		t.Fatal("first begin must succeed")
	}
	if s.Begin(&fakeRound{}, nil) {
		t.Fatal("second begin must fail")
	}
	if !s.Busy() || s.Current() != r {
		t.Fatal("round not registered")
	}
	events := make(chan *cortexsession.Event, 1)
	events <- &cortexsession.Event{Type: cortexsession.EventTypeMessage}
	close(events)
	s.Pump(events, func(sessionproto.AgentEnvelope) {})
	if r.mapped != 1 {
		t.Fatalf("mapped = %d", r.mapped)
	}
	select {
	case <-s.Done():
	default:
		t.Fatal("pump must close the state")
	}
	if released != 1 || s.Busy() {
		t.Fatalf("released = %d busy = %v", released, s.Busy())
	}
}

func TestStateEndReturnsReleaseWithoutCalling(t *testing.T) {
	s := NewState()
	r := &fakeRound{}
	released := 0
	s.Begin(r, func() { released++ })
	release := s.End(r)
	if release == nil || released != 0 || s.Busy() {
		t.Fatalf("end = %v released=%d busy=%v", release != nil, released, s.Busy())
	}
	release()
	if released != 1 {
		t.Fatalf("released = %d", released)
	}
}

func TestCollectStaleAndLockStrikes(t *testing.T) {
	now := time.Now()
	active := &fakeRound{id: "active", idle: time.Minute, idleOK: true}
	staleRound := &fakeRound{id: "stale", idle: 2 * time.Hour, idleOK: true}
	idleSession := NewState()
	_ = idleSession.Begin(active, nil)
	staleSession := NewState()
	_ = staleSession.Begin(staleRound, nil)
	empty := NewState()

	items := []Tracked{
		&fakeTracked{key: "a", st: idleSession},
		&fakeTracked{key: "b", st: staleSession},
		&fakeTracked{key: "c", st: empty},
	}
	keep, stale, locked := Collect(items, now, time.Hour)
	if len(keep) != 2 || keep[0] != "active" || keep[1] != "stale" {
		t.Fatalf("keep = %v", keep)
	}
	if len(stale) != 1 || stale[0].MessageID != "stale" {
		t.Fatalf("stale = %+v", stale)
	}
	if len(locked) != 0 {
		t.Fatalf("locked = %+v", locked)
	}

	// Hold the mapper path: TryIdleFor reports unavailable twice in a row.
	blocked := NewState()
	_ = blocked.Begin(&fakeRound{id: "blocked", idleOK: false}, nil)
	tracked := &fakeTracked{key: "d", st: blocked}
	Collect([]Tracked{tracked}, now, time.Hour)
	_, _, locked = Collect([]Tracked{tracked}, now, time.Hour)
	if len(locked) != 1 || locked[0].Key != "d" {
		t.Fatalf("locked = %+v", locked)
	}
}

type fakeTracked struct {
	key string
	st  *State
}

func (f *fakeTracked) RuntimeKey() string   { return f.key }
func (f *fakeTracked) RuntimeState() *State { return f.st }
