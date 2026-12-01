package sqlite

import (
	"errors"
	"testing"

	cerrors "github.com/xichan96/cortex/pkg/errors"
	sqlpkg "github.com/xichan96/cortex/pkg/middle/sql"
)

// TestNewClientMemoryOverridesAndHook covers the non-default pool settings and
// the enabled error hook: callbacks must be registered and translate real
// constraint failures.
func TestNewClientMemoryOverridesAndHook(t *testing.T) {
	client, err := NewClient(&Config{
		Path:           ":memory:",
		MaxOpenConn:    1,
		MaxIdleConn:    1,
		MaxIdleTimeSec: 30,
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	sqlDB, err := client.DB.DB()
	if err != nil {
		t.Fatalf("db.DB: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })

	if got := sqlDB.Stats().MaxOpenConnections; got != 1 {
		t.Fatalf("MaxOpenConnections = %d, want the configured 1", got)
	}
	if client.DB.Callback().Create().Get(wrapErrorName) == nil {
		t.Fatal("error hook should be registered when DisableErrorHook is false")
	}

	if err := client.DB.AutoMigrate(&dupKeyModel{}); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	if err := client.DB.Create(&dupKeyModel{Name: "alice"}).Error; err != nil {
		t.Fatalf("seed insert: %v", err)
	}
	err = client.DB.Create(&dupKeyModel{Name: "alice"}).Error
	if !errors.Is(err, cerrors.EC_SQL_DUPLICATE_KEY) {
		t.Fatalf("duplicate error = %v, want EC_SQL_DUPLICATE_KEY", err)
	}
}

// TestNewClientInvalidPath covers the open failure branch without touching a
// real database server: the path is an existing directory, which SQLite cannot
// use as a database file.
func TestNewClientInvalidPath(t *testing.T) {
	client, err := NewClient(&Config{Path: t.TempDir()})
	if err == nil {
		if client != nil {
			if sqlDB, dbErr := client.DB.DB(); dbErr == nil {
				_ = sqlDB.Close()
			}
		}
		t.Fatal("NewClient accepted a directory as the database path")
	}
	if client != nil {
		t.Fatalf("NewClient returned a client alongside an error: %+v", client)
	}
}

// TestNewClientDisableHookWithLogConfig covers the disabled error hook plus a
// caller-supplied log configuration.
func TestNewClientDisableHookWithLogConfig(t *testing.T) {
	client, err := NewClient(&Config{
		Path:             ":memory:",
		MaxOpenConn:      2,
		MaxIdleConn:      1,
		MaxIdleTimeSec:   1,
		DisableErrorHook: true,
		LogConfig:        &sqlpkg.LogConfig{Level: sqlpkg.InfoLevel, SlowThreshold: 2},
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	sqlDB, err := client.DB.DB()
	if err != nil {
		t.Fatalf("db.DB: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })

	if client.DB.Callback().Create().Get(wrapErrorName) != nil {
		t.Fatal("error hook should not be registered when DisableErrorHook is true")
	}
}
