package shell

import (
	"testing"

	"go.uber.org/goleak"
)

// TestMain fails the package when a test leaks a goroutine. The package starts
// background work that must be stopped by its owner; a residual goroutine here
// means cleanup is missing (or the code under test does not shut down).
//
// mvdan.cc/sh/v3/interp.DefaultExecHandler.func1.1 is ignored on purpose: when
// a background shell is cancelled, the interpreter's exec handler sends SIGINT
// to the child, sleeps for its 2s killTimeout, then sends SIGKILL
// (vendor/mvdan.cc/sh/v3/interp/handler.go). Closing a manager that owns a
// long-running `sleep 30` therefore leaves that bounded shutdown timer behind
// even though the child was already reaped. The top frame is time.Sleep, so the
// filter matches the function anywhere in the stack; it is scoped to that one
// upstream closure so every other sleeping/leaked goroutine still fails.
func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m,
		goleak.IgnoreAnyFunction("mvdan.cc/sh/v3/interp.DefaultExecHandler.func1.1"),
		goleak.IgnoreAnyFunction("mvdan.cc/sh/v3/interp.(*Runner).Reset.DefaultExecHandler.func1.1"),
	)
}
