package session

import (
	"testing"

	"go.uber.org/goleak"
)

// TestMain fails the package when a test leaks a goroutine. Sessions start a
// background wake/dispatch pipeline, so every test that builds one must Close
// it; a residual goroutine here means a lifecycle bug (or a test that forgot
// to close).
//
// database/sql.(*DB).connectionOpener is ignored on purpose:
// ObserveAssistantFeedback goes through mem.SharedSQLiteManager, a process-wide
// singleton keyed by database path (session/mem/shared.go). Its *sql.DB is cached
// for the process lifetime and SQLite.Close is a no-op by design (the pool may
// be shared by unrelated sessions), so the pool's opener goroutine cannot be
// stopped from a test. Ignoring exactly that top frame keeps every other leak
// (session loops, queues, compression) fatal.
// mvdan.cc/sh/v3/interp.DefaultExecHandler.func1.1 is ignored on purpose: on
// context cancellation the interpreter's exec handler sends SIGINT, sleeps for
// its 2s killTimeout, then sends SIGKILL (vendor/mvdan.cc/sh/v3/interp/
// handler.go). Closing a session with a live `sleep 30` background shell
// therefore leaves that short-lived timer goroutine behind even though the
// process is already reaped. The top frame is time.Sleep, so the filter has to
// match the function anywhere in the stack. It is scoped to that one upstream
// closure; every other sleeping/leaked goroutine still fails the check.
func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m,
		goleak.IgnoreTopFunction("database/sql.(*DB).connectionOpener"),
		goleak.IgnoreAnyFunction("mvdan.cc/sh/v3/interp.DefaultExecHandler.func1.1"),
		goleak.IgnoreAnyFunction("mvdan.cc/sh/v3/interp.(*Runner).Reset.DefaultExecHandler.func1.1"),
	)
}
