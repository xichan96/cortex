package sqlite

import (
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	cerrors "github.com/xichan96/cortex/pkg/errors"
	"gorm.io/gorm"
)

type dupKeyModel struct {
	ID   uint   `gorm:"primaryKey"`
	Name string `gorm:"uniqueIndex"`
}

func newTestClient(t *testing.T) *Client {
	t.Helper()
	client, err := NewClient(&Config{
		Path:             filepath.Join(t.TempDir(), "test.db"),
		DisableErrorHook: true,
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() {
		if sqlDB, err := client.DB.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	if err := client.DB.AutoMigrate(&dupKeyModel{}); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	return client
}

func TestIsDuplicateKeyError_NonConstraint(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil", err: nil, want: false},
		{name: "record not found", err: gorm.ErrRecordNotFound, want: false},
		{name: "generic error", err: errors.New("boom"), want: false},
		{name: "wrapped generic error", err: fmt.Errorf("query: %w", errors.New("syntax error")), want: false},
		{name: "unique message", err: errors.New("constraint failed: UNIQUE constraint failed: users.name (2067)"), want: true},
		{name: "wrapped unique message", err: fmt.Errorf("insert: %w", errors.New("constraint failed: UNIQUE constraint failed: users.name (2067)")), want: true},
		{name: "primary key message", err: errors.New("PRIMARY KEY constraint failed"), want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsDuplicateKeyError(tt.err); got != tt.want {
				t.Fatalf("IsDuplicateKeyError(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}

func TestIsDuplicateKeyError_DriverErrors(t *testing.T) {
	client := newTestClient(t)

	if err := client.DB.Create(&dupKeyModel{ID: 1, Name: "alice"}).Error; err != nil {
		t.Fatalf("seed insert: %v", err)
	}

	tests := []struct {
		name string
		row  *dupKeyModel
	}{
		{name: "duplicate unique index", row: &dupKeyModel{ID: 2, Name: "alice"}},
		{name: "duplicate primary key", row: &dupKeyModel{ID: 1, Name: "bob"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := client.DB.Create(tt.row).Error
			if err == nil {
				t.Fatal("expected constraint error, got nil")
			}
			if !IsDuplicateKeyError(err) {
				t.Fatalf("IsDuplicateKeyError(%v) = false, want true", err)
			}
			if got := WrapErr(err); got != cerrors.EC_SQL_DUPLICATE_KEY {
				t.Fatalf("WrapErr(%v) = %v, want EC_SQL_DUPLICATE_KEY", err, got)
			}
		})
	}
}

func TestWrapErr(t *testing.T) {
	if got := WrapErr(nil); got != nil {
		t.Fatalf("WrapErr(nil) = %v, want nil", got)
	}
	if got := WrapErr(gorm.ErrRecordNotFound); got != cerrors.EC_SQL_NOT_FOUND {
		t.Fatalf("WrapErr(ErrRecordNotFound) = %v, want EC_SQL_NOT_FOUND", got)
	}
	other := errors.New("some failure")
	got := WrapErr(other)
	if got == nil || errors.Is(got, cerrors.EC_SQL_DUPLICATE_KEY) || errors.Is(got, cerrors.EC_SQL_NOT_FOUND) {
		t.Fatalf("WrapErr(other) = %v, want a generic wrapped error", got)
	}
}
