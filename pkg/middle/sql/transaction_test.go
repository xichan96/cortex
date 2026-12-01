package sql

import (
	"context"
	stderrors "errors"
	"sync"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func newTxTestDB(t *testing.T) *gorm.DB {
	t.Helper()

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: SilentLogger})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sql.DB: %v", err)
	}
	// A single connection is required for ":memory:" plus nested transactions:
	// every transaction must observe the same database.
	sqlDB.SetMaxOpenConns(1)
	sqlDB.SetMaxIdleConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })

	if err := db.Exec(`CREATE TABLE tx_items (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL)`).Error; err != nil {
		t.Fatalf("create table: %v", err)
	}
	return db
}

func withTxDB(ctx context.Context, db *gorm.DB) context.Context {
	return context.WithValue(ctx, dbKey, db)
}

// insertFromCtx inserts through the *gorm.DB carried by ctx, proving Execute
// hands the transaction (not the root connection) to the callback.
func insertFromCtx(ctx context.Context, name string) error {
	db, ok := ctx.Value(dbKey).(*gorm.DB)
	if !ok || db == nil {
		return stderrors.New("no *gorm.DB in context")
	}
	return db.Exec(`INSERT INTO tx_items (name) VALUES (?)`, name).Error
}

func countItems(t *testing.T, db *gorm.DB) int {
	t.Helper()
	var count int64
	if err := db.Table("tx_items").Count(&count).Error; err != nil {
		t.Fatalf("count items: %v", err)
	}
	return int(count)
}

// withDefaultDB temporarily installs a package-level default DB factory.
// Tests in this file must not run in parallel: defaultDB is process-wide.
func withDefaultDB(t *testing.T, fn DefaultDB) {
	t.Helper()
	prev := defaultDB
	SetDefaultDB(fn)
	t.Cleanup(func() { SetDefaultDB(prev) })
}

func TestSqlTXCommit(t *testing.T) {
	db := newTxTestDB(t)
	ctx := withTxDB(context.Background(), db)

	err := NewSqlTX().Execute(ctx, func(inner context.Context) error {
		if _, ok := inner.Value(dbKey).(*gorm.DB); !ok {
			t.Fatal("tx context is missing *gorm.DB")
		}
		if inner.Value(txKey) == nil {
			t.Fatal("tx context is missing tx marker")
		}
		return insertFromCtx(inner, "committed")
	})
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if got := countItems(t, db); got != 1 {
		t.Fatalf("items = %d, want 1 after commit", got)
	}
}

func TestSqlTXRollbackOnCallbackError(t *testing.T) {
	db := newTxTestDB(t)
	ctx := withTxDB(context.Background(), db)
	sentinel := stderrors.New("callback failed")

	err := NewSqlTX().Execute(ctx, func(inner context.Context) error {
		if err := insertFromCtx(inner, "rolled-back"); err != nil {
			return err
		}
		return sentinel
	})
	if !stderrors.Is(err, sentinel) {
		t.Fatalf("Execute() error = %v, want %v", err, sentinel)
	}
	if got := countItems(t, db); got != 0 {
		t.Fatalf("items = %d, want 0 after rollback", got)
	}
}

func TestSqlTXNestedCommit(t *testing.T) {
	db := newTxTestDB(t)
	ctx := withTxDB(context.Background(), db)
	tx := NewSqlTX()

	err := tx.Execute(ctx, func(outer context.Context) error {
		if err := insertFromCtx(outer, "outer"); err != nil {
			return err
		}
		// A nested Execute joins the outer transaction instead of beginning a
		// second one.
		return tx.Execute(outer, func(inner context.Context) error {
			if inner.Value(txKey) == nil {
				t.Fatal("nested context lost the tx marker")
			}
			return insertFromCtx(inner, "inner")
		})
	})
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if got := countItems(t, db); got != 2 {
		t.Fatalf("items = %d, want 2 after nested commit", got)
	}
}

func TestSqlTXNestedRollbackWhenOuterFails(t *testing.T) {
	db := newTxTestDB(t)
	ctx := withTxDB(context.Background(), db)
	tx := NewSqlTX()
	outerErr := stderrors.New("outer failed")

	err := tx.Execute(ctx, func(outer context.Context) error {
		if err := insertFromCtx(outer, "outer"); err != nil {
			return err
		}
		if err := tx.Execute(outer, func(inner context.Context) error {
			return insertFromCtx(inner, "inner")
		}); err != nil {
			return err
		}
		return outerErr
	})
	if !stderrors.Is(err, outerErr) {
		t.Fatalf("Execute() error = %v, want %v", err, outerErr)
	}
	if got := countItems(t, db); got != 0 {
		t.Fatalf("items = %d, want 0 when the outer transaction rolls back", got)
	}
}

func TestSqlTXNestedErrorPropagates(t *testing.T) {
	db := newTxTestDB(t)
	ctx := withTxDB(context.Background(), db)
	tx := NewSqlTX()
	innerErr := stderrors.New("inner failed")

	err := tx.Execute(ctx, func(outer context.Context) error {
		if err := insertFromCtx(outer, "outer"); err != nil {
			return err
		}
		if err := tx.Execute(outer, func(context.Context) error {
			return innerErr
		}); err != nil {
			return err
		}
		return nil
	})
	if !stderrors.Is(err, innerErr) {
		t.Fatalf("Execute() error = %v, want %v", err, innerErr)
	}
	if got := countItems(t, db); got != 0 {
		t.Fatalf("items = %d, want 0 after inner error", got)
	}
}

func TestSqlTXRollbackOnPanic(t *testing.T) {
	db := newTxTestDB(t)
	ctx := withTxDB(context.Background(), db)

	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("expected panic to propagate")
			}
		}()
		_ = NewSqlTX().Execute(ctx, func(inner context.Context) error {
			if err := insertFromCtx(inner, "panicked"); err != nil {
				return err
			}
			panic("boom")
		})
	}()

	if got := countItems(t, db); got != 0 {
		t.Fatalf("items = %d, want 0 after panic rollback", got)
	}
}

func TestSqlTXRejectsNonDBContextValue(t *testing.T) {
	ctx := context.WithValue(context.Background(), dbKey, "not-a-db")

	executed := false
	err := NewSqlTX().Execute(ctx, func(context.Context) error {
		executed = true
		return nil
	})
	if !stderrors.Is(err, DBKeyError) {
		t.Fatalf("Execute() error = %v, want DBKeyError", err)
	}
	if executed {
		t.Fatal("callback ran despite an invalid db context value")
	}
}

func TestSqlTXMissingDefaultDB(t *testing.T) {
	withDefaultDB(t, nil)

	executed := false
	err := NewSqlTX().Execute(context.Background(), func(context.Context) error {
		executed = true
		return nil
	})
	if !stderrors.Is(err, DefaultDBError) {
		t.Fatalf("Execute() error = %v, want DefaultDBError", err)
	}
	if executed {
		t.Fatal("callback ran without any database")
	}
}

func TestSqlTXDefaultDBFallback(t *testing.T) {
	db := newTxTestDB(t)
	withDefaultDB(t, func() *gorm.DB { return db })

	err := NewSqlTX().Execute(context.Background(), func(inner context.Context) error {
		return insertFromCtx(inner, "via-default")
	})
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if got := countItems(t, db); got != 1 {
		t.Fatalf("items = %d, want 1 via default DB", got)
	}
}

func TestSqlTXDefaultDBReturningNil(t *testing.T) {
	withDefaultDB(t, func() *gorm.DB { return nil })

	executed := false
	err := NewSqlTX().Execute(context.Background(), func(context.Context) error {
		executed = true
		return nil
	})
	if !stderrors.Is(err, DefaultDBError) {
		t.Fatalf("Execute() error = %v, want DefaultDBError for a nil DB", err)
	}
	if executed {
		t.Fatal("callback ran with a nil database")
	}
}

func TestSqlTXInjectedDBIgnoresDefault(t *testing.T) {
	db := newTxTestDB(t)
	withDefaultDB(t, nil)

	ctx := withTxDB(context.Background(), db)
	if err := NewSqlTX().Execute(ctx, func(inner context.Context) error {
		return insertFromCtx(inner, "injected")
	}); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if got := countItems(t, db); got != 1 {
		t.Fatalf("items = %d, want 1 from the injected DB", got)
	}
}

func TestSqlTXConcurrentCommit(t *testing.T) {
	db := newTxTestDB(t)
	ctx := withTxDB(context.Background(), db)

	const goroutines = 20
	var wg sync.WaitGroup
	errs := make(chan error, goroutines)
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs <- NewSqlTX().Execute(ctx, func(inner context.Context) error {
				return insertFromCtx(inner, "concurrent")
			})
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent Execute() error = %v", err)
		}
	}

	if got := countItems(t, db); got != goroutines {
		t.Fatalf("items = %d, want %d", got, goroutines)
	}
}
