package logger

import (
	"io"
	"os"
	"strings"
	"sync"
	"testing"
)

func TestLogger(t *testing.T) {
	// Test File Output
	tmpFile, err := os.CreateTemp("", "test_log_*.log")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.Close()

	cfg := &LoggerConfig{
		FilePath: tmpFile.Name(),
	}
	l := NewLoggerWithConfig(cfg)
	l.Info("test message")

	// Read file content
	content, err := os.ReadFile(tmpFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(content), "test message") {
		t.Errorf("Expected log file to contain 'test message', got %s", string(content))
	}

	// Test Silent
	cfgSilent := &LoggerConfig{
		Silent: true,
	}
	lSilent := NewLoggerWithConfig(cfgSilent)

	// Capture stdout/stderr? Silent writes to io.Discard, so we can't capture it easily unless we mock.
	// But we can check internal logger handler if we exposed it, or just rely on no panic.
	// Here we just ensure it doesn't panic.
	lSilent.Info("should be silent")
}

func TestDefaultLogger(t *testing.T) {
	l := NewLogger()
	if l == nil {
		t.Fatal("NewLogger() returned nil")
	}
}

func TestNewLoggerWritesToStderr(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	orig := os.Stderr
	os.Stderr = w
	t.Cleanup(func() {
		os.Stderr = orig
		_ = w.Close()
		_ = r.Close()
	})

	l := NewLogger()
	l.Info("stderr-only message")
	_ = w.Close()
	os.Stderr = orig

	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "stderr-only message") {
		t.Fatalf("NewLogger did not write to stderr; captured %q", string(out))
	}
}

func TestSetGlobalLoggerIgnoresNil(t *testing.T) {
	sentinel := NewLoggerWithConfig(&LoggerConfig{Silent: true})
	SetGlobalLogger(sentinel)
	t.Cleanup(func() { SetGlobalLogger(NewLogger()) })

	SetGlobalLogger(nil)
	if got := GetLogger(); got != sentinel {
		t.Fatal("SetGlobalLogger(nil) replaced the global logger")
	}
}

// TestGlobalLoggerConcurrentAccess exercises SetGlobalLogger/GetLogger/Info
// from several goroutines. Run with -race; the unsynchronised implementation
// this replaced raced on the defaultLogger pointer.
func TestGlobalLoggerConcurrentAccess(t *testing.T) {
	t.Cleanup(func() { SetGlobalLogger(NewLogger()) })

	const goroutines = 8
	const iterations = 200
	var wg sync.WaitGroup
	wg.Add(goroutines)
	for i := 0; i < goroutines; i++ {
		go func(i int) {
			defer wg.Done()
			for j := 0; j < iterations; j++ {
				SetGlobalLogger(NewLoggerWithConfig(&LoggerConfig{Silent: true}))
				if GetLogger() == nil {
					t.Error("GetLogger returned nil")
					return
				}
				Info("concurrent")
			}
		}(i)
	}
	wg.Wait()
	if GetLogger() == nil {
		t.Fatal("global logger became nil")
	}
}
