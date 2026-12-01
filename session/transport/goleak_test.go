package transport

import (
	"testing"

	"go.uber.org/goleak"
)

// TestMain fails the package when a test leaks a goroutine. The package starts
// background work that must be stopped by its owner; a residual goroutine here
// means cleanup is missing (or the code under test does not shut down).
func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m)
}
