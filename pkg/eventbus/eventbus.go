// Package eventbus provides a small in-process publish/subscribe bus.
//
// Two flavours share one implementation:
//
//   - GenericEventBus[T] is the type-safe bus (used by session/client).
//   - StandardEventBus binds handlers through reflection and accepts
//     variadic emit arguments.
//
// The public API never panics because of a handler: argument binding
// failures and handler panics are reported through EmitE (or logged with
// slog where the API has no error return).
package eventbus

import (
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"runtime/debug"
	"slices"
	"sync"
	"sync/atomic"
)

// Errors reported by Slot*/Unslot and EmitE. Use errors.Is to distinguish
// them from application errors.
var (
	// ErrInvalidHandler is returned by the Slot* methods (and Unslot) when the
	// supplied value is not a callable, non-nil function.
	ErrInvalidHandler = errors.New("eventbus: invalid handler")
	// ErrHandlerMismatch is returned by EmitE when emitted arguments cannot be
	// bound to a handler's parameters (arity or type mismatch).
	ErrHandlerMismatch = errors.New("eventbus: handler argument mismatch")
	// ErrHandlerPanic is returned by EmitE when a handler panicked. The panic
	// value is part of the wrapped message.
	ErrHandlerPanic = errors.New("eventbus: handler panic")
)

// Emitter defines emission-related bus behavior
type Emitter interface {
	Emit(topic string, args ...interface{})
}

// Slotter defines slot-related bus behavior
type Slotter interface {
	Slot(topic string, fn interface{}) error
	SlotAsync(topic string, fn interface{}, transactional bool) error
	SlotOnce(topic string, fn interface{}) error
	SlotOnceAsync(topic string, fn interface{}) error
	Unslot(topic string, handler interface{}) error
}

// Controller defines bus control behavior (checking handler's presence, synchronization)
type Controller interface {
	HasSlot(topic string) bool
	// WaitAsync blocks until all asynchronous handlers scheduled before the
	// bus was observed idle have finished. Handlers scheduled concurrently
	// after that point are not awaited; quiesce emitters when a stronger
	// guarantee is required.
	WaitAsync()
}

// StandardBus standard event bus interface (using interface{} type).
type StandardBus interface {
	Controller
	Slotter
	Emitter
	// EmitE emits an event like Emit but returns an error describing every
	// synchronous handler that could not be invoked (arity/type mismatch or
	// panic). Remaining handlers are still invoked. Asynchronous handler
	// failures are logged with slog instead, because they outlive the call.
	EmitE(topic string, args ...interface{}) error
}

// Bus is the standard bus contract. It is an alias of StandardBus kept for
// backwards compatibility.
type Bus = StandardBus

// GenericBus generic event bus interface
type GenericBus[T any] interface {
	// Slot register event handler
	Slot(topic string, handler func(T))
	// SlotAsync 注册异步事件处理器
	SlotAsync(topic string, handler func(T), transactional bool)
	// SlotOnce register once event handler
	SlotOnce(topic string, handler func(T))
	// SlotOnceAsync register once asynchronous event handler
	SlotOnceAsync(topic string, handler func(T))
	// Emit emit event
	Emit(topic string, data T)
	// Unslot remove event handler
	Unslot(topic string, handler func(T)) bool
	// HasSlot check if there is a handler
	HasSlot(topic string) bool
	// WaitAsync wait for asynchronous processing to complete
	WaitAsync()
}

// asyncTracker counts in-flight asynchronous handlers. Unlike sync.WaitGroup
// it allows Add to race with Wait: a waiter returns once it observes a zero
// count. This is the documented WaitAsync semantics and it cannot panic with
// "WaitGroup is reused before previous Wait has returned".
type asyncTracker struct {
	mu   sync.Mutex
	cond *sync.Cond
	n    int
}

func newAsyncTracker() *asyncTracker {
	t := &asyncTracker{}
	// The cond var must reference this tracker's own mutex; never copy a
	// tracker after construction.
	t.cond = sync.NewCond(&t.mu)
	return t
}

func (t *asyncTracker) add() {
	t.mu.Lock()
	t.n++
	t.mu.Unlock()
}

func (t *asyncTracker) done() {
	t.mu.Lock()
	t.n--
	if t.n == 0 {
		t.cond.Broadcast()
	}
	t.mu.Unlock()
}

func (t *asyncTracker) wait() {
	t.mu.Lock()
	for t.n > 0 {
		t.cond.Wait()
	}
	t.mu.Unlock()
}

// internalHandler is the single handler representation shared by both bus
// implementations, so once/async/transactional semantics only exist once.
type internalHandler struct {
	invoke        func(data any) error
	once          bool
	async         bool
	transactional bool
	fnPtr         uintptr     // function code pointer, identity used by Unslot
	executed      atomic.Bool // once handler already claimed for execution
}

// busCore holds all mutable state and the scheduling logic shared by
// GenericEventBus and StandardEventBus.
type busCore struct {
	mu       sync.RWMutex
	handlers map[string][]*internalHandler
	inFlight *asyncTracker
	txMu     sync.Mutex
	txTails  map[string]chan struct{}
}

func newBusCore() *busCore {
	return &busCore{
		handlers: make(map[string][]*internalHandler),
		inFlight: newAsyncTracker(),
		txTails:  make(map[string]chan struct{}),
	}
}

func (c *busCore) add(topic string, h *internalHandler) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.handlers[topic] = append(c.handlers[topic], h)
}

// unslot removes the first registration on topic whose function code pointer
// matches. It reports whether the topic existed and whether a handler was
// removed, which the standard bus maps back to its original error strings.
func (c *busCore) unslot(topic string, fnPtr uintptr) (topicFound, removed bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	handlers, exists := c.handlers[topic]
	if !exists {
		return false, false
	}

	for i, h := range handlers {
		if h.fnPtr != fnPtr {
			continue
		}
		kept := slices.Delete(handlers, i, i+1)
		if len(kept) == 0 {
			delete(c.handlers, topic)
		} else {
			c.handlers[topic] = kept
		}
		return true, true
	}
	return true, false
}

// removeHandlers removes exactly the given handler instances. Identity-based
// removal is required: concurrent Emit/Unslot calls shift slice indices, so
// index-based removal could delete an unrelated handler.
func (c *busCore) removeHandlers(topic string, toRemove []*internalHandler) {
	if len(toRemove) == 0 {
		return
	}

	removeSet := make(map[*internalHandler]struct{}, len(toRemove))
	for _, h := range toRemove {
		removeSet[h] = struct{}{}
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	handlers, exists := c.handlers[topic]
	if !exists {
		return
	}

	kept := slices.DeleteFunc(handlers, func(h *internalHandler) bool {
		_, drop := removeSet[h]
		return drop
	})
	if len(kept) == 0 {
		delete(c.handlers, topic)
		return
	}
	c.handlers[topic] = kept
}

func (c *busCore) hasSlot(topic string) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.handlers[topic]) > 0
}

func (c *busCore) waitAsync() {
	c.inFlight.wait()
}

// call invokes one handler, converting a handler panic into an error so a
// misbehaving subscriber cannot take down the emitter or the process. The
// stack is captured in the error so callers that log it keep the diagnostic
// trail.
func (c *busCore) call(h *internalHandler, data any) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%w: %v\n%s", ErrHandlerPanic, r, debug.Stack())
		}
	}()
	return h.invoke(data)
}

// emit dispatches data to the topic's handlers.
//
// Synchronous handler failures are returned (and still logged) by the caller.
// Asynchronous failures are logged here. WaitAsync tracks every goroutine
// started for asynchronous or transactional handlers.
func (c *busCore) emit(topic string, data any) (syncErrs []error) {
	c.mu.RLock()
	handlers, exists := c.handlers[topic]
	if !exists || len(handlers) == 0 {
		c.mu.RUnlock()
		return nil
	}
	snapshot := make([]*internalHandler, len(handlers))
	copy(snapshot, handlers)
	c.mu.RUnlock()

	var claimedOnce []*internalHandler
	var transactional []*internalHandler

	for _, h := range snapshot {
		if h.once && !h.executed.CompareAndSwap(false, true) {
			// Another emit already claimed this once handler.
			continue
		}
		if h.once {
			claimedOnce = append(claimedOnce, h)
		}

		switch {
		case !h.async:
			if err := c.call(h, data); err != nil {
				syncErrs = append(syncErrs, fmt.Errorf("eventbus: topic %q: %w", topic, err))
			}
		case h.transactional:
			transactional = append(transactional, h)
		default:
			c.inFlight.add()
			go func(h *internalHandler) {
				defer c.inFlight.done()
				if err := c.call(h, data); err != nil {
					slog.Error("eventbus: asynchronous handler failed", "topic", topic, "error", err)
				}
			}(h)
		}
	}

	// Once handlers are removed as soon as they are claimed, by identity, so
	// concurrent Emit/Unslot cannot make us delete the wrong handler.
	c.removeHandlers(topic, claimedOnce)

	if len(transactional) > 0 {
		c.startTransactionalBatch(topic, transactional, data)
	}
	return syncErrs
}

// startTransactionalBatch schedules the transactional handlers of one emit.
// Batches of the same topic run one after another in emit order; each batch
// runs its handlers sequentially. The chain is per topic, so unrelated topics
// are never serialized against each other.
func (c *busCore) startTransactionalBatch(topic string, handlers []*internalHandler, data any) {
	c.txMu.Lock()
	prev := c.txTails[topic]
	done := make(chan struct{})
	c.txTails[topic] = done
	c.txMu.Unlock()

	c.inFlight.add()
	go func() {
		defer c.inFlight.done()

		if prev != nil {
			<-prev
		}
		for _, h := range handlers {
			if err := c.call(h, data); err != nil {
				slog.Error("eventbus: transactional handler failed", "topic", topic, "error", err)
			}
		}
		close(done)

		c.txMu.Lock()
		if c.txTails[topic] == done {
			delete(c.txTails, topic)
		}
		c.txMu.Unlock()
	}()
}

// GenericEventBus generic event bus implementation
type GenericEventBus[T any] struct {
	core *busCore
}

// NewGeneric create generic event bus instance
func NewGeneric[T any]() GenericBus[T] {
	return &GenericEventBus[T]{core: newBusCore()}
}

func (bus *GenericEventBus[T]) slot(topic string, handler func(T), once, async, transactional bool) {
	if handler == nil {
		slog.Error("eventbus: ignoring nil handler", "topic", topic)
		return
	}
	bus.core.add(topic, &internalHandler{
		invoke:        typedInvoker(handler),
		once:          once,
		async:         async,
		transactional: transactional,
		fnPtr:         reflect.ValueOf(handler).Pointer(),
	})
}

// Slot register event handler
func (bus *GenericEventBus[T]) Slot(topic string, handler func(T)) {
	bus.slot(topic, handler, false, false, false)
}

// SlotAsync register asynchronous event handler
func (bus *GenericEventBus[T]) SlotAsync(topic string, handler func(T), transactional bool) {
	bus.slot(topic, handler, false, true, transactional)
}

// SlotOnce register once event handler
func (bus *GenericEventBus[T]) SlotOnce(topic string, handler func(T)) {
	bus.slot(topic, handler, true, false, false)
}

// SlotOnceAsync register once asynchronous event handler
func (bus *GenericEventBus[T]) SlotOnceAsync(topic string, handler func(T)) {
	bus.slot(topic, handler, true, true, false)
}

// Emit emit event. Handler failures are logged; the generic interface has no
// error return.
func (bus *GenericEventBus[T]) Emit(topic string, data T) {
	for _, err := range bus.core.emit(topic, data) {
		slog.Error("eventbus: handler failed", "topic", topic, "error", err)
	}
}

// Unslot remove event handler. Registrations are matched by function code
// pointer, so closures produced by the same function literal match each
// other; the first matching registration is removed.
func (bus *GenericEventBus[T]) Unslot(topic string, handler func(T)) bool {
	if handler == nil {
		return false
	}
	_, removed := bus.core.unslot(topic, reflect.ValueOf(handler).Pointer())
	return removed
}

// HasSlot check if there is a handler
func (bus *GenericEventBus[T]) HasSlot(topic string) bool {
	return bus.core.hasSlot(topic)
}

// WaitAsync wait for asynchronous processing to complete
func (bus *GenericEventBus[T]) WaitAsync() {
	bus.core.waitAsync()
}

// typedInvoker adapts a func(T) handler to the untyped core. Emit only ever
// passes values of type T, but the nil-interface edge case (T itself is an
// interface type and the caller emitted nil) is handled explicitly instead of
// panicking on the type assertion.
func typedInvoker[T any](handler func(T)) func(any) error {
	paramType := reflect.TypeOf((*T)(nil)).Elem()
	return func(data any) error {
		if value, ok := data.(T); ok {
			handler(value)
			return nil
		}
		if data == nil && paramType.Kind() == reflect.Interface {
			var zero T
			handler(zero)
			return nil
		}
		return fmt.Errorf("%w: handler expects %s, got %T", ErrHandlerMismatch, paramType, data)
	}
}

// StandardEventBus standard event bus implementation
type StandardEventBus struct {
	core *busCore
}

// New create a new event bus instance
func New() Bus {
	return &StandardEventBus{core: newBusCore()}
}

func validateStandardHandler(fn interface{}) (reflect.Value, uintptr, error) {
	if fn == nil {
		return reflect.Value{}, 0, fmt.Errorf("%w: nil", ErrInvalidHandler)
	}
	v := reflect.ValueOf(fn)
	if v.Kind() != reflect.Func {
		return reflect.Value{}, 0, fmt.Errorf("%w: %T is not a function", ErrInvalidHandler, fn)
	}
	if v.IsNil() {
		return reflect.Value{}, 0, fmt.Errorf("%w: nil %s", ErrInvalidHandler, v.Type())
	}
	return v, v.Pointer(), nil
}

func (bus *StandardEventBus) slot(topic string, fn interface{}, once, async, transactional bool) error {
	v, ptr, err := validateStandardHandler(fn)
	if err != nil {
		return err
	}
	bus.core.add(topic, &internalHandler{
		invoke:        standardInvoker(v),
		once:          once,
		async:         async,
		transactional: transactional,
		fnPtr:         ptr,
	})
	return nil
}

// Slot register event handler
func (bus *StandardEventBus) Slot(topic string, fn interface{}) error {
	return bus.slot(topic, fn, false, false, false)
}

// SlotAsync register asynchronous event handler
func (bus *StandardEventBus) SlotAsync(topic string, fn interface{}, transactional bool) error {
	return bus.slot(topic, fn, false, true, transactional)
}

// SlotOnce register once event handler
func (bus *StandardEventBus) SlotOnce(topic string, fn interface{}) error {
	return bus.slot(topic, fn, true, false, false)
}

// SlotOnceAsync register once asynchronous event handler
func (bus *StandardEventBus) SlotOnceAsync(topic string, fn interface{}) error {
	return bus.slot(topic, fn, true, true, false)
}

// Emit emit event. Failures are logged; use EmitE to receive them.
func (bus *StandardEventBus) Emit(topic string, args ...interface{}) {
	_ = bus.EmitE(topic, args...)
}

// EmitE emits an event and returns the errors of synchronous handlers that
// could not be invoked. Every failure is also logged, so callers that ignore
// the return value (Emit) still get a diagnosable trail.
func (bus *StandardEventBus) EmitE(topic string, args ...interface{}) error {
	syncErrs := bus.core.emit(topic, []interface{}(args))
	for _, err := range syncErrs {
		slog.Error("eventbus: synchronous handler failed", "topic", topic, "error", err)
	}
	return errors.Join(syncErrs...)
}

// Unslot 移除事件处理器。handler 按函数代码指针匹配；同一函数字面量产生的
// 闭包会互相匹配，移除第一个匹配的注册。
func (bus *StandardEventBus) Unslot(topic string, fn interface{}) error {
	if _, _, err := validateStandardHandler(fn); err != nil {
		return err
	}
	topicFound, removed := bus.core.unslot(topic, reflect.ValueOf(fn).Pointer())
	switch {
	case !topicFound:
		return errors.New("topic not found")
	case !removed:
		return errors.New("handler not found")
	default:
		return nil
	}
}

// HasSlot check if there is a handler
func (bus *StandardEventBus) HasSlot(topic string) bool {
	return bus.core.hasSlot(topic)
}

// WaitAsync wait for asynchronous processing to complete
func (bus *StandardEventBus) WaitAsync() {
	bus.core.waitAsync()
}

// standardInvoker adapts an arbitrary handler function to the untyped core by
// binding the emitted arguments to the handler's parameters.
func standardInvoker(fn reflect.Value) func(data any) error {
	fnType := fn.Type()
	variadic := fnType.IsVariadic()
	return func(data any) error {
		args, _ := data.([]interface{})
		callArgs, err := bindArguments(fnType, args)
		if err != nil {
			return err
		}
		// bindArguments passes variadic parameters as a single slice, so the
		// slice must be expanded by CallSlice.
		if variadic {
			fn.CallSlice(callArgs)
		} else {
			fn.Call(callArgs)
		}
		return nil
	}
}

// bindArguments validates the handler's arity and the assignability of each
// emitted argument before calling reflect.Value.Call, which would otherwise
// panic on mismatch (including a nil argument, which reflect represents as a
// zero Value).
func bindArguments(fnType reflect.Type, args []interface{}) ([]reflect.Value, error) {
	numIn := fnType.NumIn()
	if numIn == 0 {
		// Broadcast-style handlers ignore any payload.
		return nil, nil
	}
	if fnType.IsVariadic() {
		return bindVariadicArguments(fnType, args)
	}

	// Legacy convenience: a single []interface{} argument is spread over the
	// handler's parameters when its length matches exactly.
	if len(args) == 1 && numIn > 1 {
		if spread, ok := args[0].([]interface{}); ok && len(spread) == numIn {
			args = spread
		}
	}

	if len(args) != numIn {
		return nil, fmt.Errorf("%w: handler expects %d argument(s), got %d", ErrHandlerMismatch, numIn, len(args))
	}

	callArgs := make([]reflect.Value, numIn)
	for i := 0; i < numIn; i++ {
		value, err := bindArgument(args[i], fnType.In(i), i)
		if err != nil {
			return nil, err
		}
		callArgs[i] = value
	}
	return callArgs, nil
}

func bindVariadicArguments(fnType reflect.Type, args []interface{}) ([]reflect.Value, error) {
	numIn := fnType.NumIn()
	fixed := numIn - 1
	if len(args) < fixed {
		return nil, fmt.Errorf("%w: handler expects at least %d argument(s), got %d", ErrHandlerMismatch, fixed, len(args))
	}

	callArgs := make([]reflect.Value, 0, numIn)
	for i := 0; i < fixed; i++ {
		value, err := bindArgument(args[i], fnType.In(i), i)
		if err != nil {
			return nil, err
		}
		callArgs = append(callArgs, value)
	}

	sliceType := fnType.In(numIn - 1)
	elemType := sliceType.Elem()
	variadic := reflect.MakeSlice(sliceType, 0, len(args)-fixed)
	for i := fixed; i < len(args); i++ {
		value, err := bindArgument(args[i], elemType, i)
		if err != nil {
			return nil, err
		}
		variadic = reflect.Append(variadic, value)
	}
	return append(callArgs, variadic), nil
}

func bindArgument(arg interface{}, target reflect.Type, index int) (reflect.Value, error) {
	if arg == nil {
		if isNilable(target.Kind()) {
			return reflect.Zero(target), nil
		}
		return reflect.Value{}, fmt.Errorf("%w: argument %d: nil is not assignable to %s", ErrHandlerMismatch, index, target)
	}
	value := reflect.ValueOf(arg)
	if !value.Type().AssignableTo(target) {
		return reflect.Value{}, fmt.Errorf("%w: argument %d: %s is not assignable to %s", ErrHandlerMismatch, index, value.Type(), target)
	}
	return value, nil
}

func isNilable(kind reflect.Kind) bool {
	switch kind {
	case reflect.Interface, reflect.Pointer, reflect.Map, reflect.Slice, reflect.Chan, reflect.Func, reflect.UnsafePointer:
		return true
	default:
		return false
	}
}

// global event bus instance
var (
	// GlobalBus global event bus
	GlobalBus = New()
)

// convenient function - use global bus

// Slot use global bus to register event handler
func Slot(topic string, fn interface{}) error {
	return GlobalBus.Slot(topic, fn)
}

// SlotAsync use global bus to register asynchronous event handler
func SlotAsync(topic string, fn interface{}, transactional bool) error {
	return GlobalBus.SlotAsync(topic, fn, transactional)
}

// SlotOnce use global bus to register once event handler
func SlotOnce(topic string, fn interface{}) error {
	return GlobalBus.SlotOnce(topic, fn)
}

// SlotOnceAsync use global bus to register once asynchronous event handler
func SlotOnceAsync(topic string, fn interface{}) error {
	return GlobalBus.SlotOnceAsync(topic, fn)
}

// Emit use global bus to emit event
func Emit(topic string, args ...interface{}) {
	GlobalBus.Emit(topic, args...)
}

// EmitE use global bus to emit event and return binding/panic failures
func EmitE(topic string, args ...interface{}) error {
	return GlobalBus.EmitE(topic, args...)
}

// Unslot use global bus to remove event handler
func Unslot(topic string, handler interface{}) error {
	return GlobalBus.Unslot(topic, handler)
}

// HasSlot use global bus to check if there is a handler
func HasSlot(topic string) bool {
	return GlobalBus.HasSlot(topic)
}

// WaitAsync use global bus to wait for asynchronous processing to complete
func WaitAsync() {
	GlobalBus.WaitAsync()
}
