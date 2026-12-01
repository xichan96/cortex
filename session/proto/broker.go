package sessionproto

import "sync"

// BrokerRingSize is the number of recent frames kept per conversation for
// reconnect replay. Persistent frames only; transient frames are not replayed.
const BrokerRingSize = 256

// Broker is a per-conversation broadcaster: a subscriber set plus a ring of
// recent frames. Delivery is non-blocking; a slow subscriber drops frames and
// recovers persistent ones through sync.gap.
type Broker struct {
	mu     sync.Mutex
	subs   map[chan AgentEnvelope]struct{}
	ring   []AgentEnvelope
	ringAt int
	closed bool
}

// NewBroker returns an empty broker.
func NewBroker() *Broker {
	return &Broker{subs: make(map[chan AgentEnvelope]struct{})}
}

// Publish writes env to the ring and broadcasts it without blocking.
func (b *Broker) Publish(env AgentEnvelope) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	if len(b.ring) < BrokerRingSize {
		b.ring = append(b.ring, env)
	} else {
		b.ring[b.ringAt] = env
		b.ringAt = (b.ringAt + 1) % BrokerRingSize
	}
	for ch := range b.subs {
		select {
		case ch <- env:
		default:
		}
	}
}

// Subscribe registers a buffered subscriber. Recent persistent frames (those
// with a non-nil seq) are replayed before the subscriber joins the live set.
func (b *Broker) Subscribe() (<-chan AgentEnvelope, func()) {
	ch := make(chan AgentEnvelope, BrokerRingSize)
	b.mu.Lock()
	for _, env := range b.recentLocked() {
		if env.Seq == nil {
			continue
		}
		select {
		case ch <- env:
		default:
		}
	}
	// A closed broker must not register the channel: Close already closed the
	// subscriber set, and registering here would leave the returned unsubscribe
	// closing an already-closed channel.
	if !b.closed {
		b.subs[ch] = struct{}{}
	}
	closed := b.closed
	b.mu.Unlock()
	if closed {
		close(ch)
	}

	var once sync.Once
	unsubscribe := func() {
		once.Do(func() {
			b.mu.Lock()
			if _, ok := b.subs[ch]; ok {
				delete(b.subs, ch)
				close(ch)
			}
			b.mu.Unlock()
		})
	}
	return ch, unsubscribe
}

func (b *Broker) recentLocked() []AgentEnvelope {
	if len(b.ring) < BrokerRingSize {
		out := make([]AgentEnvelope, len(b.ring))
		copy(out, b.ring)
		return out
	}
	out := make([]AgentEnvelope, 0, BrokerRingSize)
	out = append(out, b.ring[b.ringAt:]...)
	out = append(out, b.ring[:b.ringAt]...)
	return out
}

// Close closes every subscriber channel. Safe to call more than once.
func (b *Broker) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	b.closed = true
	for ch := range b.subs {
		delete(b.subs, ch)
		close(ch)
	}
}
