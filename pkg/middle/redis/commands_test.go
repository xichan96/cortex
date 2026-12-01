package redis

import (
	"context"
	"errors"
	"testing"
	"time"

	goredis "github.com/redis/go-redis/v9"
	cerrors "github.com/xichan96/cortex/pkg/errors"
)

// newUnreachableClient builds a client pointed at a closed localhost port.
// It exercises error mapping without touching a real Redis server. Successful
// command execution paths (GET/SET/SCAN replies) require a live Redis and are
// intentionally left uncovered.
func newUnreachableClient(t *testing.T) *Client {
	t.Helper()

	rdb := goredis.NewClient(&goredis.Options{
		Addr:         "127.0.0.1:1",
		DialTimeout:  50 * time.Millisecond,
		ReadTimeout:  50 * time.Millisecond,
		WriteTimeout: 50 * time.Millisecond,
		MaxRetries:   -1,
	})
	t.Cleanup(func() { _ = rdb.Close() })
	return &Client{Client: rdb}
}

func TestScanKeysConnectionError(t *testing.T) {
	t.Parallel()

	keys, err := newUnreachableClient(t).ScanKeys(context.Background(), "*")
	if err == nil {
		t.Fatalf("ScanKeys = %v, nil; want a connection error", keys)
	}
	if keys != nil {
		t.Fatalf("keys = %v, want nil on error", keys)
	}
	if !errors.Is(err, cerrors.EC_INTERNAL_ERROR) {
		t.Fatalf("ScanKeys error = %v, want EC_INTERNAL_ERROR", err)
	}
}

func TestGetObjectConnectionError(t *testing.T) {
	t.Parallel()

	var obj map[string]string
	err := newUnreachableClient(t).GetObject(context.Background(), "key", &obj)
	if err == nil {
		t.Fatal("GetObject returned nil error for an unreachable server")
	}
	if !errors.Is(err, cerrors.EC_INTERNAL_ERROR) {
		t.Fatalf("GetObject error = %v, want EC_INTERNAL_ERROR", err)
	}
}

func TestSetObjectExMarshalError(t *testing.T) {
	t.Parallel()

	// Channels cannot be marshalled; this fails before any network I/O.
	err := newUnreachableClient(t).SetObjectEx(context.Background(), "key", make(chan int), time.Minute)
	if !errors.Is(err, cerrors.EC_DATA_FORMAT_INVALID) {
		t.Fatalf("SetObjectEx error = %v, want EC_DATA_FORMAT_INVALID", err)
	}
	var coded *cerrors.Error
	if !errors.As(err, &coded) || coded.Message != "redis marshal error" {
		t.Fatalf("SetObjectEx error = %v, want message %q", err, "redis marshal error")
	}
}

func TestSetObjectExConnectionError(t *testing.T) {
	t.Parallel()

	err := newUnreachableClient(t).SetObjectEx(context.Background(), "key", map[string]string{"a": "b"}, time.Minute)
	if err == nil {
		t.Fatal("SetObjectEx returned nil error for an unreachable server")
	}
	if !errors.Is(err, cerrors.EC_INTERNAL_ERROR) {
		t.Fatalf("SetObjectEx error = %v, want EC_INTERNAL_ERROR", err)
	}
}
