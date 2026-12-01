package redis

import (
	"errors"
	"strings"
	"testing"

	cerrors "github.com/xichan96/cortex/pkg/errors"
)

// TestNewClientConnectionFailure exercises the Ping failure path. A live Redis
// is deliberately not required: 127.0.0.1:1 is a closed privileged port, so
// the dial is refused immediately. The successful-connect path cannot be
// covered without a real server and is intentionally omitted.
func TestNewClientConnectionFailure(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		cfg  *Config
	}{
		{
			name: "with hooks",
			cfg:  &Config{Host: "127.0.0.1", Port: 1},
		},
		{
			name: "hooks disabled",
			cfg:  &Config{Host: "127.0.0.1", Port: 1, DisableLogHook: true, DisableErrorHook: true},
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			c, err := NewClient(tt.cfg)
			if err == nil {
				if c != nil {
					_ = c.Close()
				}
				t.Fatal("NewClient returned nil error for an unreachable server")
			}
			if c != nil {
				t.Fatalf("NewClient returned a client alongside error %v", err)
			}
			if !errors.Is(err, cerrors.EC_CONNECTION_FAILED) {
				t.Fatalf("error = %v, want EC_CONNECTION_FAILED", err)
			}
			if !strings.Contains(err.Error(), "ping redis 127.0.0.1:1") {
				t.Fatalf("error = %v, want it to name the ping target", err)
			}
		})
	}
}
