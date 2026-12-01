package errors

import (
	"context"
	"fmt"
	"testing"

	stderrors "errors"
)

func TestErrorString(t *testing.T) {
	cause := stderrors.New("disk full")
	cases := []struct {
		name string
		err  *Error
		want string
	}{
		{"without cause", NewError(1001, "agent is already running"), "1001: agent is already running"},
		{"with cause", EC_TOOL_EXECUTION_FAILED.Wrap(cause), "2001: tool execution failed (caused by: disk full)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.err.Error(); got != tc.want {
				t.Fatalf("Error() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestIs(t *testing.T) {
	cause := stderrors.New("boom")
	var typedNil *Error

	cases := []struct {
		name   string
		err    error
		target error
		want   bool
	}{
		{"same code", EC_TOOL_INPUT_ERROR.Wrap(cause), EC_TOOL_INPUT_ERROR, true},
		{"same code different message", NewError(EC_TOOL_INPUT_ERROR.Code, "other"), EC_TOOL_INPUT_ERROR, true},
		{"different code", EC_TOOL_INPUT_ERROR.Wrap(cause), EC_PARAMETER_INVALID, false},
		{"wrapped chain", fmt.Errorf("outer: %w", EC_PARAMETER_MISSING.Wrap(cause)), EC_PARAMETER_MISSING, true},
		{"plain error", stderrors.New("plain"), EC_TOOL_INPUT_ERROR, false},
		{"non-Error target", EC_TOOL_INPUT_ERROR, stderrors.New("x"), false},
		{"nil receiver", (*Error)(nil), EC_TOOL_INPUT_ERROR, false},
		{"nil target", EC_TOOL_INPUT_ERROR, nil, false},
		{"typed nil target", EC_TOOL_INPUT_ERROR, typedNil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := stderrors.Is(tc.err, tc.target); got != tc.want {
				t.Fatalf("errors.Is(%v, %v) = %v, want %v", tc.err, tc.target, got, tc.want)
			}
		})
	}
}

func TestAs(t *testing.T) {
	cause := stderrors.New("boom")
	wrapped := fmt.Errorf("outer: %w", EC_PARAMETER_MISSING.Wrap(cause))

	var target *Error
	if !stderrors.As(wrapped, &target) {
		t.Fatal("errors.As did not find *Error in wrapped chain")
	}
	if target.Code != EC_PARAMETER_MISSING.Code {
		t.Fatalf("target.Code = %d, want %d", target.Code, EC_PARAMETER_MISSING.Code)
	}
	if target.Message != EC_PARAMETER_MISSING.Message {
		t.Fatalf("target.Message = %q, want %q", target.Message, EC_PARAMETER_MISSING.Message)
	}
}

func TestUnwrap(t *testing.T) {
	cause := stderrors.New("boom")
	if got := EC_TOOL_EXECUTION_FAILED.Wrap(cause).Unwrap(); got != cause {
		t.Fatalf("Unwrap() = %v, want %v", got, cause)
	}
	if got := NewError(1001, "no cause").Unwrap(); got != nil {
		t.Fatalf("Unwrap() = %v, want nil", got)
	}
}

func TestWrapPreservesMetadata(t *testing.T) {
	base := NewRetryableError(5003, "operation timeout", 2000)
	got := base.Wrap(stderrors.New("boom"))
	if got == base {
		t.Fatal("Wrap returned the receiver, want a new error")
	}
	if got.Code != base.Code || got.Message != base.Message || got.Retryable != base.Retryable || got.RetryAfterMs != base.RetryAfterMs {
		t.Fatalf("Wrap lost metadata: got %+v, want fields of %+v", got, base)
	}
	if got.Unwrap() == nil {
		t.Fatal("Wrap did not attach the cause")
	}
}

func TestIsRetryable(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"deadline exceeded", context.DeadlineExceeded, true},
		{"wrapped deadline", fmt.Errorf("outer: %w", context.DeadlineExceeded), true},
		{"retryable code", EC_TIMEOUT, true},
		{"non-retryable code", EC_PARAMETER_INVALID, false},
		{"plain error", stderrors.New("plain"), false},
		{"wrapped retryable", fmt.Errorf("outer: %w", EC_CONNECTION_FAILED.Wrap(stderrors.New("boom"))), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsRetryable(tc.err); got != tc.want {
				t.Fatalf("IsRetryable(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestWrapSQL(t *testing.T) {
	cause := stderrors.New("database is locked")
	got := WrapSQL(cause)
	if got == nil {
		t.Fatal("WrapSQL(nil)/error returned nil")
	}
	var ec *Error
	if !stderrors.As(got, &ec) {
		t.Fatalf("WrapSQL returned %T, want *Error", got)
	}
	if ec.Code != EC_SQL_ERROR.Code {
		t.Fatalf("code = %d, want %d", ec.Code, EC_SQL_ERROR.Code)
	}
	if !stderrors.Is(got, EC_SQL_ERROR) {
		t.Fatal("errors.Is(err, EC_SQL_ERROR) = false")
	}
	if ec.Unwrap() != cause {
		t.Fatal("WrapSQL did not preserve the cause")
	}
	if WrapSQL(nil) != nil {
		t.Fatal("WrapSQL(nil) != nil")
	}
}

// TestWrapWithSkipDeprecated documents the compatibility contract: the skip
// argument is ignored (this package captures no call stacks) and the result is
// identical to WrapSQL.
func TestWrapWithSkipDeprecated(t *testing.T) {
	cause := stderrors.New("database is locked")
	for _, skip := range []int{-1, 0, 4, 100} {
		got := WrapWithSkip(skip, cause)
		var ec *Error
		if !stderrors.As(got, &ec) {
			t.Fatalf("skip=%d: WrapWithSkip returned %T, want *Error", skip, got)
		}
		if ec.Code != EC_SQL_ERROR.Code {
			t.Fatalf("skip=%d: code = %d, want %d", skip, ec.Code, EC_SQL_ERROR.Code)
		}
		if ec.Unwrap() != cause {
			t.Fatalf("skip=%d: cause not preserved", skip)
		}
	}
	if WrapWithSkip(4, nil) != nil {
		t.Fatal("WrapWithSkip(_, nil) != nil")
	}
}
