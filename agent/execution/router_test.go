package execution

import (
	"context"
	"errors"
	"testing"
)

type fakeBackend struct {
	id string
}

func (f fakeBackend) ID() BackendID { return BackendID(f.id) }
func (f fakeBackend) Kind() Kind    { return KindLocal }
func (f fakeBackend) Manifest(context.Context) (Manifest, error) {
	return Manifest{BackendID: BackendID(f.id), Kind: KindLocal}, nil
}
func (f fakeBackend) Exec(context.Context, ExecRequest) (ExecResult, error) {
	return ExecResult{BackendID: BackendID(f.id)}, nil
}
func (f fakeBackend) ReadFile(context.Context, string, int64, int) ([]byte, bool, error) {
	return nil, false, nil
}
func (f fakeBackend) WriteFile(context.Context, string, []byte, int64) error { return nil }
func (f fakeBackend) Stat(context.Context, string) (FileInfo, error)         { return FileInfo{}, nil }
func (f fakeBackend) List(context.Context, string) ([]FileInfo, error)       { return nil, nil }
func (f fakeBackend) Cancel(context.Context, string) error                   { return nil }

func mustRegister(t *testing.T, r *Router, b Backend) {
	t.Helper()
	if err := r.Register(b); err != nil {
		t.Fatalf("Register(%s): %v", b.ID(), err)
	}
}

func TestRouterDefaultsToLocal(t *testing.T) {
	r := NewRouter()
	local := fakeBackend{id: "local"}
	mustRegister(t, r, local)
	for _, session := range []string{"", "session-1"} {
		b, err := r.Select(session)
		if err != nil {
			t.Fatalf("Select(%q): %v", session, err)
		}
		if b.ID() != LocalBackendID {
			t.Fatalf("Select(%q) = %q, want local", session, b.ID())
		}
	}
}

func TestRouterUsesSessionBinding(t *testing.T) {
	r := NewRouter()
	mustRegister(t, r, fakeBackend{id: "local"})
	mustRegister(t, r, fakeBackend{id: "edge:a"})
	if err := r.Bind("session-1", "edge:a"); err != nil {
		t.Fatalf("Bind: %v", err)
	}
	bound, err := r.Select("session-1")
	if err != nil {
		t.Fatalf("Select bound: %v", err)
	}
	if bound.ID() != "edge:a" {
		t.Fatalf("bound backend = %q, want edge:a", bound.ID())
	}
	other, err := r.Select("session-2")
	if err != nil {
		t.Fatalf("Select other: %v", err)
	}
	if other.ID() != LocalBackendID {
		t.Fatalf("unbound backend = %q, want local", other.ID())
	}
	if id, ok := r.Binding("session-1"); !ok || id != "edge:a" {
		t.Fatalf("Binding = %q,%v, want edge:a,true", id, ok)
	}

	m, err := r.Manifest(context.Background(), "session-1")
	if err != nil {
		t.Fatalf("Manifest: %v", err)
	}
	if m.BackendID != "edge:a" {
		t.Fatalf("manifest backend = %q, want edge:a", m.BackendID)
	}
}

func TestRouterUnbindFallsBackToLocal(t *testing.T) {
	r := NewRouter()
	mustRegister(t, r, fakeBackend{id: "local"})
	mustRegister(t, r, fakeBackend{id: "edge:a"})
	if err := r.Bind("session-1", "edge:a"); err != nil {
		t.Fatalf("Bind: %v", err)
	}
	r.Unbind("session-1")
	b, err := r.Select("session-1")
	if err != nil {
		t.Fatalf("Select after unbind: %v", err)
	}
	if b.ID() != LocalBackendID {
		t.Fatalf("backend after unbind = %q, want local", b.ID())
	}
	// Bind with an empty ID also removes the binding.
	if err := r.Bind("session-1", "edge:a"); err != nil {
		t.Fatalf("Bind again: %v", err)
	}
	if err := r.Bind("session-1", ""); err != nil {
		t.Fatalf("Bind empty: %v", err)
	}
	if _, ok := r.Binding("session-1"); ok {
		t.Fatalf("binding not removed by empty ID")
	}
}

func TestRouterRejectsUnknownBackends(t *testing.T) {
	r := NewRouter()
	mustRegister(t, r, fakeBackend{id: "local"})
	if err := r.Bind("session-1", "edge:missing"); !errors.Is(err, ErrUnknownBackend) {
		t.Fatalf("Bind err = %v, want ErrUnknownBackend", err)
	}
	if err := r.SetDefault("edge:missing"); !errors.Is(err, ErrUnknownBackend) {
		t.Fatalf("SetDefault err = %v, want ErrUnknownBackend", err)
	}
	if _, err := r.Get("edge:missing"); !errors.Is(err, ErrUnknownBackend) {
		t.Fatalf("Get err = %v, want ErrUnknownBackend", err)
	}
	if err := r.Bind("", "local"); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("Bind empty session err = %v, want ErrInvalidRequest", err)
	}
}

func TestRouterRequiresRegisteredDefault(t *testing.T) {
	r := NewRouter()
	mustRegister(t, r, fakeBackend{id: "edge:a"})
	if _, err := r.Select("session-1"); !errors.Is(err, ErrNoBackend) {
		t.Fatalf("Select err = %v, want ErrNoBackend", err)
	}
	if err := r.SetDefault("edge:a"); err != nil {
		t.Fatalf("SetDefault: %v", err)
	}
	b, err := r.Select("session-1")
	if err != nil {
		t.Fatalf("Select after default change: %v", err)
	}
	if b.ID() != "edge:a" || r.DefaultID() != "edge:a" {
		t.Fatalf("default = %q, want edge:a", r.DefaultID())
	}
}

func TestRouterResolverSelectsBackend(t *testing.T) {
	r := NewRouter()
	mustRegister(t, r, fakeBackend{id: "local"})
	dynamic := fakeBackend{id: "edge:dev1"}
	var gotSession string
	r.SetResolver(func(_ context.Context, sessionID string) (Backend, error) {
		gotSession = sessionID
		return dynamic, nil
	})
	b, err := r.SelectContext(context.Background(), "s1")
	if err != nil {
		t.Fatalf("SelectContext: %v", err)
	}
	if b != dynamic || gotSession != "s1" {
		t.Fatalf("backend = %q, session = %q", b.ID(), gotSession)
	}
	// Select keeps working and consults the resolver with Background.
	b, err = r.Select("s2")
	if err != nil || b != dynamic {
		t.Fatalf("Select = %v/%v", b, err)
	}
}

func TestRouterExplicitBindingBeatsResolver(t *testing.T) {
	r := NewRouter()
	mustRegister(t, r, fakeBackend{id: "local"})
	mustRegister(t, r, fakeBackend{id: "edge:pinned"})
	r.SetResolver(func(context.Context, string) (Backend, error) {
		return fakeBackend{id: "edge:dynamic"}, nil
	})
	if err := r.Bind("s1", "edge:pinned"); err != nil {
		t.Fatalf("Bind: %v", err)
	}
	b, err := r.SelectContext(context.Background(), "s1")
	if err != nil {
		t.Fatalf("SelectContext: %v", err)
	}
	if b.ID() != "edge:pinned" {
		t.Fatalf("backend = %q, want explicit binding", b.ID())
	}
}

func TestRouterResolverNilFallsBackToDefault(t *testing.T) {
	r := NewRouter()
	mustRegister(t, r, fakeBackend{id: "local"})
	called := false
	r.SetResolver(func(context.Context, string) (Backend, error) {
		called = true
		return nil, nil
	})
	b, err := r.SelectContext(context.Background(), "s1")
	if err != nil {
		t.Fatalf("SelectContext: %v", err)
	}
	if !called {
		t.Fatal("resolver was not called")
	}
	if b.ID() != LocalBackendID {
		t.Fatalf("backend = %q, want local", b.ID())
	}
}

func TestRouterResolverErrorPropagates(t *testing.T) {
	r := NewRouter()
	mustRegister(t, r, fakeBackend{id: "local"})
	want := errors.New("bound edge device is offline")
	r.SetResolver(func(context.Context, string) (Backend, error) {
		return nil, want
	})
	b, err := r.SelectContext(context.Background(), "s1")
	if !errors.Is(err, want) {
		t.Fatalf("err = %v, want resolver error", err)
	}
	if b != nil {
		t.Fatalf("backend = %v, want nil on resolver error", b)
	}
	if _, err := r.Select("s1"); !errors.Is(err, want) {
		t.Fatalf("Select err = %v", err)
	}
}

func TestRouterNilResolverUsesDefault(t *testing.T) {
	r := NewRouter()
	mustRegister(t, r, fakeBackend{id: "local"})
	r.SetResolver(func(context.Context, string) (Backend, error) {
		return fakeBackend{id: "edge:x"}, nil
	})
	r.SetResolver(nil)
	b, err := r.SelectContext(context.Background(), "s1")
	if err != nil || b.ID() != LocalBackendID {
		t.Fatalf("SelectContext = %v/%v", b, err)
	}
}

func TestRouterRejectsUnregisteredBindingTarget(t *testing.T) {
	r := NewRouter()
	mustRegister(t, r, fakeBackend{id: "local"})
	mustRegister(t, r, fakeBackend{id: "edge:a"})
	if err := r.Bind("session-1", "edge:a"); err != nil {
		t.Fatalf("Bind: %v", err)
	}
	r.mu.Lock()
	delete(r.backends, BackendID("edge:a"))
	r.mu.Unlock()
	if _, err := r.Select("session-1"); !errors.Is(err, ErrUnknownBackend) {
		t.Fatalf("Select stale binding err = %v, want ErrUnknownBackend", err)
	}
}

func TestRouterRegisterValidationAndReplace(t *testing.T) {
	r := NewRouter()
	if err := r.Register(nil); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("Register(nil) err = %v, want ErrInvalidRequest", err)
	}
	if err := r.Register(fakeBackend{}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("Register(empty ID) err = %v, want ErrInvalidRequest", err)
	}
	mustRegister(t, r, fakeBackend{id: "local"})
	replacement := fakeBackend{id: "local"}
	mustRegister(t, r, replacement)
	ids := r.IDs()
	if len(ids) != 1 || ids[0] != LocalBackendID {
		t.Fatalf("IDs = %v, want [local]", ids)
	}
	got, err := r.Get(LocalBackendID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got != replacement {
		t.Fatalf("Get did not return replacement backend")
	}
}
