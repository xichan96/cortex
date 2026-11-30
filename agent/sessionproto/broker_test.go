package sessionproto

import (
	"testing"
	"time"
)

func seq(v int64) *int64 { return &v }

func TestBrokerReplaysOnlyPersistentFrames(t *testing.T) {
	b := NewBroker()
	b.Publish(AgentEnvelope{Type: AgentEventAck, Seq: nil})
	b.Publish(AgentEnvelope{Type: AgentEventMessageNew, Seq: seq(1)})
	b.Publish(AgentEnvelope{Type: AgentEventMessageNew, Seq: seq(2)})

	ch, unsub := b.Subscribe()
	defer unsub()
	got := make([]AgentEnvelope, 0, 2)
	for len(got) < 2 {
		select {
		case ev := <-ch:
			got = append(got, ev)
		case <-time.After(time.Second):
			t.Fatalf("only got %d frames", len(got))
		}
	}
	if len(got) != 2 || got[0].Seq == nil || *got[0].Seq != 1 || *got[1].Seq != 2 {
		t.Fatalf("replayed = %+v", got)
	}
	if got[0].Type != AgentEventMessageNew {
		t.Fatalf("transient frame must not be replayed: %+v", got)
	}
}

func TestBrokerBroadcastAndClose(t *testing.T) {
	b := NewBroker()
	ch, unsub := b.Subscribe()
	b.Publish(AgentEnvelope{Type: AgentEventUsage})
	select {
	case ev := <-ch:
		if ev.Type != AgentEventUsage {
			t.Fatalf("ev = %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("live broadcast missing")
	}
	unsub()
	unsub() // idempotent

	b2 := NewBroker()
	ch2, _ := b2.Subscribe()
	b2.Close()
	b2.Close()
	select {
	case _, ok := <-ch2:
		if ok {
			t.Fatal("closed broker must close subscriber channels")
		}
	case <-time.After(time.Second):
		t.Fatal("subscriber channel was not closed")
	}
}
