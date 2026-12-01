package providers

import (
	"fmt"
	"testing"

	"gorm.io/gorm"

	cerrors "github.com/xichan96/cortex/pkg/errors"
)

func TestIsRecordNotFound(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil", err: nil, want: false},
		{name: "gorm sentinel", err: gorm.ErrRecordNotFound, want: true},
		{name: "wrapped gorm sentinel", err: fmt.Errorf("first: %w", gorm.ErrRecordNotFound), want: true},
		{name: "error hook mapping", err: cerrors.EC_SQL_NOT_FOUND, want: true},
		{name: "wrapped error hook mapping", err: fmt.Errorf("first: %w", cerrors.EC_SQL_NOT_FOUND), want: true},
		{name: "other coded error", err: cerrors.EC_SQL_ERROR, want: false},
		{name: "plain error", err: fmt.Errorf("boom"), want: false},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := isRecordNotFound(tt.err); got != tt.want {
				t.Fatalf("isRecordNotFound(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}
