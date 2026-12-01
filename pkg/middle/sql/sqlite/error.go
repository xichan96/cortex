package sqlite

import (
	"errors"
	"strings"

	"github.com/glebarez/go-sqlite"
)

// SQLite extended result codes for constraint violations. They are declared
// locally so this package does not have to import the platform-specific
// modernc.org/sqlite/lib package; the values are stable SQLite ABI constants.
const (
	// sqliteConstraintPrimaryKey is SQLITE_CONSTRAINT | (6<<8).
	sqliteConstraintPrimaryKey = 1555
	// sqliteConstraintUnique is SQLITE_CONSTRAINT | (8<<8).
	sqliteConstraintUnique = 2067
	// sqliteConstraintRowID is SQLITE_CONSTRAINT | (10<<8).
	sqliteConstraintRowID = 2579
)

// IsDuplicateKeyError reports whether err is a SQLite unique/primary-key
// constraint violation. The pure-Go driver (glebarez/go-sqlite) returns
// *sqlite.Error; the message fallback covers errors that lost their concrete
// type through wrapping.
func IsDuplicateKeyError(err error) bool {
	if err == nil {
		return false
	}

	var sqliteErr *sqlite.Error
	if errors.As(err, &sqliteErr) {
		switch sqliteErr.Code() {
		case sqliteConstraintPrimaryKey, sqliteConstraintUnique, sqliteConstraintRowID:
			return true
		}
	}

	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unique constraint failed") ||
		strings.Contains(msg, "primary key constraint failed")
}
