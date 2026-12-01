package sql

import (
	"context"
	"testing"

	"gorm.io/gorm"
)

// TestExecuteBeginError covers the Begin failure branch: the default database
// exists but its connection pool is already closed, so starting a transaction
// fails before the callback runs.
func TestExecuteBeginError(t *testing.T) {
	db := openTestDB(t)
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("db.DB: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("close underlying pool: %v", err)
	}

	withDefaultDB(t, func() *gorm.DB { return db })

	called := false
	err = NewSqlTX().Execute(context.Background(), func(context.Context) error {
		called = true
		return nil
	})
	if err == nil {
		t.Fatal("Execute succeeded on a closed pool, want a transaction error")
	}
	if called {
		t.Fatal("callback ran even though Begin failed")
	}
}
