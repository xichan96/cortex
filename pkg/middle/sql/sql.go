// Package sql provides GORM helpers, transactions and dialect adapters.
package sql

import (
	"context"
	"sync"

	"gorm.io/gorm"

	"github.com/xichan96/cortex/pkg/errors"
)

type Transaction interface {
	Execute(ctx context.Context, fn func(context.Context) error) error
}

type contextKey string

const (
	dbKey contextKey = "__db"
	txKey contextKey = "__tx"
)

var (
	DBKeyError     = errors.EC_SQL_DB_KEY_ERROR
	DefaultDBError = errors.EC_SQL_DEFAULT_DB_ERROR
)

type DefaultDB func() *gorm.DB

var (
	defaultDBMu sync.RWMutex
	defaultDB   DefaultDB
)

// SetDefaultDB installs the process-wide default database resolver. Passing
// nil clears it. It is safe to call concurrently with getDefaultDB.
func SetDefaultDB(fn DefaultDB) {
	defaultDBMu.Lock()
	defaultDB = fn
	defaultDBMu.Unlock()
}

// getDefaultDB returns the current default resolver, or nil if unset.
func getDefaultDB() DefaultDB {
	defaultDBMu.RLock()
	defer defaultDBMu.RUnlock()
	return defaultDB
}

type SqlTX struct{}

func NewSqlTX() Transaction {
	return &SqlTX{}
}

func (m SqlTX) Execute(ctx context.Context, fun func(ctx context.Context) error) error {
	dbVal := ctx.Value(dbKey)
	txVal := ctx.Value(txKey)

	var db *gorm.DB
	if dbVal != nil {
		var ok bool
		db, ok = dbVal.(*gorm.DB)
		if !ok {
			return DBKeyError
		}
	} else {
		resolve := getDefaultDB()
		if resolve == nil {
			return DefaultDBError
		}
		db = resolve()
	}

	if db == nil {
		// A configured DefaultDB factory may return nil (for example before
		// the host finished wiring its pool). Fail closed instead of letting
		// Begin panic on a nil *gorm.DB.
		return DefaultDBError
	}

	if txVal != nil {
		return fun(ctx)
	}

	tx := db.Begin()
	if tx.Error != nil {
		return tx.Error
	}
	defer tx.Rollback()

	newCtx := context.WithValue(ctx, dbKey, tx)
	newCtx = context.WithValue(newCtx, txKey, struct{}{})
	if err := fun(newCtx); err != nil {
		return err
	}
	if err := tx.Commit().Error; err != nil {
		return err
	}
	return nil
}

func NewBaseOpr(db *gorm.DB) *BaseOpr {
	return &BaseOpr{db: db}
}
