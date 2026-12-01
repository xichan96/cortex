package errors

import (
	"context"
	"fmt"

	stderrors "errors"
)

// Error agent engine error type.
//
// The fields are exported for source compatibility. Treat every value as
// immutable after construction, and in particular never assign to or mutate
// the package-level EC_* values: they are shared globals, and rewriting one
// silently changes the error codes observed by every caller in the process.
// New errors should be derived with NewError/NewRetryableError/Wrap.
type Error struct {
	Code         int
	Message      string
	Err          error
	Retryable    bool
	RetryAfterMs int
}

func (e *Error) Error() string {
	if e == nil {
		return "<nil>"
	}
	if e.Err != nil {
		return fmt.Sprintf("%d: %s (caused by: %v)", e.Code, e.Message, e.Err)
	}
	return fmt.Sprintf("%d: %s", e.Code, e.Message)
}

func (e *Error) Wrap(err error) *Error {
	return &Error{
		Code:         e.Code,
		Message:      e.Message,
		Err:          err,
		Retryable:    e.Retryable,
		RetryAfterMs: e.RetryAfterMs,
	}
}

// Unwrap returns the wrapped cause. It is nil-safe so that errors.Is can walk
// a typed-nil *Error without panicking.
func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// Is reports whether target carries the same error code.
//
// Matching is intentionally code-only: messages are human-facing and may be
// specialised at the wrap site (see agent/engine). Use errors.Is(err, EC_X) to
// classify an error without depending on its message text.
func (e *Error) Is(target error) bool {
	if e == nil {
		return false
	}
	t, ok := target.(*Error)
	if !ok || t == nil {
		return false
	}
	return e.Code == t.Code
}

// NewError creates an agent engine error
// Creates an agent engine error with error code and detailed information
// Parameters:
//   - code: error code
//   - message: error description
//   - err: original error (optional)
//
// Returns:
//   - agent engine error instance
func NewError(code int, message string) *Error {
	return &Error{
		Code:    code,
		Message: message,
	}
}

func NewRetryableError(code int, message string, retryAfterMs int) *Error {
	return &Error{
		Code:         code,
		Message:      message,
		Retryable:    true,
		RetryAfterMs: retryAfterMs,
	}
}

// WrapSQL wraps a database/driver error with EC_SQL_ERROR while preserving the
// original error as the cause.
func WrapSQL(err error) error {
	if err == nil {
		return nil
	}
	return EC_SQL_ERROR.Wrap(err)
}

// WrapWithSkip is kept for source compatibility with older callers.
//
// Deprecated: this package does not capture call stacks, so skip has no
// effect. The function always wraps err with EC_SQL_ERROR; use WrapSQL
// instead. Existing callers should migrate to WrapSQL once convenient.
func WrapWithSkip(skip int, err error) error {
	_ = skip // retained only for API compatibility; there is no stack to skip
	return WrapSQL(err)
}

func IsRetryable(err error) bool {
	if err == nil {
		return false
	}
	if stderrors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var e *Error
	if stderrors.As(err, &e) {
		return e.Retryable
	}
	return false
}
