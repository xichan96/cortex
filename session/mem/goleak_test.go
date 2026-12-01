package mem

import (
	"testing"

	"go.uber.org/goleak"
)

// TestMain fails the package when a test leaks a goroutine. The ingest loop and
// shared memory manager start background work that must be stopped by their
// owner; a residual goroutine here means cleanup is missing.
//
// database/sql.(*DB).connectionOpener is ignored on purpose: tests that use
// SharedSQLiteManager go through chatstore.OpenSharedChatStore, a process-wide
// pool keyed by database path (session/chatstore/sqlite.go: sharedDBBy). It
// lives for the process lifetime and SQLite.Close is a no-op by design, so its
// opener goroutine cannot be stopped from a test. Ignoring exactly that top
// frame keeps every ingest/loop/manager leak fatal.
func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m,
		goleak.IgnoreTopFunction("database/sql.(*DB).connectionOpener"),
	)
}
