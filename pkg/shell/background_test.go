package shell

import (
	"context"
	"strings"
	"sync"
	"testing"
)

// TestBackgroundShellGetOutputConcurrent polls output while the background
// command is still writing. Run with -race: a plain bytes.Buffer here would be
// flagged (and could return torn output).
func TestBackgroundShellGetOutputConcurrent(t *testing.T) {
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
