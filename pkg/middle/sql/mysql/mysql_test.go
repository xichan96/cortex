package mysql

import (
	"errors"
	"fmt"
	"testing"
	"time"

	drivermysql "github.com/go-sql-driver/mysql"
	gmysql "gorm.io/driver/mysql"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	cerrors "github.com/xichan96/cortex/pkg/errors"
)

func TestWrapErrNil(t *testing.T) {
	t.Parallel()

	if got := WrapErr(nil); got != nil {
		t.Fatalf("WrapErr(nil) = %v, want nil", got)
	}
}

func TestWrapErrMapping(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		err      error
		wantCode *cerrors.Error
	}{
		{"not found", gorm.ErrRecordNotFound, cerrors.EC_SQL_NOT_FOUND},
		{"wrapped not found", fmt.Errorf("query: %w", gorm.ErrRecordNotFound), cerrors.EC_SQL_NOT_FOUND},
		{"duplicate", &drivermysql.MySQLError{Number: 1062}, cerrors.EC_SQL_DUPLICATE_KEY},
		{"generic", errors.New("connection reset"), cerrors.EC_SQL_ERROR},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := WrapErr(tc.err)
			if got == nil {
				t.Fatal("WrapErr returned nil")
			}
			if !errors.Is(got, tc.wantCode) {
				t.Fatalf("WrapErr(%v) = %v, want code %d", tc.err, got, tc.wantCode.Code)
			}
			if tc.wantCode == cerrors.EC_SQL_ERROR && !errors.Is(got, tc.err) {
				t.Fatalf("generic error lost its cause: %v", got)
			}
		})
	}
}

func TestIsDuplicateKeyError(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"duplicate key", &drivermysql.MySQLError{Number: 1062}, true},
		{"other mysql error", &drivermysql.MySQLError{Number: 1064}, false},
		{"plain error", errors.New("1062"), false},
		{"wrapped duplicate", fmt.Errorf("insert: %w", &drivermysql.MySQLError{Number: 1062}), false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsDuplicateKeyError(tc.err); got != tc.want {
				t.Fatalf("IsDuplicateKeyError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestIsNoFoundError(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"record not found", gorm.ErrRecordNotFound, true},
		{"wrapped record not found", fmt.Errorf("get: %w", gorm.ErrRecordNotFound), true},
		{"other", errors.New("boom"), false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsNoFoundError(tc.err); got != tc.want {
				t.Fatalf("IsNoFoundError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestWrapErrCallback(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		err      error
		wantNil  bool
		wantCode *cerrors.Error
	}{
		{"success", nil, true, nil},
		{"not found", gorm.ErrRecordNotFound, false, cerrors.EC_SQL_NOT_FOUND},
		{"duplicate", &drivermysql.MySQLError{Number: 1062}, false, cerrors.EC_SQL_DUPLICATE_KEY},
		{"generic", errors.New("boom"), false, cerrors.EC_SQL_ERROR},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db := &gorm.DB{Error: tc.err}
			wrapErrCallback(db)
			if tc.wantNil {
				if db.Error != nil {
					t.Fatalf("success error mutated to %v", db.Error)
				}
				return
			}
			if !errors.Is(db.Error, tc.wantCode) {
				t.Fatalf("db.Error = %v, want code %d", db.Error, tc.wantCode.Code)
			}
		})
	}
}

func TestOperatorErr(t *testing.T) {
	t.Parallel()

	rows, err := OperatorErr(&gorm.DB{RowsAffected: 3})
	if rows != 3 || err != nil {
		t.Fatalf("OperatorErr success = (%d, %v), want (3, nil)", rows, err)
	}

	rows, err = OperatorErr(&gorm.DB{RowsAffected: 0, Error: gorm.ErrRecordNotFound})
	if rows != 0 || !errors.Is(err, cerrors.EC_SQL_NOT_FOUND) {
		t.Fatalf("OperatorErr not-found = (%d, %v)", rows, err)
	}
}

// newOfflineDB builds a gorm DB without dialing a server: gorm's automatic
// ping and the driver's version query are both disabled.
func newOfflineDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(
		gmysql.New(gmysql.Config{
			DSN:                       "user:pass@tcp(127.0.0.1:1)/db?parseTime=true",
			SkipInitializeWithVersion: true,
		}),
		&gorm.Config{
			DisableAutomaticPing: true,
			Logger:               gormlogger.Default.LogMode(gormlogger.Silent),
		},
	)
	if err != nil {
		t.Fatalf("offline gorm.Open: %v", err)
	}
	return db
}

func TestDSN(t *testing.T) {
	t.Parallel()

	got := dsn("user", "pass", "db.example", 3306, "app")
	want := "user:pass@(db.example:3306)/app?charset=utf8mb4&parseTime=True&loc=Local&maxAllowedPacket=102400000"
	if got != want {
		t.Fatalf("dsn() = %q, want %q", got, want)
	}
}

func TestConnectionPool(t *testing.T) {
	t.Parallel()

	open, idle, idleTime := connectionPool(&Config{})
	if open != defaultMaxOpenConn || idle != defaultMaxIdleConn || idleTime != defaultMaxIdleTime {
		t.Fatalf("defaults = %d/%d/%v", open, idle, idleTime)
	}

	open, idle, idleTime = connectionPool(&Config{
		MaxOpenConn:    25,
		MaxIdleConn:    7,
		MaxIdleTimeSec: 90,
	})
	if open != 25 || idle != 7 || idleTime != 90*time.Second {
		t.Fatalf("overrides = %d/%d/%v", open, idle, idleTime)
	}
}

func TestRegisterCallbacks(t *testing.T) {
	t.Parallel()

	db := newOfflineDB(t)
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

func TestNewClientReportsConnectionError(t *testing.T) {
	t.Parallel()

	// Port 1 is closed on test machines, so the driver's initial version query
	// fails fast. This exercises the gorm.Open error branch without a database.
	client, err := NewClient(&Config{
		Host:     "127.0.0.1",
		Port:     1,
		User:     "user",
		Password: "pass",
		Database: "db",
	})
	if err == nil {
		t.Fatal("NewClient should fail when the server is unreachable")
	}
	if client != nil {
		t.Fatalf("NewClient returned a client alongside an error: %+v", client)
	}
}
