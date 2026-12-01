// Package client is the host-facing session client: sessions, events, bus and
// runtime adapters.
package client

import (
	"sync"

	eventbus "github.com/xichan96/cortex/pkg/eventbus"
)

// BusEvent is the envelope delivered to bus subscribers.
type BusEvent struct {
	Type      string      `json:"type"`
	SessionID string      `json:"session_id"`
	Data      interface{} `json:"data,omitempty"`
}

// Bus is a typed, in-process event bus for session-level notifications.
type Bus struct {
	bus eventbus.GenericBus[BusEvent]
}

// NewBus returns an empty bus.
func NewBus() *Bus {
	return &Bus{
		bus: eventbus.NewGeneric[BusEvent](),
	}
}

func (b *Bus) Publish(eventType string, sessionID string, data interface{}) {
	b.bus.Emit(eventType, BusEvent{
		Type:      eventType,
		SessionID: sessionID,
		Data:      data,
	})
}

func (b *Bus) Subscribe(eventType string, handler func(BusEvent)) {
	b.bus.Slot(eventType, handler)
}

func (b *Bus) SubscribeAsync(eventType string, handler func(BusEvent), transactional bool) {
	b.bus.SlotAsync(eventType, handler, transactional)
}

func (b *Bus) SubscribeOnce(eventType string, handler func(BusEvent)) {
	b.bus.SlotOnce(eventType, handler)
}

func (b *Bus) SubscribeOnceAsync(eventType string, handler func(BusEvent)) {
	b.bus.SlotOnceAsync(eventType, handler)
}

func (b *Bus) Unsubscribe(eventType string, handler func(BusEvent)) bool {
	return b.bus.Unslot(eventType, handler)
}

func (b *Bus) HasSubscribers(eventType string) bool {
	return b.bus.HasSlot(eventType)
}

func (b *Bus) WaitAsync() {
	b.bus.WaitAsync()
}

// Bus event type constants published on Bus.
const (
	EventSessionCreated = "session.created"
	EventSessionUpdated = "session.updated"
	EventSessionDeleted = "session.deleted"
	EventSessionError   = "session.error"

	EventMessageCreated = "message.created"
	EventMessageUpdated = "message.updated"
	EventMessageDeleted = "message.deleted"

	EventToolInvoked = "tool.invoked"
	EventToolResult  = "tool.result"
	EventToolError   = "tool.error"

	EventUsageUpdated = "usage.updated"

	EventApprovalRequired = "approval.required"
	EventApprovalGiven    = "approval.given"
	EventApprovalDenied   = "approval.denied"

	EventPermissionAsked = "permission.asked"
	EventPermissionReply = "permission.reply"
)

// Publish sends data to the global bus.
func Publish(eventType string, sessionID string, data interface{}) {
	GetGlobalBus().Publish(eventType, sessionID, data)
}

// Subscribe registers a synchronous handler on the global bus.
func Subscribe(eventType string, handler func(BusEvent)) {
	GetGlobalBus().Subscribe(eventType, handler)
}

// SubscribeAsync registers an asynchronous handler on the global bus. When
// transactional is true, handlers run in parallel and WaitAsync waits for them.
func SubscribeAsync(eventType string, handler func(BusEvent), transactional bool) {
	GetGlobalBus().SubscribeAsync(eventType, handler, transactional)
}

// SubscribeOnce registers a handler on the global bus that runs at most once.
func SubscribeOnce(eventType string, handler func(BusEvent)) {
	GetGlobalBus().SubscribeOnce(eventType, handler)
}

// SubscribeOnceAsync registers an asynchronous handler that runs at most once.
func SubscribeOnceAsync(eventType string, handler func(BusEvent)) {
	GetGlobalBus().SubscribeOnceAsync(eventType, handler)
}

// Unsubscribe removes handler from the global bus and reports whether it was
// registered.
func Unsubscribe(eventType string, handler func(BusEvent)) bool {
	return GetGlobalBus().Unsubscribe(eventType, handler)
}

// HasSubscribers reports whether the global bus has handlers for eventType.
func HasSubscribers(eventType string) bool {
	return GetGlobalBus().HasSubscribers(eventType)
}

// WaitAsync blocks until the global bus finishes dispatching asynchronous
// events.
func WaitAsync() {
	GetGlobalBus().WaitAsync()
}

var (
	globalBusOnce sync.Once
	globalBus     *Bus
)

// GetGlobalBus returns the process-wide bus, creating it on first use.
func GetGlobalBus() *Bus {
	globalBusOnce.Do(func() {
		globalBus = NewBus()
	})
	return globalBus
}

// SetGlobalBus replaces the process-wide bus. Call it during startup, before
// other goroutines use the global bus.
func SetGlobalBus(bus *Bus) {
	globalBusOnce.Do(func() {})
	globalBus = bus
}
