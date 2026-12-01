package engine

import (
	"testing"

	"go.uber.org/goleak"
)

// TestMain fails the package when a test leaks a goroutine. The engine starts
// no goroutines at construction time, so a leak here always means a test (or
// the code under test) failed to drain background work before returning.
func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m)
}
