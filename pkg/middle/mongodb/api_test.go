package mongodb

import (
	"errors"
	"fmt"
	"testing"

	"github.com/qiniu/qmgo"
	cerrors "github.com/xichan96/cortex/pkg/errors"
)

func TestIsNoFoundError(t *testing.T) {
	t.Parallel()

	if IsNoFoundError(nil) {
		t.Fatal("IsNoFoundError(nil) = true, want false")
	}
	if !IsNoFoundError(qmgo.ErrNoSuchDocuments) {
		t.Fatal("IsNoFoundError(qmgo.ErrNoSuchDocuments) = false, want true")
	}
	if !IsNoFoundError(fmt.Errorf("find: %w", qmgo.ErrNoSuchDocuments)) {
		t.Fatal("IsNoFoundError(wrapped) = false, want true")
	}
	if IsNoFoundError(errors.New("boom")) {
		t.Fatal("IsNoFoundError(other) = true, want false")
	}
}

func TestWrapErr(t *testing.T) {
	t.Parallel()

	if err := WrapErr(nil); err != nil {
		t.Fatalf("WrapErr(nil) = %v, want nil", err)
	}

	t.Run("not found maps to data not found", func(t *testing.T) {
		t.Parallel()

		err := WrapErr(qmgo.ErrNoSuchDocuments)
		if !errors.Is(err, cerrors.EC_DATA_NOT_FOUND) {
			t.Fatalf("WrapErr(ErrNoSuchDocuments) = %v, want EC_DATA_NOT_FOUND", err)
		}
	})

	t.Run("wrapped not found maps to data not found", func(t *testing.T) {
		t.Parallel()

		err := WrapErr(fmt.Errorf("FindOne: %w", qmgo.ErrNoSuchDocuments))
		if !errors.Is(err, cerrors.EC_DATA_NOT_FOUND) {
			t.Fatalf("WrapErr(wrapped ErrNoSuchDocuments) = %v, want EC_DATA_NOT_FOUND", err)
		}
	})

	t.Run("other errors map to internal error and keep the cause", func(t *testing.T) {
		t.Parallel()

		cause := errors.New("connection reset")
		err := WrapErr(cause)
		if !errors.Is(err, cerrors.EC_INTERNAL_ERROR) {
			t.Fatalf("WrapErr(cause) = %v, want EC_INTERNAL_ERROR", err)
		}
		if !errors.Is(err, cause) {
			t.Fatalf("WrapErr(cause) lost the cause: %v", err)
		}
		var coded *cerrors.Error
		if !errors.As(err, &coded) {
			t.Fatalf("WrapErr(cause) = %T, want *errors.Error", err)
		}
		if coded.Message != "mongodb error" {
			t.Fatalf("message = %q, want %q", coded.Message, "mongodb error")
		}
	})
}
