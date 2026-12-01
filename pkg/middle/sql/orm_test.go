package sql

import (
	"context"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func newOrmTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: SilentLogger})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sql.DB: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	return db
}

func TestBaseOprDBPrefersContext(t *testing.T) {
	db := newOrmTestDB(t)
	ctx := context.WithValue(context.Background(), dbKey, db)

	if got := NewBaseOpr(nil).DB(ctx); got != db {
		t.Fatalf("DB(ctx) = %p, want the context DB %p", got, db)
	}
}

func TestBaseOprDBFallsBackToInstance(t *testing.T) {
	db := newOrmTestDB(t)
	if got := NewBaseOpr(db).DB(context.Background()); got != db {
		t.Fatalf("DB() = %p, want the instance DB %p", got, db)
	}
}

func TestBaseOprDBWrongContextTypeReturnsNil(t *testing.T) {
	db := newOrmTestDB(t)
	ctx := context.WithValue(context.Background(), dbKey, "not-a-db")

	if got := NewBaseOpr(db).DB(ctx); got != nil {
		t.Fatalf("DB() = %p, want nil for a non-*gorm.DB context value", got)
	}
}

func TestBaseOprDBWithoutAnyDatabaseReturnsNil(t *testing.T) {
	withDefaultDB(t, nil)
	if got := NewBaseOpr(nil).DB(context.Background()); got != nil {
		t.Fatalf("DB() = %p, want nil", got)
	}
}

func TestBaseOprSilentDBNilDoesNotPanic(t *testing.T) {
	withDefaultDB(t, nil)
	if got := NewBaseOpr(nil).SilentDB(context.Background()); got != nil {
		t.Fatalf("SilentDB() = %p, want nil", got)
	}
}

func TestBaseOprSilentDBWrapsSession(t *testing.T) {
	db := newOrmTestDB(t)
	got := NewBaseOpr(db).SilentDB(context.Background())
	if got == nil {
		t.Fatal("SilentDB() = nil, want a session")
	}
	if got == db {
		t.Fatal("SilentDB() must return a session, not the root *gorm.DB")
	}
}
