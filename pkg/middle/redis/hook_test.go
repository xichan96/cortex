package redis

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	goredis "github.com/redis/go-redis/v9"
	cerrors "github.com/xichan96/cortex/pkg/errors"
)

func TestWrapRedisErr(t *testing.T) {
	t.Parallel()

	if err := WrapRedisErr(nil); err != nil {
		t.Fatalf("WrapRedisErr(nil) = %v, want nil", err)
	}

	if err := WrapRedisErr(goredis.Nil); !errors.Is(err, cerrors.EC_DATA_NOT_FOUND) {
		t.Fatalf("WrapRedisErr(redis.Nil) = %v, want EC_DATA_NOT_FOUND", err)
	}

	cause := errors.New("connection refused")
	err := WrapRedisErr(cause)
	if !errors.Is(err, cerrors.EC_INTERNAL_ERROR) {
		t.Fatalf("WrapRedisErr(cause) = %v, want EC_INTERNAL_ERROR", err)
	}
	if !errors.Is(err, cause) {
		t.Fatalf("WrapRedisErr(cause) lost the cause: %v", err)
	}
	var coded *cerrors.Error
	if !errors.As(err, &coded) || coded.Message != "redis error" {
		t.Fatalf("WrapRedisErr(cause) = %v, want message %q", err, "redis error")
	}
}

func TestRoundFloat(t *testing.T) {
	t.Parallel()

	tests := []struct {
		val       float64
		precision int
		want      float64
	}{
		{val: 0, precision: 3, want: 0},
		{val: 1.2344, precision: 3, want: 1.234},
		{val: 1.2346, precision: 3, want: 1.235},
		{val: 2.5, precision: 0, want: 3},
		{val: -2.5, precision: 0, want: -3},
		{val: 123.456, precision: 1, want: 123.5},
		{val: 1000, precision: 2, want: 1000},
	}
	for _, tt := range tests {
		if got := roundFloat(tt.val, tt.precision); got != tt.want {
			t.Errorf("roundFloat(%v, %d) = %v, want %v", tt.val, tt.precision, got, tt.want)
		}
	}
}

func TestNewLogHook(t *testing.T) {
	t.Parallel()

	t.Run("nil config gets defaults", func(t *testing.T) {
		t.Parallel()

		hook := NewLogHook(nil)
		lh, ok := hook.(*LoggerHook)
		if !ok {
			t.Fatalf("NewLogHook returned %T, want *LoggerHook", hook)
		}
		if lh.cfg.Level != defaultLogLevel || lh.cfg.MaxValSize != defaultMaxValSize {
			t.Fatalf("cfg = %+v, want defaults", lh.cfg)
		}
	})

	t.Run("zero fields get defaults", func(t *testing.T) {
		t.Parallel()

		cfg := &LogConfig{}
		hook := NewLogHook(cfg).(*LoggerHook)
		if hook.cfg != cfg {
			t.Fatal("NewLogHook did not keep the caller's config pointer")
		}
		if cfg.Level != defaultLogLevel || cfg.MaxValSize != defaultMaxValSize {
			t.Fatalf("cfg = %+v, want defaults filled in", cfg)
		}
	})

	t.Run("explicit values are preserved", func(t *testing.T) {
		t.Parallel()

		cfg := &LogConfig{Level: "debug", MaxValSize: 10}
		hook := NewLogHook(cfg).(*LoggerHook)
		if hook.cfg.Level != "debug" || hook.cfg.MaxValSize != 10 {
			t.Fatalf("cfg = %+v, want explicit values", hook.cfg)
		}
	})
}

func TestLoggerHookProcessHook(t *testing.T) {
	t.Parallel()

	nextErr := errors.New("next failed")

	tests := []struct {
		name    string
		cfg     *LogConfig
		args    []interface{}
		nextErr error
		cmdErr  error
	}{
		{name: "default level logs success", cfg: nil, args: []interface{}{"get", "key"}},
		{name: "next error is logged and returned", cfg: nil, args: []interface{}{"get", "key"}, nextErr: nextErr},
		{name: "command error is logged", cfg: nil, args: []interface{}{"get", "key"}, cmdErr: goredis.Nil},
		{name: "quiet level skips successful commands", cfg: &LogConfig{Level: "warn"}, args: []interface{}{"get", "key"}},
		{name: "quiet level still logs command errors", cfg: &LogConfig{Level: "warn"}, args: []interface{}{"get", "key"}, cmdErr: errors.New("boom")},
		{name: "debug level logs success", cfg: &LogConfig{Level: "debug"}, args: []interface{}{"get", "key"}},
		{name: "large byte value is truncated", cfg: &LogConfig{MaxValSize: 4}, args: []interface{}{"set", "key", []byte("0123456789")}},
		{name: "small byte value is printed", cfg: &LogConfig{MaxValSize: 4}, args: []interface{}{"set", "key", []byte("ok")}},
		{name: "large string value is truncated", cfg: &LogConfig{MaxValSize: 4}, args: []interface{}{"set", "key", "0123456789"}},
		{name: "non string arguments are printed", cfg: &LogConfig{MaxValSize: 4}, args: []interface{}{"expire", "key", 42}},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx := context.Background()
			cmd := goredis.NewCmd(ctx, tt.args...)
			if tt.cmdErr != nil {
				cmd.SetErr(tt.cmdErr)
			}

			called := false
			next := func(_ context.Context, got goredis.Cmder) error {
				called = true
				if got != cmd {
					t.Error("next received a different command")
				}
				return tt.nextErr
			}

			hook := NewLogHook(tt.cfg)
			err := hook.ProcessHook(next)(ctx, cmd)
			if err != tt.nextErr {
				t.Fatalf("ProcessHook returned %v, want %v", err, tt.nextErr)
			}
			if !called {
				t.Fatal("ProcessHook did not call next")
			}
		})
	}
}

func TestLoggerHookProcessPipelineHook(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	wantErr := errors.New("pipeline failed")
	cmds := []goredis.Cmder{goredis.NewCmd(ctx, "get", "a"), goredis.NewCmd(ctx, "get", "b")}

	called := false
	next := func(_ context.Context, got []goredis.Cmder) error {
		called = true
		if len(got) != len(cmds) {
			t.Errorf("len(cmds) = %d, want %d", len(got), len(cmds))
		}
		return wantErr
	}

	hook := NewLogHook(&LogConfig{Level: "debug"})
	if err := hook.ProcessPipelineHook(next)(ctx, cmds); err != wantErr {
		t.Fatalf("ProcessPipelineHook = %v, want %v", err, wantErr)
	}
	if !called {
		t.Fatal("ProcessPipelineHook did not call next")
	}
}

func TestLoggerHookDialHook(t *testing.T) {
	t.Parallel()

	wantErr := errors.New("dial failed")
	var gotNetwork, gotAddr string
	next := func(_ context.Context, network, addr string) (net.Conn, error) {
		gotNetwork, gotAddr = network, addr
		return nil, wantErr
	}

	conn, err := NewLogHook(nil).DialHook(next)(context.Background(), "tcp", "127.0.0.1:6379")
	if !errors.Is(err, wantErr) {
		t.Fatalf("DialHook error = %v, want %v", err, wantErr)
	}
	if conn != nil {
		t.Fatalf("conn = %v, want nil", conn)
	}
	if gotNetwork != "tcp" || gotAddr != "127.0.0.1:6379" {
		t.Fatalf("next called with %q/%q", gotNetwork, gotAddr)
	}
}

func TestErrorHook(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	hook := NewErrorHook()

	t.Run("process nil error stays nil", func(t *testing.T) {
		t.Parallel()

		cmd := goredis.NewCmd(ctx, "get", "key")
		err := hook.ProcessHook(func(context.Context, goredis.Cmder) error { return nil })(ctx, cmd)
		if err != nil {
			t.Fatalf("ProcessHook = %v, want nil", err)
		}
	})

	t.Run("process maps redis.Nil to data not found", func(t *testing.T) {
		t.Parallel()

		cmd := goredis.NewCmd(ctx, "get", "key")
		err := hook.ProcessHook(func(context.Context, goredis.Cmder) error { return goredis.Nil })(ctx, cmd)
		if !errors.Is(err, cerrors.EC_DATA_NOT_FOUND) {
			t.Fatalf("ProcessHook = %v, want EC_DATA_NOT_FOUND", err)
		}
	})

	t.Run("process maps other errors to internal error", func(t *testing.T) {
		t.Parallel()

		cause := errors.New("boom")
		cmd := goredis.NewCmd(ctx, "get", "key")
		err := hook.ProcessHook(func(context.Context, goredis.Cmder) error { return cause })(ctx, cmd)
		if !errors.Is(err, cerrors.EC_INTERNAL_ERROR) || !errors.Is(err, cause) {
			t.Fatalf("ProcessHook = %v, want internal error wrapping the cause", err)
		}
	})

	t.Run("pipeline maps redis.Nil", func(t *testing.T) {
		t.Parallel()

		cmds := []goredis.Cmder{goredis.NewCmd(ctx, "get", "key")}
		err := hook.ProcessPipelineHook(func(context.Context, []goredis.Cmder) error { return goredis.Nil })(ctx, cmds)
		if !errors.Is(err, cerrors.EC_DATA_NOT_FOUND) {
			t.Fatalf("ProcessPipelineHook = %v, want EC_DATA_NOT_FOUND", err)
		}
	})

	t.Run("pipeline passes nil through", func(t *testing.T) {
		t.Parallel()

		cmds := []goredis.Cmder{goredis.NewCmd(ctx, "get", "key")}
		err := hook.ProcessPipelineHook(func(context.Context, []goredis.Cmder) error { return nil })(ctx, cmds)
		if err != nil {
			t.Fatalf("ProcessPipelineHook = %v, want nil", err)
		}
	})

	t.Run("dial passes through", func(t *testing.T) {
		t.Parallel()

		wantErr := errors.New("dial failed")
		_, err := hook.DialHook(func(context.Context, string, string) (net.Conn, error) {
			return nil, wantErr
		})(ctx, "tcp", "addr")
		if !errors.Is(err, wantErr) {
			t.Fatalf("DialHook = %v, want %v", err, wantErr)
		}
	})
}

// Guard against accidental sleeps in the hook path.
func TestLoggerHookDoesNotBlock(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	cmd := goredis.NewCmd(ctx, "get", "key")
	start := time.Now()
	_ = NewLogHook(nil).ProcessHook(func(context.Context, goredis.Cmder) error { return nil })(ctx, cmd)
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("ProcessHook took %s", elapsed)
	}
}
