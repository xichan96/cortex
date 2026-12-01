package providers

import (
	stderrors "errors"

	"gorm.io/gorm"

	cerrors "github.com/xichan96/cortex/pkg/errors"
)

// isRecordNotFound reports whether err means "no rows" for a GORM query.
//
// SQL clients built with the default error hook replace gorm.ErrRecordNotFound
// with cerrors.EC_SQL_NOT_FOUND, so comparing against gorm.ErrRecordNotFound
// alone makes optional lookups (for example the chat summary) look like real
// failures.
func isRecordNotFound(err error) bool {
	return stderrors.Is(err, gorm.ErrRecordNotFound) || stderrors.Is(err, cerrors.EC_SQL_NOT_FOUND)
}
