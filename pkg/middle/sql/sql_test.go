package sql

import (
	"context"
	stderrors "errors"
	"strings"
	"sync"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

type txRecord struct {
	ID   uint `gorm:"primaryKey"`
	Name string
}

func (txRecord) TableName() string { return "tx_records" }

func openTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := "file:" + strings.ReplaceAll(t.Name(), "/", "_") + "?mode=memory&cache=shared"
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatalf("gorm.Open: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("db.DB: %v", err)
	}
	// An in-memory database lives per connection; pin one connection so the
	// transaction test sees the same database before and after commit.
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&txRecord{}); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	return db
}

func countRecords(t *testing.T, db *gorm.DB) int64 {
	t.Helper()
	var n int64
	if err := db.Model(&txRecord{}).Count(&n).Error; err != nil {
		t.Fatalf("count: %v", err)
	}
	return n
}

// withDefaultDB is defined in transaction_test.go. It saves and restores the
// previous resolver, so tests that install different factories stay isolated.

func TestExecuteWithoutDefaultDB(t *testing.T) {
	withDefaultDB(t, nil)
	called := false
	err := NewSqlTX().Execute(context.Background(), func(context.Context) error {
		called = true
		return nil
	})
	if !stderrors.Is(err, DefaultDBError) {
		t.Fatalf("Execute error = %v, want DefaultDBError", err)
	}
	if called {
		t.Fatal("callback ran without a database")
	}
}

func TestExecuteRejectsWrongDBKeyType(t *testing.T) {
	withDefaultDB(t, nil)
	ctx := context.WithValue(context.Background(), dbKey, "not-a-db")
	called := false
	err := NewSqlTX().Execute(ctx, func(context.Context) error {
		called = true
		return nil
	})
	if !stderrors.Is(err, DBKeyError) {
		t.Fatalf("Execute error = %v, want DBKeyError", err)
	}
	if called {
		t.Fatal("callback ran with an invalid db key")
	}
}

func TestExecuteCommits(t *testing.T) {
	db := openTestDB(t)
	withDefaultDB(t, func() *gorm.DB { return db })

	err := NewSqlTX().Execute(context.Background(), func(ctx context.Context) error {
		tx, ok := ctx.Value(dbKey).(*gorm.DB)
		if !ok {
			t.Fatalf("context db = %T, want *gorm.DB", ctx.Value(dbKey))
		}
		if ctx.Value(txKey) == nil {
			t.Fatal("transaction marker missing from context")
		}
		return tx.Create(&txRecord{Name: "committed"}).Error
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got := countRecords(t, db); got != 1 {
		t.Fatalf("record count = %d, want 1 (commit)", got)
	}
}

func TestExecuteRollsBackOnError(t *testing.T) {
	db := openTestDB(t)
	withDefaultDB(t, func() *gorm.DB { return db })

	boom := stderrors.New("boom")
	err := NewSqlTX().Execute(context.Background(), func(ctx context.Context) error {
		tx := ctx.Value(dbKey).(*gorm.DB)
		if err := tx.Create(&txRecord{Name: "rolled-back"}).Error; err != nil {
			t.Fatalf("create: %v", err)
		}
		return boom
	})
	if !stderrors.Is(err, boom) {
		t.Fatalf("Execute error = %v, want %v", err, boom)
	}
	if got := countRecords(t, db); got != 0 {
		t.Fatalf("record count = %d, want 0 (rollback)", got)
	}
}

// TestExecuteNestedReusesTransaction verifies a nested Execute joins the
// ambient transaction instead of opening a second one, and that an outer
// rollback discards the nested write too.
func TestExecuteNestedReusesTransaction(t *testing.T) {
	db := openTestDB(t)
	withDefaultDB(t, func() *gorm.DB { return db })
	tx := NewSqlTX()
	boom := stderrors.New("outer failure")

	err := tx.Execute(context.Background(), func(ctx context.Context) error {
		outer := ctx.Value(dbKey).(*gorm.DB)
		if err := outer.Create(&txRecord{Name: "outer"}).Error; err != nil {
			return err
		}
		return tx.Execute(ctx, func(innerCtx context.Context) error {
			inner := innerCtx.Value(dbKey).(*gorm.DB)
			if inner != outer {
				t.Fatalf("nested Execute used a different transaction")
			}
			if err := inner.Create(&txRecord{Name: "inner"}).Error; err != nil {
				return err
			}
			return boom
		})
	})
	if !stderrors.Is(err, boom) {
		t.Fatalf("Execute error = %v, want %v", err, boom)
	}
	if got := countRecords(t, db); got != 0 {
		t.Fatalf("record count = %d, want 0 (outer rollback)", got)
	}
}

func TestBaseOprDBPrecedence(t *testing.T) {
	ctxDB := &gorm.DB{}
	ownDB := &gorm.DB{}
	defaultDB := &gorm.DB{}
	withDefaultDB(t, func() *gorm.DB { return defaultDB })

	withCtx := context.WithValue(context.Background(), dbKey, ctxDB)

	cases := []struct {
		name string
		opr  *BaseOpr
		ctx  context.Context
		want *gorm.DB
	}{
		{"context wins", NewBaseOpr(ownDB), withCtx, ctxDB},
		{"own db", NewBaseOpr(ownDB), context.Background(), ownDB},
		{"default db", NewBaseOpr(nil), context.Background(), defaultDB},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.opr.DB(tc.ctx); got != tc.want {
				t.Fatalf("DB() = %p, want %p", got, tc.want)
			}
		})
	}

	if got := NewBaseOpr(nil).NewDB(); got != defaultDB {
		t.Fatalf("NewDB() = %p, want default %p", got, defaultDB)
	}

	SetDefaultDB(nil)
	if got := NewBaseOpr(nil).DB(context.Background()); got != nil {
		t.Fatalf("DB() without default = %p, want nil", got)
	}
	if got := NewBaseOpr(nil).NewDB(); got != nil {
		t.Fatalf("NewDB() without default = %p, want nil", got)
	}
}

// TestDefaultDBConcurrentAccess hammers SetDefaultDB from several goroutines
// while readers resolve the default. Run with -race: the unsynchronised
// implementation this replaced raced on the defaultDB function value.
func TestDefaultDBConcurrentAccess(t *testing.T) {
	withDefaultDB(t, nil)
	dbA := &gorm.DB{}
	dbB := &gorm.DB{}

	const goroutines = 8
	const iterations = 500
	var wg sync.WaitGroup
	wg.Add(goroutines)
	for i := 0; i < goroutines; i++ {
		go func(i int) {
			defer wg.Done()
			target := dbA
			if i%2 == 1 {
				target = dbB
			}
			for j := 0; j < iterations; j++ {
				SetDefaultDB(func() *gorm.DB { return target })
				if got := NewBaseOpr(nil).NewDB(); got != dbA && got != dbB {
					t.Errorf("NewDB() = %p, want one of the configured databases", got)
					return
				}
			}
		}(i)
	}
	wg.Wait()
}
