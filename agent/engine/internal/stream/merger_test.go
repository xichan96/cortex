package stream

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/types"
)

// streamOf builds the concatenated fragment stream "p-000|p-001|...".
func streamOf(n int) string {
	var b strings.Builder
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, "p-%03d|", i)
	}
	return b.String()
}

// TestMerger_FlushByInterval verifies the merge window's happy path: many
// fragments collapse into few merged chunks, content concatenates in order, and
// no fragment is lost.
func TestMerger_FlushByInterval(t *testing.T) {
	var mu sync.Mutex
	var got []string
	flushCount := 0
	flushCh := make(chan struct{}, 1)

	m := NewMerger(50*time.Millisecond, func(r types.StreamResult) bool {
		mu.Lock()
		got = append(got, r.Content)
		flushCount++
		mu.Unlock()
		select {
		case flushCh <- struct{}{}:
		default:
		}
		return true
	})

	// Feed fragments faster than the 50ms flush window for long enough that the
	// interval flush must fire mid-stream (not only on the final explicit
	// Flush), proving the window flushes on its own.
	const n = 60
	const feedInterval = 2 * time.Millisecond
	go func() {
		for i := 0; i < n; i++ {
			m.Add(fmt.Sprintf("p-%03d|", i))
			time.Sleep(feedInterval)
		}
		m.Flush() // drain the tail; a no-op if already flushed
	}()

	// The merger must produce at least two flushes over the feed duration —
	// otherwise the interval timer never fired and the test is vacuous.
	deadline := time.After(5 * time.Second)
	observed := 0
	for observed < 2 {
		select {
		case <-flushCh:
			observed++
		case <-deadline:
			t.Fatalf("timeout: expected the 50ms flush window to fire mid-stream, only %d flush(es) observed", observed)
		}
	}

	// Now wait until the feed + final flush complete.
	deadline = time.After(5 * time.Second)
	for {
		mu.Lock()
		done := flushCount > 0 && strings.Join(got, "") == streamOf(n)
		mu.Unlock()
		if done {
			break
		}
		select {
		case <-time.After(5 * time.Millisecond):
		case <-deadline:
			mu.Lock()
			merged := strings.Join(got, "")
			mu.Unlock()
			t.Fatalf("timeout waiting for complete stream; got %d/%d fragments", len(merged), len(streamOf(n)))
		}
	}

	mu.Lock()
	defer mu.Unlock()
	merged := strings.Join(got, "")
	if merged != streamOf(n) {
		t.Fatalf("merged content mismatch\n got: %.120s...\nwant: %.120s...", merged, streamOf(n))
	}
	if flushCount >= n {
		t.Errorf("expected merging to cut event count below %d, got %d chunks", n, flushCount)
	}
}

// TestMerger_FlushExplicit verifies manual Flush after Add delivers the buffer
// synchronously and a second Flush is a no-op.
func TestMerger_FlushExplicit(t *testing.T) {
	var got []string
	m := NewMerger(time.Hour, func(r types.StreamResult) bool {
		got = append(got, r.Content)
		return true
	})

	if !m.Add("ab") || !m.Add("cd") {
		t.Fatal("Add should succeed")
	}
	if !m.Flush() {
		t.Fatal("Flush should succeed")
	}
	if len(got) != 1 || got[0] != "abcd" {
		t.Fatalf("expected one merged chunk 'abcd', got %v", got)
	}
	if !m.Flush() {
		t.Fatal("empty Flush should be a no-op success")
	}
	if len(got) != 1 {
		t.Fatalf("second empty Flush must not send anything, got %v", got)
	}
}

// TestMerger_FlushErrorPropagates verifies that a failing send is surfaced by
// Add (turn ctx cancellation mid-flush) and the buffer is cleared.
func TestMerger_FlushErrorPropagates(t *testing.T) {
	send := 0
	m := NewMerger(time.Hour, func(r types.StreamResult) bool {
		send++
		return false // simulate cancelled turn ctx
	})

	// Fill the buffer near the cap, then Add a fragment large enough that the
	// cap is crossed and the pending merge is flushed. The flush send fails,
	// so Add must report failure.
	if !m.Add(strings.Repeat("x", maxBytes-100)) {
		t.Fatal("Add of first fragment should succeed (buffered)")
	}
	if m.Add(strings.Repeat("y", 200)) {
		t.Fatal("Add must report failure when the cap-triggered flush send fails")
	}
	if send != 1 {
		t.Fatalf("expected one flush attempt, got %d", send)
	}
	if m.sb.Len() != 0 {
		t.Fatalf("buffer must be cleared after failed flush, len=%d", m.sb.Len())
	}
}

// TestMerger_DefaultInterval pins the exported default wired by the engine.
func TestMerger_DefaultInterval(t *testing.T) {
	if DefaultFlushInterval != 50*time.Millisecond {
		t.Fatalf("DefaultFlushInterval = %v, want 50ms", DefaultFlushInterval)
	}
}

// TestMerger_FlushesWhileStreamIsIdle pins the regression that motivated the
// ticker: when the provider stream goes quiet after a fragment, the buffered
// text must still be delivered within roughly one flush interval. Previously
// the interval was only checked on the next Add, so a paused stream held the
// text until the stream ended and a reconnecting client saw nothing.
func TestMerger_FlushesWhileStreamIsIdle(t *testing.T) {
	got := make(chan string, 4)
	m := NewMerger(20*time.Millisecond, func(r types.StreamResult) bool {
		got <- r.Content
		return true
	})
	defer m.Close()

	if !m.Add("hello") {
		t.Fatal("Add should succeed")
	}
	// No further Add: the ticker alone must deliver the pending fragment.
	select {
	case c := <-got:
		if c != "hello" {
			t.Fatalf("flushed content = %q, want %q", c, "hello")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout: buffered text was not flushed while the stream was idle")
	}
}

// TestMerger_CloseStopsTickerAndFlushes verifies Close delivers the tail and
// that a second Close is a no-op (no double close panic, no extra send).
func TestMerger_CloseStopsTickerAndFlushes(t *testing.T) {
	var mu sync.Mutex
	var got []string
	m := NewMerger(time.Hour, func(r types.StreamResult) bool {
		mu.Lock()
		got = append(got, r.Content)
		mu.Unlock()
		return true
	})

	if !m.Add("tail") {
		t.Fatal("Add should succeed")
	}
	m.Close()
	m.Close()

	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 || got[0] != "tail" {
		t.Fatalf("Close should flush exactly the pending tail, got %v", got)
	}
}
