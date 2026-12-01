package sqlite

import (
	"errors"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	cerrors "github.com/xichan96/cortex/pkg/errors"
)

// openMemoryDB opens an isolated in-memory database pinned to one connection so
// every statement in a test sees the same schema.
func openMemoryDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{
		Logger: gormlogger.Default.LogMode(gormlogger.Silent),
	})
	if err != nil {
		t.Fatalf("gorm.Open: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("db.DB: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&dupKeyModel{}); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	return db
}

func TestRegisterCallbacksRegistersAll(t *testing.T) {
	db := openMemoryDB(t)
	RegisterCallbacks(db)

	getters := map[string]func(string) func(*gorm.DB){
		"create": db.Callback().Create().Get,
		"query":  db.Callback().Query().Get,
		"delete": db.Callback().Delete().Get,
		"update": db.Callback().Update().Get,
		"row":    db.Callback().Row().Get,
		"raw":    db.Callback().Raw().Get,
	}
	for name, get := range getters {
		if get(wrapErrorName) == nil {
			t.Errorf("%s callback %q not registered", name, wrapErrorName)
		}
	}
}

// TestWrapErrCallbackMapsDatabaseErrors drives real SQLite failures through the
// registered callbacks and asserts each one is translated to the error code
// callers rely on.
func TestWrapErrCallbackMapsDatabaseErrors(t *testing.T) {
	db := openMemoryDB(t)
	RegisterCallbacks(db)

	if err := db.Create(&dupKeyModel{ID: 1, Name: "alice"}).Error; err != nil {
		t.Fatalf("seed insert: %v", err)
	}

	t.Run("create duplicate", func(t *testing.T) {
		err := db.Create(&dupKeyModel{ID: 2, Name: "alice"}).Error
		if !errors.Is(err, cerrors.EC_SQL_DUPLICATE_KEY) {
			t.Fatalf("create error = %v, want EC_SQL_DUPLICATE_KEY", err)
		}
	})

	t.Run("query not found", func(t *testing.T) {
		var missing dupKeyModel
		err := db.Where("id = ?", 9999).First(&missing).Error
		if !errors.Is(err, cerrors.EC_SQL_NOT_FOUND) {
			t.Fatalf("query error = %v, want EC_SQL_NOT_FOUND", err)
		}
	})

	t.Run("raw error", func(t *testing.T) {
		err := db.Exec("UPDATE definitely_missing_table SET name = ?", "x").Error
		if !errors.Is(err, cerrors.EC_SQL_ERROR) {
			t.Fatalf("raw error = %v, want EC_SQL_ERROR", err)
		}
	})

	t.Run("update error", func(t *testing.T) {
		err := db.Table("definitely_missing_table").Where("id = ?", 1).Update("name", "x").Error
		if !errors.Is(err, cerrors.EC_SQL_ERROR) {
			t.Fatalf("update error = %v, want EC_SQL_ERROR", err)
		}
	})

	t.Run("delete error", func(t *testing.T) {
		err := db.Table("definitely_missing_table").Where("id = ?", 1).Delete(&dupKeyModel{}).Error
		if !errors.Is(err, cerrors.EC_SQL_ERROR) {
			t.Fatalf("delete error = %v, want EC_SQL_ERROR", err)
		}
	})
}
