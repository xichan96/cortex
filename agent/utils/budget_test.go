package utils

import (
	"context"
	"sync"
	"testing"
)

func TestNewBudgetDefaults(t *testing.T) {
	t.Parallel()

	b := NewBudget(nil)
	state := b.GetState("never-seen")

	want := BudgetState{MaxTokens: 100000, MaxCalls: 50, MaxTimeMs: 300000}
	if state != want {
		t.Fatalf("GetState() = %+v, want %+v", state, want)
	}

	res, err := b.Check(context.Background(), BudgetRequest{SessionID: "never-seen"})
	if err != nil {
		t.Fatalf("Check() error = %v", err)
	}
	if !res.Allowed {
		t.Fatalf("Check() = %+v, want allowed", res)
	}
	if res.Remain != (Cost{Tokens: 100000, Calls: 50, TimeMs: 300000}) {
		t.Fatalf("Remain = %+v, want full budget", res.Remain)
	}
}

func TestBudgetDisabled(t *testing.T) {
	t.Parallel()

	b := NewBudget(&BudgetConfig{Enabled: false})
	ctx := context.Background()

	if err := b.Consume(ctx, "s", Cost{Tokens: 10_000_000, Calls: 10_000, TimeMs: 10_000_000}); err != nil {
		t.Fatalf("Consume() error = %v", err)
	}
	b.RecordToolCall(ctx, "s")
	b.RecordTokens(ctx, "s", 5)

	if state := b.GetState("s"); state.UsedTokens != 0 || state.UsedCalls != 0 || state.UsedTimeMs != 0 {
		t.Fatalf("disabled budget recorded usage: %+v", state)
	}
	if !b.CanExecute("s") {
		t.Fatal("CanExecute() = false, want true while disabled")
	}
	res, err := b.Check(ctx, BudgetRequest{SessionID: "s", Estimated: Cost{Tokens: 1 << 30}})
	if err != nil || !res.Allowed {
		t.Fatalf("Check() = (%+v, %v), want allowed", res, err)
	}
}

func TestBudgetCheck(t *testing.T) {
	t.Parallel()

	cfg := &BudgetConfig{Enabled: true, MaxTokens: 100, MaxToolCalls: 5, MaxTimeMs: 1000}

	tests := []struct {
		name       string
		used       Cost
		estimated  Cost
		wantAllow  bool
		wantReason string
		wantRemain Cost
	}{
		{
			name:       "fresh session has full budget",
			wantAllow:  true,
			wantRemain: Cost{Tokens: 100, Calls: 5, TimeMs: 1000},
		},
		{
			name:       "exact token boundary remains allowed",
			used:       Cost{Tokens: 90},
			estimated:  Cost{Tokens: 10},
			wantAllow:  true,
			wantRemain: Cost{Calls: 5, TimeMs: 1000},
		},
		{
			name:       "over token budget denied",
			used:       Cost{Tokens: 91},
			estimated:  Cost{Tokens: 10},
			wantReason: "exceeded token budget",
			wantRemain: Cost{Tokens: -1},
		},
		{
			name:       "exact call boundary remains allowed",
			used:       Cost{Calls: 4},
			estimated:  Cost{Calls: 1},
			wantAllow:  true,
			wantRemain: Cost{Tokens: 100, TimeMs: 1000},
		},
		{
			name:       "over call budget denied",
			used:       Cost{Calls: 5},
			estimated:  Cost{Calls: 1},
			wantReason: "exceeded tool call budget",
			wantRemain: Cost{Calls: -1},
		},
		{
			name:       "exact time boundary remains allowed",
			used:       Cost{TimeMs: 900},
			estimated:  Cost{TimeMs: 100},
			wantAllow:  true,
			wantRemain: Cost{Tokens: 100, Calls: 5},
		},
		{
			name:       "over time budget denied",
			used:       Cost{TimeMs: 901},
			estimated:  Cost{TimeMs: 100},
			wantReason: "exceeded time budget",
			wantRemain: Cost{TimeMs: -1},
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx := context.Background()
			b := NewBudget(cfg)
			if tt.used != (Cost{}) {
				if err := b.Consume(ctx, "s", tt.used); err != nil {
					t.Fatalf("Consume() error = %v", err)
				}
			}

			res, err := b.Check(ctx, BudgetRequest{SessionID: "s", Estimated: tt.estimated})
			if err != nil {
				t.Fatalf("Check() error = %v", err)
			}
			if res.Allowed != tt.wantAllow {
				t.Fatalf("Allowed = %v, want %v (res %+v)", res.Allowed, tt.wantAllow, res)
			}
			if res.Reason != tt.wantReason {
				t.Fatalf("Reason = %q, want %q", res.Reason, tt.wantReason)
			}
			if res.Remain != tt.wantRemain {
				t.Fatalf("Remain = %+v, want %+v", res.Remain, tt.wantRemain)
			}
		})
	}
}

func TestBudgetCheckUnlimitedDimensions(t *testing.T) {
	t.Parallel()

	// Zero max values mean "unlimited" for that dimension; the corresponding
	// remainder stays zero and never blocks.
	b := NewBudget(&BudgetConfig{Enabled: true})
	ctx := context.Background()
	if err := b.Consume(ctx, "s", Cost{Tokens: 10_000, Calls: 10_000, TimeMs: 10_000}); err != nil {
		t.Fatalf("Consume() error = %v", err)
	}

	res, err := b.Check(ctx, BudgetRequest{SessionID: "s", Estimated: Cost{Tokens: 1 << 40}})
	if err != nil {
		t.Fatalf("Check() error = %v", err)
	}
	if !res.Allowed {
		t.Fatalf("Check() = %+v, want allowed with unlimited config", res)
	}
	if res.Remain != (Cost{}) {
		t.Fatalf("Remain = %+v, want zero for unlimited dimensions", res.Remain)
	}
}

func TestBudgetCheckDoesNotConsume(t *testing.T) {
	t.Parallel()

	b := NewBudget(&BudgetConfig{Enabled: true, MaxTokens: 100, MaxToolCalls: 10, MaxTimeMs: 1000})
	ctx := context.Background()

	for i := 0; i < 5; i++ {
		if _, err := b.Check(ctx, BudgetRequest{SessionID: "s", Estimated: Cost{Tokens: 50, Calls: 5, TimeMs: 500}}); err != nil {
			t.Fatalf("Check() error = %v", err)
		}
	}
	if state := b.GetState("s"); state.UsedTokens != 0 || state.UsedCalls != 0 || state.UsedTimeMs != 0 {
		t.Fatalf("Check() mutated usage: %+v", state)
	}
}

func TestBudgetConsumeAccumulates(t *testing.T) {
	t.Parallel()

	cfg := &BudgetConfig{Enabled: true, MaxTokens: 1000, MaxToolCalls: 100, MaxTimeMs: 10000}
	b := NewBudget(cfg)
	ctx := context.Background()

	if err := b.Consume(ctx, "s", Cost{Tokens: 10, Calls: 1, TimeMs: 100}); err != nil {
		t.Fatalf("Consume() error = %v", err)
	}
	if err := b.Consume(ctx, "s", Cost{Tokens: 20, Calls: 2, TimeMs: 200}); err != nil {
		t.Fatalf("Consume() error = %v", err)
	}
	b.RecordToolCall(ctx, "s")
	b.RecordTokens(ctx, "s", 5)

	want := BudgetState{
		UsedTokens: 35,
		UsedCalls:  4,
		UsedTimeMs: 300,
		MaxTokens:  1000,
		MaxCalls:   100,
		MaxTimeMs:  10000,
	}
	if got := b.GetState("s"); got != want {
		t.Fatalf("GetState() = %+v, want %+v", got, want)
	}

	// Other sessions stay untouched.
	if got := b.GetState("other"); got.UsedTokens != 0 || got.UsedCalls != 0 || got.UsedTimeMs != 0 {
		t.Fatalf("other session usage leaked: %+v", got)
	}
}

func TestBudgetReset(t *testing.T) {
	t.Parallel()

	b := NewBudget(&BudgetConfig{Enabled: true, MaxTokens: 10, MaxToolCalls: 1, MaxTimeMs: 10})
	ctx := context.Background()
	if err := b.Consume(ctx, "a", Cost{Tokens: 10, Calls: 1, TimeMs: 10}); err != nil {
		t.Fatalf("Consume(a) error = %v", err)
	}
	if err := b.Consume(ctx, "b", Cost{Calls: 1}); err != nil {
		t.Fatalf("Consume(b) error = %v", err)
	}

	b.Reset("a")

	if state := b.GetState("a"); state.UsedTokens != 0 || state.UsedCalls != 0 || state.UsedTimeMs != 0 {
		t.Fatalf("Reset() did not clear session: %+v", state)
	}
	if !b.CanExecute("a") {
		t.Fatal("CanExecute() = false after Reset()")
	}
	if state := b.GetState("b"); state.UsedCalls != 1 {
		t.Fatalf("Reset(a) touched b: %+v", state)
	}
}

func TestBudgetResetAll(t *testing.T) {
	t.Parallel()

	b := NewBudget(&BudgetConfig{Enabled: true, MaxTokens: 10, MaxToolCalls: 1, MaxTimeMs: 10})
	ctx := context.Background()
	for _, s := range []string{"a", "b", "c"} {
		if err := b.Consume(ctx, s, Cost{Calls: 1}); err != nil {
			t.Fatalf("Consume(%s) error = %v", s, err)
		}
	}

	b.ResetAll()

	for _, s := range []string{"a", "b", "c"} {
		if state := b.GetState(s); state.UsedCalls != 0 {
			t.Fatalf("ResetAll() left usage for %s: %+v", s, state)
		}
	}
}

func TestBudgetCanExecute(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		cfg  *BudgetConfig
		used Cost
		want bool
	}{
		{
			name: "unknown session",
			cfg:  &BudgetConfig{Enabled: true, MaxToolCalls: 1, MaxTokens: 1, MaxTimeMs: 1},
			want: true,
		},
		{
			name: "below limits",
			cfg:  &BudgetConfig{Enabled: true, MaxToolCalls: 5, MaxTokens: 100, MaxTimeMs: 1000},
			used: Cost{Calls: 4, Tokens: 99, TimeMs: 999},
			want: true,
		},
		{
			name: "calls exhausted",
			cfg:  &BudgetConfig{Enabled: true, MaxToolCalls: 5, MaxTokens: 100, MaxTimeMs: 1000},
			used: Cost{Calls: 5},
			want: false,
		},
		{
			name: "tokens exhausted",
			cfg:  &BudgetConfig{Enabled: true, MaxToolCalls: 5, MaxTokens: 100, MaxTimeMs: 1000},
			used: Cost{Tokens: 100},
			want: false,
		},
		{
			name: "time exhausted",
			cfg:  &BudgetConfig{Enabled: true, MaxToolCalls: 5, MaxTokens: 100, MaxTimeMs: 1000},
			used: Cost{TimeMs: 1000},
			want: false,
		},
		{
			name: "over limits",
			cfg:  &BudgetConfig{Enabled: true, MaxToolCalls: 5, MaxTokens: 100, MaxTimeMs: 1000},
			used: Cost{Calls: 6, Tokens: 101, TimeMs: 1001},
			want: false,
		},
		{
			name: "disabled always allows",
			cfg:  &BudgetConfig{Enabled: false},
			used: Cost{Calls: 1 << 20, Tokens: 1 << 20, TimeMs: 1 << 20},
			want: true,
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx := context.Background()
			b := NewBudget(tt.cfg)
			if tt.used != (Cost{}) {
				_ = b.Consume(ctx, "s", tt.used)
			}
			if got := b.CanExecute("s"); got != tt.want {
				t.Fatalf("CanExecute() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestBudgetConcurrent(t *testing.T) {
	t.Parallel()

	const (
		goroutines = 32
		iterations = 50
		tokensEach = 3
	)
	b := NewBudget(&BudgetConfig{Enabled: true, MaxTokens: 1 << 30, MaxToolCalls: 1 << 30, MaxTimeMs: 1 << 30})
	ctx := context.Background()

	var wg sync.WaitGroup
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < iterations; j++ {
				b.RecordToolCall(ctx, "shared")
				b.RecordTokens(ctx, "shared", tokensEach)
				_, _ = b.Check(ctx, BudgetRequest{SessionID: "shared"})
				_ = b.CanExecute("shared")
				_ = b.GetState("shared")
			}
		}()
	}
	wg.Wait()

	state := b.GetState("shared")
	if want := goroutines * iterations; state.UsedCalls != want {
		t.Fatalf("UsedCalls = %d, want %d", state.UsedCalls, want)
	}
	if want := goroutines * iterations * tokensEach; state.UsedTokens != want {
		t.Fatalf("UsedTokens = %d, want %d", state.UsedTokens, want)
	}
}
