// Package sessionruntime owns the session-side runtime contracts.
//
// It contains two layers:
//
//   - the transport-neutral Runtime contract (protocol.go, event.go): one
//     session interface with prompts, steering, entries and a totally ordered
//     event stream. session/client.SessionRuntime adapts a ClientSession to it;
//     transports (agentapi HTTP/WS, in-process hosts) are thin I/O adapters.
//   - host-neutral round lifecycle helpers (this file, watchdog.go): one
//     in-flight round per session, the event pump, idle/lock detection used by
//     watchdogs, and release of the host's concurrency gate.
//
// Prompts, quota policy, persistence and protocol payload semantics stay in the
// host. Rounds only have to implement the Round interface (normally
// sessionproto.EventMapper).
package sessionruntime

import (
	"sync"
	"time"

	"github.com/xichan96/cortex/session"
	"github.com/xichan96/cortex/session/proto"
)

// Emitter publishes one protocol frame.
type Emitter = func(sessionproto.AgentEnvelope)

// Round is the per-turn protocol state machine. *sessionproto.EventMapper
// satisfies it directly.
type Round interface {
	StartRound(emit Emitter) bool
	MapEvent(ev *session.Event, emit Emitter)
	TryIdleFor(now time.Time) (time.Duration, bool)
	MessageID() string
	FinalizeIfIdle(now time.Time, threshold time.Duration, emit Emitter, state, reason string) bool
	AbortRound(emit Emitter, reason string)
}

// State owns the round slot and the concurrency-gate release callback for one
// session. It is safe for the pump, request handlers and watchdog to use
// concurrently.
type State struct {
	mu      sync.Mutex
	round   Round
	release func()

	// roundMsgID/roundMsgSeq are written from onRoundStart inside the mapper
	// lock, so the watchdog can close a stuck DB row without taking that lock.
	roundMsgID  string
	roundMsgSeq int64
	lockStrikes int

	done      chan struct{}
	closeOnce sync.Once
}

// NewState returns an idle round state.
func NewState() *State {
	return &State{done: make(chan struct{})}
}

// Begin registers a round and its release callback. It returns false if a
// round is already in flight (callers must not overwrite it).
func (s *State) Begin(round Round, release func()) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.round != nil {
		return false
	}
	s.round = round
	s.release = release
	s.roundMsgID, s.roundMsgSeq, s.lockStrikes = "", 0, 0
	return true
}

// Current returns the in-flight round, or nil.
func (s *State) Current() Round {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.round
}

// TryCurrent is the watchdog variant: it never blocks on a pump that holds the
// state lock.
func (s *State) TryCurrent() (Round, bool) {
	if s == nil {
		return nil, false
	}
	if !s.mu.TryLock() {
		return nil, false
	}
	defer s.mu.Unlock()
	return s.round, true
}

// Busy reports whether a round is in flight.
func (s *State) Busy() bool { return s.Current() != nil }

// SetRoundMessage records the placeholder message coordinates for a round.
// Late callbacks from an older round are ignored.
func (s *State) SetRoundMessage(round Round, id string, seq int64) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.round == round {
		s.roundMsgID, s.roundMsgSeq = id, seq
	}
	s.mu.Unlock()
}

// RoundMessage returns the placeholder coordinates, if any.
func (s *State) RoundMessage() (string, int64) {
	if s == nil {
		return "", 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.roundMsgID, s.roundMsgSeq
}

// End clears the round and returns its release callback without invoking it.
// A normal finalize uses this so the host can release at the right moment.
func (s *State) End(round Round) func() {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.round != round {
		return nil
	}
	release := s.release
	s.round, s.release = nil, nil
	return release
}

// Release clears the in-flight round and invokes its release callback (idempotent).
func (s *State) Release() {
	if s == nil {
		return
	}
	s.mu.Lock()
	release := s.release
	s.round, s.release = nil, nil
	s.mu.Unlock()
	if release != nil {
		release()
	}
}

// Close releases the round and closes Done. Safe to call more than once.
func (s *State) Close() {
	if s == nil {
		return
	}
	s.closeOnce.Do(func() {
		s.Release()
		close(s.done)
	})
}

// Done is closed after Close.
func (s *State) Done() <-chan struct{} {
	if s == nil {
		ch := make(chan struct{})
		close(ch)
		return ch
	}
	return s.done
}

// NoteLockStrike records one watchdog pass that could not take the mapper lock.
func (s *State) NoteLockStrike() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lockStrikes++
	return s.lockStrikes
}

// ResetLockStrikes clears the consecutive lock-strike count.
func (s *State) ResetLockStrikes() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.lockStrikes = 0
	s.mu.Unlock()
}

// Pump forwards session events to the current round and closes the state when
// the event channel ends. It always releases the concurrency gate.
func (s *State) Pump(events <-chan *session.Event, emit Emitter) {
	defer s.Close()
	for ev := range events {
		if round := s.Current(); round != nil {
			round.MapEvent(ev, emit)
		}
	}
}
