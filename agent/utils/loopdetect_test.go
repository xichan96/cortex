package utils

import (
	"context"
	"sync"
	"testing"
	"time"
)

func testLoopAction(kind, content string) LoopDetectAction {
	return LoopDetectAction{Type: kind, Content: content, Timestamp: time.Now()}
}

func TestDefaultLoopDetectConfig(t *testing.T) {
	t.Parallel()

	cfg := DefaultLoopDetectConfig()
	if cfg == nil {
		t.Fatal("DefaultLoopDetectConfig() = nil")
	}
	if !cfg.Enabled {
		t.Error("default detector should be enabled")
	}
	if cfg.MaxRepeats != LoopDetectMaxRepeats || cfg.WarningRepeats != LoopDetectWarningRepeats {
		t.Fatalf("repeat thresholds = (%d, %d), want (%d, %d)",
			cfg.MaxRepeats, cfg.WarningRepeats, LoopDetectMaxRepeats, LoopDetectWarningRepeats)
	}
	if cfg.InputMaxRepeats <= 0 {
		t.Fatalf("InputMaxRepeats = %d, want positive", cfg.InputMaxRepeats)
	}
}

func TestNewLoopDetectorNilConfig(t *testing.T) {
	t.Parallel()

	d := NewLoopDetector(nil)
	if d == nil {
		t.Fatal("NewLoopDetector(nil) = nil")
	}
	if res := d.Detect(context.Background(), "s", testLoopAction("tool_call", "x")); res == nil || res.IsLoop {
		t.Fatalf("Detect() = %+v, want non-loop", res)
	}
}

func TestLoopDetectThresholds(t *testing.T) {
	t.Parallel()

	cfg := &LoopDetectConfig{
		Enabled:             true,
		MaxRepeats:          5,
		WarningRepeats:      3,
		SimilarityThreshold: 0.8,
		TrackResults:        true,
		InputMaxRepeats:     10,
	}

	tests := []struct {
		name        string
		repeats     int
		wantLoop    bool
		wantWarning bool
	}{
		{name: "one repeat", repeats: 1},
		{name: "two repeats below warning", repeats: 2},
		{name: "warning threshold", repeats: 3, wantWarning: true},
		{name: "just below loop", repeats: 4, wantWarning: true},
		{name: "loop threshold", repeats: 5, wantLoop: true},
		{name: "beyond loop threshold", repeats: 6, wantLoop: true},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			d := NewLoopDetector(cfg)
			for i := 0; i < tt.repeats; i++ {
				d.Record("s", testLoopAction("tool_call", `{"cmd":"ls"}`))
			}

			res := d.Detect(context.Background(), "s", testLoopAction("tool_call", `{"cmd":"ls"}`))
			if res.IsLoop != tt.wantLoop {
				t.Fatalf("IsLoop = %v, want %v (res %+v)", res.IsLoop, tt.wantLoop, res)
			}
			if res.IsWarning != tt.wantWarning {
				t.Fatalf("IsWarning = %v, want %v (res %+v)", res.IsWarning, tt.wantWarning, res)
			}
			if tt.wantLoop {
				if res.Level != "critical" {
					t.Fatalf("Level = %q, want critical", res.Level)
				}
				if res.Count != tt.repeats {
					t.Fatalf("Count = %d, want %d", res.Count, tt.repeats)
				}
				if res.Suggestion == "" {
					t.Fatal("Suggestion is empty for a detected loop")
				}
			}
			if tt.wantWarning && !tt.wantLoop {
				if res.Level != "warning" {
					t.Fatalf("Level = %q, want warning", res.Level)
				}
				if res.Count != tt.repeats {
					t.Fatalf("Count = %d, want %d", res.Count, tt.repeats)
				}
				if res.Suggestion == "" {
					t.Fatal("Suggestion is empty for a warning")
				}
			}
			if res.Similarity < 0 || res.Similarity > 1 {
				t.Fatalf("Similarity = %v, want [0,1]", res.Similarity)
			}
		})
	}
}

func TestLoopDetectDistinctActionsDoNotTrigger(t *testing.T) {
	t.Parallel()

	cfg := &LoopDetectConfig{Enabled: true, MaxRepeats: 3, WarningRepeats: 2}
	d := NewLoopDetector(cfg)
	for _, content := range []string{"a", "b", "c", "d", "e"} {
		d.Record("s", testLoopAction("tool_call", content))
	}

	res := d.Detect(context.Background(), "s", testLoopAction("tool_call", "f"))
	if res.IsLoop || res.IsWarning {
		t.Fatalf("Detect() = %+v, want no warning for distinct actions", res)
	}
}

func TestLoopDetectScopesBySession(t *testing.T) {
	t.Parallel()

	cfg := &LoopDetectConfig{Enabled: true, MaxRepeats: 3, WarningRepeats: 2}
	d := NewLoopDetector(cfg)
	for i := 0; i < 3; i++ {
		d.Record("a", testLoopAction("tool_call", "same"))
	}

	if res := d.Detect(context.Background(), "b", testLoopAction("tool_call", "same")); res.IsLoop {
		t.Fatalf("session b detected a loop from session a: %+v", res)
	}
	if res := d.Detect(context.Background(), "a", testLoopAction("tool_call", "same")); !res.IsLoop {
		t.Fatalf("session a missed its loop: %+v", res)
	}
}

func TestLoopDetectCommandNormalization(t *testing.T) {
	t.Parallel()

	// Command tools are keyed by the full command text: two commands that only
	// share a prefix are different actions, so they must not trip the guard.
	cfg := &LoopDetectConfig{Enabled: true, MaxRepeats: 2, WarningRepeats: 1}
	d := NewLoopDetector(cfg)
	d.Record("s", testLoopAction("Bash", `{"command":"ls -la /tmp/a"}`))
	d.Record("s", testLoopAction("Bash", `{"command":"ls -la /var/b"}`))

	res := d.Detect(context.Background(), "s", testLoopAction("Bash", `{"command":"ls -la /etc"}`))
	if res.IsLoop {
		t.Fatalf("Detect() = %+v, want no loop for a different command", res)
	}

	// Whitespace differences inside the same command are still one action.
	d2 := NewLoopDetector(cfg)
	d2.Record("s", testLoopAction("Bash", `{"command":"ls  -la   /tmp"}`))
	d2.Record("s", testLoopAction("Bash", `{"command":"ls -la /tmp"}`))
	res = d2.Detect(context.Background(), "s", testLoopAction("Bash", `{"command":"ls -la /tmp"}`))
	if !res.IsLoop {
		t.Fatalf("Detect() = %+v, want loop for the same command with different spacing", res)
	}
	if res.Suggestion == "" {
		t.Fatal("Suggestion is empty for a command loop")
	}
}

func TestLoopDetectCommandDifferentFirstWord(t *testing.T) {
	t.Parallel()

	cfg := &LoopDetectConfig{Enabled: true, MaxRepeats: 2, WarningRepeats: 1}
	d := NewLoopDetector(cfg)
	d.Record("s", testLoopAction("Bash", `{"command":"ls -la"}`))
	d.Record("s", testLoopAction("Bash", `{"command":"pwd -P"}`))

	if res := d.Detect(context.Background(), "s", testLoopAction("Bash", `{"command":"ls -la"}`)); res.IsLoop {
		t.Fatalf("Detect() = %+v, want no loop for different commands", res)
	}
}

func TestLoopDetectInputThreshold(t *testing.T) {
	t.Parallel()

	cfg := &LoopDetectConfig{
		Enabled:         true,
		MaxRepeats:      2,
		WarningRepeats:  1,
		InputMaxRepeats: 4,
	}

	t.Run("three input repeats warn but are below the input max", func(t *testing.T) {
		t.Parallel()
		d := NewLoopDetector(cfg)
		for i := 0; i < 3; i++ {
			d.Record("s", testLoopAction("input", "same input"))
		}
		res := d.Detect(context.Background(), "s", testLoopAction("input", "same input"))
		if !res.IsWarning || res.IsLoop {
			t.Fatalf("input Detect() = %+v, want warning only", res)
		}
	})

	t.Run("four input repeats hit the input max", func(t *testing.T) {
		t.Parallel()
		d := NewLoopDetector(cfg)
		for i := 0; i < 4; i++ {
			d.Record("s", testLoopAction("input", "same input"))
		}
		res := d.Detect(context.Background(), "s", testLoopAction("input", "same input"))
		if !res.IsLoop {
			t.Fatalf("input Detect() = %+v, want loop", res)
		}
	})

	t.Run("same records under tool_call use the lower max", func(t *testing.T) {
		t.Parallel()
		d := NewLoopDetector(cfg)
		for i := 0; i < 3; i++ {
			d.Record("s", testLoopAction("input", "same input"))
		}
		// The records are "input" actions but the current action type drives
		// the threshold selection in Detect.
		res := d.Detect(context.Background(), "s", testLoopAction("tool_call", "same input"))
		if !res.IsLoop {
			t.Fatalf("tool_call Detect() = %+v, want loop at max=2", res)
		}
	})
}

func TestLoopDetectWarningRepeatsDefaultsWhenUnset(t *testing.T) {
	t.Parallel()

	cfg := &LoopDetectConfig{Enabled: true, MaxRepeats: 10, WarningRepeats: 0}
	d := NewLoopDetector(cfg)
	for i := 0; i < 2; i++ {
		d.Record("s", testLoopAction("tool_call", "x"))
	}
	if res := d.Detect(context.Background(), "s", testLoopAction("tool_call", "x")); res.IsWarning || res.IsLoop {
		t.Fatalf("2 repeats warned despite default threshold 3: %+v", res)
	}
	d.Record("s", testLoopAction("tool_call", "x"))
	if res := d.Detect(context.Background(), "s", testLoopAction("tool_call", "x")); !res.IsWarning {
		t.Fatalf("3 repeats did not warn: %+v", res)
	}
}

func TestLoopDetectRingBufferWindow(t *testing.T) {
	t.Parallel()

	cfg := DefaultLoopDetectConfig()
	d := NewLoopDetector(cfg)

	for i := 0; i < LoopDetectWindowSize+2; i++ {
		d.Record("s", testLoopAction("tool_call", string(rune('a'+i))))
	}
	stats := d.GetStats("s")
	if stats.TotalActions != LoopDetectWindowSize {
		t.Fatalf("TotalActions = %d, want %d", stats.TotalActions, LoopDetectWindowSize)
	}
	sum := 0
	for _, n := range stats.ActionCounts {
		sum += n
	}
	if sum != LoopDetectWindowSize {
		t.Fatalf("ActionCounts sum = %d, want %d", sum, LoopDetectWindowSize)
	}

	d.Reset("s")
	for i := 0; i < LoopDetectWindowSize+5; i++ {
		d.Record("s", testLoopAction("tool_call", "same"))
	}
	stats = d.GetStats("s")
	if stats.TotalActions != LoopDetectWindowSize {
		t.Fatalf("TotalActions = %d, want window size %d", stats.TotalActions, LoopDetectWindowSize)
	}
	if len(stats.ActionCounts) != 1 {
		t.Fatalf("ActionCounts = %v, want a single key", stats.ActionCounts)
	}
	for _, n := range stats.ActionCounts {
		if n != LoopDetectWindowSize {
			t.Fatalf("repeat count = %d, want %d", n, LoopDetectWindowSize)
		}
	}
}

func TestLoopDetectGetStatsUnknownSession(t *testing.T) {
	t.Parallel()

	d := NewLoopDetector(nil)
	stats := d.GetStats("missing")
	if stats.TotalActions != 0 {
		t.Fatalf("TotalActions = %d, want 0", stats.TotalActions)
	}
	if stats.ActionCounts == nil {
		t.Fatal("ActionCounts = nil, want empty map")
	}
	if len(stats.ActionCounts) != 0 {
		t.Fatalf("ActionCounts = %v, want empty", stats.ActionCounts)
	}
}

func TestLoopDetectDisabled(t *testing.T) {
	t.Parallel()

	d := NewLoopDetector(&LoopDetectConfig{Enabled: false, MaxRepeats: 1, WarningRepeats: 1})
	for i := 0; i < 20; i++ {
		d.Record("s", testLoopAction("tool_call", "same"))
		d.RecordWithResult("s", testLoopAction("tool_call", "same"), "hash")
	}

	if res := d.Detect(context.Background(), "s", testLoopAction("tool_call", "same")); res.IsLoop || res.IsWarning {
		t.Fatalf("disabled Detect() = %+v, want no detection", res)
	}
	if stats := d.GetStats("s"); stats.TotalActions != 0 {
		t.Fatalf("disabled detector recorded %d actions", stats.TotalActions)
	}
	d.Reset("s") // must not panic
}

func TestLoopDetectReset(t *testing.T) {
	t.Parallel()

	d := NewLoopDetector(&LoopDetectConfig{Enabled: true, MaxRepeats: 2, WarningRepeats: 1})
	for i := 0; i < 2; i++ {
		d.Record("s", testLoopAction("tool_call", "same"))
	}
	if res := d.Detect(context.Background(), "s", testLoopAction("tool_call", "same")); !res.IsLoop {
		t.Fatalf("Detect() = %+v, want loop before reset", res)
	}

	d.Reset("s")

	if res := d.Detect(context.Background(), "s", testLoopAction("tool_call", "same")); res.IsLoop || res.IsWarning {
		t.Fatalf("Detect() = %+v, want no detection after reset", res)
	}
	if stats := d.GetStats("s"); stats.TotalActions != 0 {
		t.Fatalf("TotalActions = %d after reset, want 0", stats.TotalActions)
	}
}

func TestLoopDetectRecordWithResult(t *testing.T) {
	t.Parallel()

	d := NewLoopDetector(&LoopDetectConfig{Enabled: true, MaxRepeats: 2, WarningRepeats: 1})
	d.RecordWithResult("s", testLoopAction("tool_call", "same"), "result-1")
	d.RecordWithResult("s", testLoopAction("tool_call", "same"), "result-2")

	if stats := d.GetStats("s"); stats.TotalActions != 2 {
		t.Fatalf("TotalActions = %d, want 2", stats.TotalActions)
	}
	if res := d.Detect(context.Background(), "s", testLoopAction("tool_call", "same")); !res.IsLoop {
		t.Fatalf("Detect() = %+v, want loop", res)
	}
}

func TestLoopDetectConcurrent(t *testing.T) {
	t.Parallel()

	d := NewLoopDetector(&LoopDetectConfig{Enabled: true, MaxRepeats: 5, WarningRepeats: 3})
	ctx := context.Background()

	const goroutines = 16
	const iterations = 40
	var wg sync.WaitGroup
	for i := 0; i < goroutines; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			session := string(rune('a' + i%4))
			for j := 0; j < iterations; j++ {
				d.Record(session, testLoopAction("tool_call", "action"))
				_ = d.Detect(ctx, session, testLoopAction("tool_call", "action"))
				_ = d.GetStats(session)
				if j%10 == 0 {
					d.RecordWithResult(session, testLoopAction("input", "prompt"), "hash")
				}
			}
			d.Reset(session)
		}()
	}
	wg.Wait()
}

func TestLoopDetectAlternatingCycle(t *testing.T) {
	t.Parallel()

	// A-B-A-B-A-B never repeats one key enough to trip the per-key threshold,
	// so the cycle detector must catch it on its own.
	cfg := &LoopDetectConfig{Enabled: true, MaxRepeats: 5, WarningRepeats: 3}
	d := NewLoopDetector(cfg)
	a := testLoopAction("Bash", `{"command":"go test ./..."}`)
	b := testLoopAction("Bash", `{"command":"git diff --stat"}`)
	// LoopDetectCycleRepeats-1 full pairs, then the action that completes the
	// last repeat of the cycle.
	for i := 0; i < LoopDetectCycleRepeats-1; i++ {
		d.Record("s", a)
		d.Record("s", b)
	}
	d.Record("s", a)
	d.Record("s", b)

	res := d.Detect(context.Background(), "s", a)
	if !res.IsLoop {
		t.Fatalf("Detect() = %+v, want loop for an alternating cycle", res)
	}
	if res.Level != "critical" {
		t.Fatalf("Level = %q, want critical", res.Level)
	}
	if res.Suggestion == "" {
		t.Fatal("Suggestion is empty for a cycle loop")
	}
}

func TestLoopDetectDistinctCycleDoesNotTrigger(t *testing.T) {
	t.Parallel()

	cfg := &LoopDetectConfig{Enabled: true, MaxRepeats: 5, WarningRepeats: 3}
	d := NewLoopDetector(cfg)
	actions := []LoopDetectAction{
		testLoopAction("Bash", `{"command":"go build ./..."}`),
		testLoopAction("Read", `{"path":"a.go"}`),
		testLoopAction("Bash", `{"command":"go vet ./..."}`),
		testLoopAction("Read", `{"path":"b.go"}`),
	}
	for _, a := range actions {
		d.Record("s", a)
	}
	if res := d.Detect(context.Background(), "s", actions[0]); res.IsLoop {
		t.Fatalf("Detect() = %+v, want no loop for distinct actions", res)
	}
}
