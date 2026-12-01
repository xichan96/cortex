package utils

import (
	"context"
	stderrors "errors"
	"sync"
	"testing"
	"time"

	"github.com/xichan96/cortex/pkg/errors"
)

func TestTokenBucketCapacity(t *testing.T) {
	t.Parallel()

	const capacity = 3
	limiter := NewTokenBucket(capacity, 0)
	ctx := context.Background()

	for i := 0; i < capacity; i++ {
		if err := limiter.Allow(ctx); err != nil {
			t.Fatalf("Allow() #%d error = %v, want nil", i+1, err)
		}
	}
	for i := 0; i < 2; i++ {
		if err := limiter.Allow(ctx); !stderrors.Is(err, errors.ErrRateLimitExceeded) {
			t.Fatalf("Allow() over capacity error = %v, want ErrRateLimitExceeded", err)
		}
	}

	stats := limiter.Stats()
	if stats.Allowed != capacity || stats.Rejected != 2 {
		t.Fatalf("Stats() = %+v, want Allowed=%d Rejected=2", stats, capacity)
	}
	if got, want := stats.HitRate, float64(capacity)/(capacity+2); got != want {
		t.Fatalf("HitRate = %v, want %v", got, want)
	}
}

func TestTokenBucketAllowCanceledContext(t *testing.T) {
	t.Parallel()

	limiter := NewTokenBucket(1, 0)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if err := limiter.Allow(ctx); !stderrors.Is(err, context.Canceled) {
		t.Fatalf("Allow(canceled) error = %v, want context.Canceled", err)
	}
	if stats := limiter.Stats(); stats.Allowed != 0 || stats.Rejected != 0 {
		t.Fatalf("canceled Allow() changed stats: %+v", stats)
	}
}

func TestTokenBucketRefill(t *testing.T) {
	t.Parallel()

	tb := NewTokenBucket(100, 1000).(*rateLimitTokenBucket)
	ctx := context.Background()
	for tb.tokens.Load() > 0 {
		if err := tb.Allow(ctx); err != nil {
			t.Fatalf("Allow() while draining error = %v", err)
		}
	}
	if tb.tokens.Load() != 0 {
		t.Fatalf("tokens after drain = %d, want 0", tb.tokens.Load())
	}

	// Pretend 100ms passed: 1000 tokens/s * 0.1s = 100 tokens, clamped to
	// capacity. Driving refill directly keeps the test deterministic.
	tb.lastRefill.Store(time.Now().Add(-100 * time.Millisecond).UnixNano())
	tb.refill()
	if got := tb.tokens.Load(); got != tb.capacity {
		t.Fatalf("tokens after refill = %d, want capacity %d", got, tb.capacity)
	}
}

func TestTokenBucketRefillPartial(t *testing.T) {
	t.Parallel()

	tb := NewTokenBucket(100, 10).(*rateLimitTokenBucket)
	tb.tokens.Store(0)
	tb.lastRefill.Store(time.Now().Add(-250 * time.Millisecond).UnixNano())

	tb.refill()

	// 10 tokens/s over 0.25s ≈ 2 tokens; allow a small scheduling slop.
	got := tb.tokens.Load()
	if got < 2 || got > 3 {
		t.Fatalf("tokens after partial refill = %d, want 2..3", got)
	}
}

func TestTokenBucketRefillNeverExceedsCapacity(t *testing.T) {
	t.Parallel()

	tb := NewTokenBucket(5, 1_000_000).(*rateLimitTokenBucket)
	tb.lastRefill.Store(time.Now().Add(-time.Hour).UnixNano())

	tb.refill()
	if got := tb.tokens.Load(); got != 5 {
		t.Fatalf("tokens = %d, want capacity 5", got)
	}
}

func TestTokenBucketRefillIgnoresNonPositiveElapsed(t *testing.T) {
	t.Parallel()

	tb := NewTokenBucket(5, 1000).(*rateLimitTokenBucket)
	tb.tokens.Store(1)
	tb.lastRefill.Store(time.Now().Add(time.Hour).UnixNano())

	tb.refill()
	if got := tb.tokens.Load(); got != 1 {
		t.Fatalf("tokens = %d, want unchanged 1", got)
	}
}

func TestTokenBucketWait(t *testing.T) {
	t.Parallel()

	limiter := NewTokenBucket(1, 1000) // one token, refilled every ~1ms
	ctx := context.Background()

	if err := limiter.Allow(ctx); err != nil {
		t.Fatalf("initial Allow() error = %v", err)
	}

	waitCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := limiter.Wait(waitCtx); err != nil {
		t.Fatalf("Wait() error = %v, want nil after refill", err)
	}

	stats := limiter.Stats()
	if stats.Allowed != 2 {
		t.Fatalf("Allowed = %d, want 2", stats.Allowed)
	}
	if stats.WaitTime <= 0 {
		t.Fatalf("WaitTime = %v, want positive", stats.WaitTime)
	}
}

func TestTokenBucketWaitHonorsContext(t *testing.T) {
	t.Parallel()

	limiter := NewTokenBucket(1, 0) // never refills
	ctx := context.Background()
	if err := limiter.Allow(ctx); err != nil {
		t.Fatalf("initial Allow() error = %v", err)
	}

	waitCtx, cancel := context.WithTimeout(ctx, 30*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := limiter.Wait(waitCtx)
	if !stderrors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Wait() error = %v, want context.DeadlineExceeded", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("Wait() returned after %v, want promptly after deadline", elapsed)
	}
}

func TestTokenBucketStatsZero(t *testing.T) {
	t.Parallel()

	stats := NewTokenBucket(2, 1).Stats()
	if stats != (RateLimitStats{}) {
		t.Fatalf("Stats() = %+v, want zero value", stats)
	}
}

func TestTokenBucketConcurrentCapacity(t *testing.T) {
	t.Parallel()

	const (
		capacity = 50
		callers  = 200
	)
	limiter := NewTokenBucket(capacity, 0)
	ctx := context.Background()

	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = limiter.Allow(ctx)
		}()
	}
	wg.Wait()

	stats := limiter.Stats()
	if stats.Allowed != capacity {
		t.Fatalf("Allowed = %d, want exactly %d", stats.Allowed, capacity)
	}
	if stats.Rejected != callers-capacity {
		t.Fatalf("Rejected = %d, want %d", stats.Rejected, callers-capacity)
	}
}

func TestTokenBucketConcurrentRefill(t *testing.T) {
	t.Parallel()

	const capacity = 500
	tb := NewTokenBucket(capacity, 100_000).(*rateLimitTokenBucket)
	ctx := context.Background()

	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				_ = tb.Allow(ctx)
				_ = tb.Stats()
			}
		}()
	}
	wg.Wait()

	if got := tb.tokens.Load(); got < 0 || got > capacity {
		t.Fatalf("tokens = %d, want within [0,%d]", got, capacity)
	}
	stats := tb.Stats()
	if stats.Allowed+stats.Rejected != 3200 {
		t.Fatalf("Allowed+Rejected = %d, want 3200", stats.Allowed+stats.Rejected)
	}
	if stats.HitRate < 0 || stats.HitRate > 1 {
		t.Fatalf("HitRate = %v, want [0,1]", stats.HitRate)
	}
}
