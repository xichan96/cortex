package sandbox_test

import (
	"testing"

	"go.uber.org/goleak"
)

// TestMain fails the package when a test leaks a goroutine. Sandboxed process
// execution starts reaper/timeout goroutines that must be drained by the
// caller; a residual goroutine here means cleanup is missing.
func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m)
}
