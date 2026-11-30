package execution

import (
	"context"
	"fmt"
	"strings"
	"sync"
)

// Resolver chooses a backend for a session at selection time. It is consulted
// after an explicit binding and before the default backend. Returning
// (nil, nil) means "no dynamic backend; use the default". An error is
// returned to the caller as-is so callers can fail closed.
type Resolver func(ctx context.Context, sessionID string) (Backend, error)

// DeviceResolver chooses a backend for an explicit device requested by a tool
// call (for example the optional "device" argument on Bash/Read). The device
// name is host-defined (alias or ID). An error must fail closed: the router
// never falls back to the session default or local execution when a device was
// named.
type DeviceResolver func(ctx context.Context, sessionID, device string) (Backend, error)

// Router registers execution backends and chooses one per session. The local
// backend is the default; a session binding or resolver overrides it. Sessions
// without a binding or resolver result always resolve to the default backend
// (local unless changed).
type Router struct {
	mu        sync.RWMutex
	backends  map[BackendID]Backend
	order     []BackendID
	defaultID BackendID
	bindings  map[string]BackendID
	resolver  Resolver
	device    DeviceResolver
}

// NewRouter returns a Router whose default backend is local. The local
// backend still has to be registered before it can be selected.
func NewRouter() *Router {
	return &Router{
		backends:  make(map[BackendID]Backend),
		defaultID: LocalBackendID,
		bindings:  make(map[string]BackendID),
	}
}

// Register adds or replaces a backend under its ID.
func (r *Router) Register(b Backend) error {
	if b == nil {
		return fmt.Errorf("%w: nil backend", ErrInvalidRequest)
	}
	id := b.ID()
	if id == "" {
		return fmt.Errorf("%w: backend ID is empty", ErrInvalidRequest)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.backends[id]; !exists {
		r.order = append(r.order, id)
	}
	r.backends[id] = b
	return nil
}

// Get returns the registered backend with the given ID.
func (r *Router) Get(id BackendID) (Backend, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	b, ok := r.backends[id]
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrUnknownBackend, id)
	}
	return b, nil
}

// IDs returns registered backend IDs in registration order.
func (r *Router) IDs() []BackendID {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return append([]BackendID(nil), r.order...)
}

// SetDefault changes the fallback backend. The backend must be registered.
func (r *Router) SetDefault(id BackendID) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.backends[id]; !ok {
		return fmt.Errorf("%w: %q", ErrUnknownBackend, id)
	}
	r.defaultID = id
	return nil
}

// DefaultID returns the current fallback backend ID.
func (r *Router) DefaultID() BackendID {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.defaultID
}

// Bind pins a session to a backend. An empty backend ID removes the binding.
func (r *Router) Bind(sessionID string, id BackendID) error {
	if strings.TrimSpace(sessionID) == "" {
		return fmt.Errorf("%w: session ID is required", ErrInvalidRequest)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if id == "" {
		delete(r.bindings, sessionID)
		return nil
	}
	if _, ok := r.backends[id]; !ok {
		return fmt.Errorf("%w: %q", ErrUnknownBackend, id)
	}
	r.bindings[sessionID] = id
	return nil
}

// Unbind removes a session binding. Unbinding an unbound session is a no-op.
func (r *Router) Unbind(sessionID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.bindings, sessionID)
}

// Binding returns the backend ID bound to a session, if any.
func (r *Router) Binding(sessionID string) (BackendID, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	id, ok := r.bindings[sessionID]
	return id, ok
}

// SetResolver installs (or clears, with nil) the dynamic backend resolver.
func (r *Router) SetResolver(f Resolver) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.resolver = f
}

// SetDeviceResolver installs (or clears, with nil) the explicit-device
// resolver. Without one, a non-empty device argument is rejected rather than
// silently routed to the session default.
func (r *Router) SetDeviceResolver(f DeviceResolver) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.device = f
}

// SelectContextForDevice selects the backend for one tool call. An empty
// device keeps the normal session selection (SelectContext); a non-empty
// device is delegated to the host resolver and never falls back.
func (r *Router) SelectContextForDevice(ctx context.Context, sessionID, device string) (Backend, error) {
	if strings.TrimSpace(device) == "" {
		return r.SelectContext(ctx, sessionID)
	}
	r.mu.RLock()
	resolver := r.device
	r.mu.RUnlock()
	if resolver == nil {
		return nil, fmt.Errorf("%w: device %q", ErrUnknownBackend, device)
	}
	return resolver(ctx, sessionID, device)
}

// Select returns the backend for a session without a caller context: its
// binding when present, the resolver's result otherwise, and the default
// backend as the final fallback.
func (r *Router) Select(sessionID string) (Backend, error) {
	return r.SelectContext(context.Background(), sessionID)
}

// SelectContext is Select with a context for the resolver. Selection order:
//
//  1. an explicit session binding;
//  2. the resolver (nil backend means "fall through");
//  3. the default backend.
//
// A resolver error is returned unchanged. Callers must treat it as a hard
// failure rather than falling back to local execution: silently running on the
// wrong host is worse than reporting that the selected environment is
// unavailable.
func (r *Router) SelectContext(ctx context.Context, sessionID string) (Backend, error) {
	r.mu.RLock()
	if id, ok := r.bindings[sessionID]; ok {
		b, registered := r.backends[id]
		r.mu.RUnlock()
		if !registered {
			return nil, fmt.Errorf("%w: bound backend %q", ErrUnknownBackend, id)
		}
		return b, nil
	}
	resolver := r.resolver
	r.mu.RUnlock()

	if resolver != nil {
		b, err := resolver(ctx, sessionID)
		if err != nil {
			return nil, err
		}
		if b != nil {
			return b, nil
		}
	}

	r.mu.RLock()
	defer r.mu.RUnlock()
	b, ok := r.backends[r.defaultID]
	if !ok {
		return nil, fmt.Errorf("%w: default %q is not registered", ErrNoBackend, r.defaultID)
	}
	return b, nil
}

// Manifest returns the manifest of the backend selected for a session.
func (r *Router) Manifest(ctx context.Context, sessionID string) (Manifest, error) {
	b, err := r.SelectContext(ctx, sessionID)
	if err != nil {
		return Manifest{}, err
	}
	return b.Manifest(ctx)
}
