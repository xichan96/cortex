package logger

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newFileLogger(t *testing.T) (*Logger, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "out.log")
	return NewLoggerWithConfig(&LoggerConfig{FilePath: path}), path
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path) //nolint:gosec // test fixture path is controlled
	if err != nil {
		t.Fatalf("read log file: %v", err)
	}
	return string(b)
}

func TestLoggerMethodsWriteAttrs(t *testing.T) {
	l, path := newFileLogger(t)

	l.Info("info-msg", slog.String("attr", "info-value"))
	l.Warn("warn-msg", slog.Int("count", 2))
	l.Error("error-msg", slog.Bool("flag", true))
	l.LogExecution("run", 3, "exec-msg")
	l.LogToolExecution("lookup", true, 5*time.Millisecond)
	l.LogToolExecution("lookup", false, 6*time.Millisecond)
	l.LogError("run", errors.New("boom"))

	out := readFile(t, path)
	for _, want := range []string{
		"level=INFO", "msg=info-msg", "attr=info-value",
		"level=WARN", "msg=warn-msg", "count=2",
		"level=ERROR", "msg=error-msg", "flag=true",
		"msg=exec-msg", "operation=run", "iteration=3",
		"msg=\"Tool execution\"", "status=success", "status=failed", "duration=",
		"msg=\"Operation failed\"", "operation=run", "error=boom",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("log output missing %q:\n%s", want, out)
		}
	}
	if strings.Count(out, "status=") != 2 {
		t.Errorf("expected one success and one failed tool execution:\n%s", out)
	}
}

func TestGlobalHelpersUseGlobalLogger(t *testing.T) {
	sentinel, path := newFileLogger(t)
	SetGlobalLogger(sentinel)
	t.Cleanup(func() { SetGlobalLogger(NewLogger()) })

	LogExecution("global-op", 1, "global-exec")
	LogToolExecution("global-tool", true, time.Millisecond)
	LogError("global-op", errors.New("global-boom"))
	Info("global-info")
	Warn("global-warn")
	Error("global-error")

	out := readFile(t, path)
	for _, want := range []string{
		"msg=global-exec", "msg=\"Tool execution\"", "msg=\"Operation failed\"",
		"msg=global-info", "msg=global-warn", "msg=global-error", "global-boom",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("global log output missing %q:\n%s", want, out)
		}
	}
}

func TestSlogReturnsUnderlyingLogger(t *testing.T) {
	t.Parallel()

	l := NewLoggerWithConfig(&LoggerConfig{Silent: true})
	if l.Slog() == nil {
		t.Fatal("Slog() = nil")
	}

	var nilLogger *Logger
	if got := nilLogger.Slog(); got != slog.Default() {
		t.Fatal("(*Logger)(nil).Slog() should fall back to slog.Default()")
	}
	if got := (&Logger{}).Slog(); got != slog.Default() {
		t.Fatal("Logger with nil handler should fall back to slog.Default()")
	}
}

func TestNewLoggerWithConfigFallsBackOnBadFile(t *testing.T) {
	// A path inside a missing directory cannot be opened; the logger must fall
	// back to stderr instead of returning a nil or broken logger.
	badPath := filepath.Join(t.TempDir(), "missing-dir", "out.log")
	l := NewLoggerWithConfig(&LoggerConfig{FilePath: badPath})
	if l == nil || l.Slog() == nil {
		t.Fatal("NewLoggerWithConfig returned an unusable logger")
	}
	if _, err := os.Stat(badPath); err == nil {
		t.Fatal("bad log path unexpectedly exists")
	}
	l.Info("still works")
}

func TestGetLoggerRecoversFromZeroedGlobal(t *testing.T) {
	old := defaultLogger.Swap(nil)
	t.Cleanup(func() {
		if old != nil {
			defaultLogger.Store(old)
		} else {
			SetGlobalLogger(NewLogger())
		}
	})

	got := GetLogger()
	if got == nil {
		t.Fatal("GetLogger() = nil after the global pointer was cleared")
	}
	if GetLogger() != got {
		t.Fatal("GetLogger should return the same recovered logger")
	}
}
