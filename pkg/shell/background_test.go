package shell

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestBackgroundShellGetOutputConcurrent polls output while the background
// command is still writing. Run with -race: a plain bytes.Buffer here would be
// flagged (and could return torn output).
func TestBackgroundShellGetOutputConcurrent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("seq is not available on Windows")
	}
	m := NewBackgroundShellManager()
	bs, err := m.Start(context.Background(), "", nil, "seq 1 50000")
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				_, _, _, _ = bs.GetOutput()
				_ = bs.IsDone()
			}
		}
	}()

	bs.Wait()
	close(stop)
	wg.Wait()

	stdout, stderr, done, err := bs.GetOutput()
	if !done {
		t.Fatal("expected shell to be done after Wait")
	}
	if err != nil {
		t.Fatalf("GetOutput returned error: %v", err)
	}
	if stderr != "" {
		t.Fatalf("unexpected stderr: %q", stderr)
	}
	if got := strings.Count(stdout, "\n"); got != 50000 {
		t.Fatalf("expected 50000 output lines, got %d", got)
	}
}

// TestBackgroundShellManagerCleanupConcurrent runs Cleanup while other
// goroutines list shells, and verifies the map is emptied without racing on the
// manager's map field.
func TestBackgroundShellManagerCleanupConcurrent(t *testing.T) {
	m := NewBackgroundShellManager()
	for i := 0; i < 5; i++ {
		if _, err := m.Start(context.Background(), "", nil, "sleep 0.2"); err != nil {
			t.Fatalf("Start: %v", err)
		}
	}

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				for _, bs := range m.List() {
					_ = bs.IsDone()
				}
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		m.Cleanup()
	}()
	wg.Wait()

	if got := len(m.List()); got != 0 {
		t.Fatalf("expected no shells after Cleanup, got %d", got)
	}
}

// TestBackgroundShellStartAppendsArgs verifies that args are appended to the
// command as quoted words instead of being silently ignored.
func TestBackgroundShellStartAppendsArgs(t *testing.T) {
	m := NewBackgroundShellManager()
	bs, err := m.Start(context.Background(), "", nil, "echo", "hello", "wor'ld")
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	bs.Wait()

	stdout, stderr, _, err := bs.GetOutput()
	if err != nil {
		t.Fatalf("GetOutput: %v", err)
	}
	if stderr != "" {
		t.Fatalf("unexpected stderr: %q", stderr)
	}
	if got := strings.TrimSpace(stdout); got != "hello wor'ld" {
		t.Fatalf("expected %q, got %q", "hello wor'ld", got)
	}
}

// TestSyncBufferMaxBytes covers the per-stream retention cap: unbounded when
// maxBytes<=0, byte-exact retention up to the cap, a single truncation marker,
// and UTF-8-safe trimming at the byte boundary.
func TestSyncBufferMaxBytes(t *testing.T) {
	tests := []struct {
		name   string
		max    int
		writes []string
		want   string
	}{
		{name: "unbounded", max: 0, writes: []string{"hello ", "world"}, want: "hello world"},
		{name: "exact fit", max: 5, writes: []string{"hello"}, want: "hello"},
		{name: "cuts then marker", max: 4, writes: []string{"abcdefgh"}, want: "abcd" + BackgroundTruncationMarker},
		{name: "marker once across writes", max: 4, writes: []string{"abcdef", "ghij"}, want: "abcd" + BackgroundTruncationMarker},
		{name: "fills exactly then truncates", max: 6, writes: []string{"abc", "def", "ghi"}, want: "abcdef" + BackgroundTruncationMarker},
		{name: "utf8 boundary", max: 4, writes: []string{"abc€"}, want: "abc" + BackgroundTruncationMarker},
		{name: "disabled cap keeps everything", max: -1, writes: []string{"abc", "def", "ghi"}, want: "abcdefghi"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := newSyncBuffer(tt.max)
			for _, w := range tt.writes {
				n, err := b.Write([]byte(w))
				if err != nil {
					t.Fatalf("Write(%q): %v", w, err)
				}
				if n != len(w) {
					t.Fatalf("Write(%q) = %d, want full length %d (the command must not see short writes)", w, n, len(w))
				}
			}
			got := b.String()
			if got != tt.want {
				t.Fatalf("String() = %q, want %q", got, tt.want)
			}
			if tt.max > 0 && len(tt.writes) > 1 {
				// Reading twice must not append the marker a second time.
				if again := b.String(); again != got {
					t.Fatalf("second String() = %q, want stable %q", again, got)
				}
			}
		})
	}
}

// TestBackgroundShellManagerOutputCap verifies the cap is applied to real
// background output end to end: the command still runs to completion, but the
// retained buffer stops growing and advertises the truncation.
func TestBackgroundShellManagerOutputCap(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("seq is not available on Windows")
	}
	const capBytes = 64
	m := NewBackgroundShellManager(WithBackgroundMaxOutputBytes(capBytes))
	defer m.Cleanup()

	bs, err := m.Start(context.Background(), "", nil, "seq 1 1000")
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	bs.Wait()

	stdout, _, done, err := bs.GetOutput()
	if !done {
		t.Fatal("shell should be done")
	}
	if err != nil {
		t.Fatalf("command should still complete normally, got %v", err)
	}
	if !strings.HasSuffix(stdout, BackgroundTruncationMarker) {
		t.Fatalf("output should end with the truncation marker, got %q", stdout)
	}
	retained := strings.TrimSuffix(stdout, BackgroundTruncationMarker)
	if len(retained) > capBytes {
		t.Fatalf("retained %d bytes, want <= %d", len(retained), capBytes)
	}
}

// TestBackgroundShellManagerCloseTerminates verifies Close cancels running
// shells, waits for their goroutines, empties the manager, and refuses new
// work afterwards.
func TestBackgroundShellManagerCloseTerminates(t *testing.T) {
	m := NewBackgroundShellManager()
	bs, err := m.Start(context.Background(), "", nil, "sleep 30")
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	start := time.Now()
	if err := m.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("Close took %v; the running shell was not terminated promptly", elapsed)
	}
	if !bs.IsDone() {
		t.Fatal("shell should have exited by the time Close returns")
	}
	if got := len(m.List()); got != 0 {
		t.Fatalf("manager should be empty after Close, got %d", got)
	}
	if _, err := m.Start(context.Background(), "", nil, "true"); !errors.Is(err, ErrBackgroundManagerClosed) {
		t.Fatalf("Start after Close = %v, want ErrBackgroundManagerClosed", err)
	}
}

// TestBackgroundShellManagerCloseIdempotent calls Close repeatedly and
// concurrently: all calls must complete, the shells must be gone, and the
// manager must stay closed.
func TestBackgroundShellManagerCloseIdempotent(t *testing.T) {
	m := NewBackgroundShellManager()
	if _, err := m.Start(context.Background(), "", nil, "sleep 30"); err != nil {
		t.Fatalf("Start: %v", err)
	}

	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			errs <- m.Close(ctx)
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent Close: %v", err)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := m.Close(ctx); err != nil {
		t.Fatalf("repeated Close should stay nil, got %v", err)
	}
	if got := len(m.List()); got != 0 {
		t.Fatalf("manager should be empty, got %d", got)
	}
}

// TestBackgroundShellManagerCloseTimeout injects a shell that never exits and
// verifies Close gives up when its context expires instead of blocking
// shutdown forever. The shell is removed from the manager regardless.
func TestBackgroundShellManagerCloseTimeout(t *testing.T) {
	m := NewBackgroundShellManager()
	done := make(chan struct{})
	bs := &BackgroundShell{
		ID:     "stuck",
		stdout: newSyncBuffer(0),
		stderr: newSyncBuffer(0),
		done:   done,
		cancel: func() {},
	}
	m.shells.Set(bs.ID, bs)

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	err := m.Close(ctx)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Close = %v, want context.DeadlineExceeded", err)
	}
	if got := len(m.List()); got != 0 {
		t.Fatalf("timed-out shells should still be removed, got %d tracked", got)
	}

	// Repeated Close returns the recorded result without blocking.
	if err := m.Close(context.Background()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("second Close = %v, want the recorded DeadlineExceeded", err)
	}

	close(done) // let the wait goroutine exit
}

// TestBackgroundShellManagerContextInjection verifies the context helpers the
// runtime tools and sessions use to select a per-session manager.
func TestBackgroundShellManagerContextInjection(t *testing.T) {
	m := NewBackgroundShellManager()

	got, ok := BackgroundShellManagerFromContext(context.Background())
	if ok || got != nil {
		t.Fatalf("background context should carry no manager, got %v/%v", got, ok)
	}

	got, ok = BackgroundShellManagerFromContext(WithBackgroundShellManager(context.Background(), m))
	if !ok || got != m {
		t.Fatalf("injected manager not returned: %v/%v", got, ok)
	}

	// A nil manager leaves the context unchanged (falls back to the default).
	if _, ok := BackgroundShellManagerFromContext(WithBackgroundShellManager(context.Background(), nil)); ok {
		t.Fatal("nil manager should not be installed")
	}
	if ctx := WithBackgroundShellManager(nil, m); ctx == nil {
		t.Fatal("nil ctx should be replaced with a usable context")
	}
}

func TestQuoteCommandArg(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"plain", "script.py", "script.py"},
		{"empty", "", "''"},
		{"space", "a b", "'a b'"},
		{"single quote", "it's", `'it'\''s'`},
		{"substitution", "$(rm -rf /)", "'$(rm -rf /)'"},
		{"flag", "--flag=1", "--flag=1"},
		{"path", "/tmp/a.txt", "/tmp/a.txt"},
		{"glob", "*.go", "'*.go'"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := quoteCommandArg(tt.in); got != tt.want {
				t.Fatalf("quoteCommandArg(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}
