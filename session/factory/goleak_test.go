package factory

import (
	"testing"

	"go.uber.org/goleak"
)

// TestMain fails the package when a test leaks a goroutine. The factory owns
// queue processors and per-session pipelines, so every test that constructs
// one must Shutdown/Close it; a residual goroutine means cleanup is missing.
//
// database/sql.(*DB).connectionOpener is ignored on purpose: tests that
// exercise Memory.PersistEnabled / Type=sqlite create a chatstore SQLite
// provider, whose *sql.DB comes from the process-wide shared pool
// (session/chatstore: sharedDBBy). That pool outlives every factory and
// SQLite.Close is a no-op, so its opener goroutine cannot be stopped from a
// test. Ignoring exactly that top frame keeps factory/session/queue leaks
// fatal.
func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m,
		goleak.IgnoreTopFunction("database/sql.(*DB).connectionOpener"),
		goleak.IgnoreAnyFunction("mvdan.cc/sh/v3/interp.(*Runner).Reset.DefaultExecHandler.func1.1"),
	)
}
