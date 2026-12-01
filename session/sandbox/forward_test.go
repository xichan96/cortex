package sandbox_test

import (
	"errors"
	"testing"

	pkgsandbox "github.com/xichan96/cortex/pkg/sandbox"
	"github.com/xichan96/cortex/session/sandbox"
)

// TestCoreIsForwardedFromPkgSandbox guards the compatibility layer: existing
// session/sandbox callers must keep working, and sentinel errors must stay
// identical so errors.Is works across both import paths.
func TestCoreIsForwardedFromPkgSandbox(t *testing.T) {
	sentinels := []struct {
		name        string
		sessionSide error
		pkg         error
	}{
		{"ErrPathEscape", sandbox.ErrPathEscape, pkgsandbox.ErrPathEscape},
		{"ErrTimeout", sandbox.ErrTimeout, pkgsandbox.ErrTimeout},
		{"ErrCanceled", sandbox.ErrCanceled, pkgsandbox.ErrCanceled},
		{"ErrInvalidSpec", sandbox.ErrInvalidSpec, pkgsandbox.ErrInvalidSpec},
	}
	for _, s := range sentinels {
		if !errors.Is(s.sessionSide, s.pkg) || !errors.Is(s.pkg, s.sessionSide) {
			t.Errorf("%s is not shared between session/sandbox and pkg/sandbox", s.name)
		}
	}

	sb, err := sandbox.NewHostSandbox(sandbox.HostOptions{Root: t.TempDir()})
	if err != nil {
		t.Fatalf("NewHostSandbox: %v", err)
	}
	// HostSandbox is an alias, so the concrete value satisfies the core
	// interface used by pkg/sandbox consumers.
	var _ pkgsandbox.Sandbox = sb
	if sb.Name() != "host" {
		t.Fatalf("Name() = %q, want host", sb.Name())
	}

	backend, err := sandbox.ParseBackend("host")
	if err != nil {
		t.Fatalf("ParseBackend: %v", err)
	}
	if backend != pkgsandbox.BackendHost {
		t.Fatalf("ParseBackend(host) = %q, want %q", backend, pkgsandbox.BackendHost)
	}

	if sandbox.DefaultMaxOutputBytes != pkgsandbox.DefaultMaxOutputBytes {
		t.Fatal("DefaultMaxOutputBytes differs between import paths")
	}
}
