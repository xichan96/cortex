package sql

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gormlogger "gorm.io/gorm/logger"

	plog "github.com/xichan96/cortex/pkg/logger"
)

func TestEscapeLikeString(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "empty", in: "", want: ""},
		{name: "plain", in: "hello", want: "hello"},
		{name: "percent", in: "50%", want: `50\%`},
		{name: "underscore", in: "a_b", want: `a\_b`},
		{name: "backslash", in: `a\b`, want: `a\\b`},
		{name: "all", in: `%_\`, want: `\%\_\\`},
		{name: "unicode kept", in: "héllo%", want: `héllo\%`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := EscapeLikeString(tt.in); got != tt.want {
				t.Fatalf("EscapeLikeString(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestSearchHelpers(t *testing.T) {
	const in = `a%b_c\d`
	const escaped = `a\%b\_c\\d`
	tests := []struct {
		name string
		fn   func(string) string
		want string
	}{
		{name: "prefix", fn: PrefixSearch, want: escaped + "%"},
		{name: "suffix", fn: SuffixSearch, want: "%" + escaped},
		{name: "fuzzy", fn: FuzzySearch, want: "%" + escaped + "%"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.fn(in); got != tt.want {
				t.Fatalf("%s(%q) = %q, want %q", tt.name, in, got, tt.want)
			}
		})
	}
}

func TestNewLoggerDefaultsAndOverrides(t *testing.T) {
	tests := []struct {
		name      string
		cfg       *LogConfig
		wantLevel gormlogger.LogLevel
		wantSlow  time.Duration
	}{
		{name: "nil config", cfg: nil, wantLevel: defaultLevel, wantSlow: time.Second},
		{name: "info override", cfg: &LogConfig{Level: InfoLevel, SlowThreshold: 5}, wantLevel: gormlogger.Info, wantSlow: 5 * time.Second},
		{name: "warning alias", cfg: &LogConfig{Level: WarningLevel}, wantLevel: gormlogger.Warn, wantSlow: time.Second},
		{name: "unknown level falls back", cfg: &LogConfig{Level: "bogus"}, wantLevel: defaultLevel, wantSlow: time.Second},
		{name: "negative slow falls back", cfg: &LogConfig{Level: ErrorLevel, SlowThreshold: -1}, wantLevel: gormlogger.Error, wantSlow: time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := NewLogger(tt.cfg).(*GormLogger)
			if !ok {
				t.Fatalf("NewLogger returned %T, want *GormLogger", NewLogger(tt.cfg))
			}
			if got.LogLevel != tt.wantLevel {
				t.Fatalf("LogLevel = %v, want %v", got.LogLevel, tt.wantLevel)
			}
			if got.SlowThreshold != tt.wantSlow {
				t.Fatalf("SlowThreshold = %v, want %v", got.SlowThreshold, tt.wantSlow)
			}
		})
	}
}

func TestGormLoggerLogMode(t *testing.T) {
	base := &GormLogger{LogLevel: gormlogger.Info, SlowThreshold: time.Second}

	muted, ok := base.LogMode(gormlogger.Error).(*GormLogger)
	if !ok {
		t.Fatalf("LogMode returned %T, want *GormLogger", base.LogMode(gormlogger.Error))
	}
	if muted == base {
		t.Fatal("LogMode must return a new logger, not mutate the receiver")
	}
	if muted.LogLevel != gormlogger.Error {
		t.Fatalf("new LogLevel = %v, want Error", muted.LogLevel)
	}
	if base.LogLevel != gormlogger.Info {
		t.Fatalf("receiver LogLevel mutated to %v", base.LogLevel)
	}
	if muted.SlowThreshold != base.SlowThreshold {
		t.Fatalf("SlowThreshold = %v, want the copied %v", muted.SlowThreshold, base.SlowThreshold)
	}
}

// installCapturingLogger points the process-wide logger at a temporary file so
// the GormLogger methods' output can be asserted. The previous logger is
// restored when the test finishes.
func installCapturingLogger(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sql.log")
	prev := plog.GetLogger()
	plog.SetGlobalLogger(plog.NewLoggerWithConfig(&plog.LoggerConfig{FilePath: path}))
	t.Cleanup(func() { plog.SetGlobalLogger(prev) })
	return path
}

func TestGormLoggerMethodsAndTrace(t *testing.T) {
	logPath := installCapturingLogger(t)

	ctx := context.Background()
	fc := func() (string, int64) { return "SELECT 1", 2 }
	lg := &GormLogger{LogLevel: gormlogger.Info, SlowThreshold: time.Second}

	lg.Info(ctx, "info %s", "line")
	lg.Warn(ctx, "warn %s", "line")
	lg.Error(ctx, "error %s", "line")

	// A silent logger must suppress every method, including Trace.
	silent := &GormLogger{LogLevel: gormlogger.Silent, SlowThreshold: time.Second}
	silent.Info(ctx, "silent info")
	silent.Warn(ctx, "silent warn")
	silent.Error(ctx, "silent error")
	silent.Trace(ctx, time.Now(), fc, errors.New("silent trace"))

	// Error branch: a real error at Error-or-higher level.
	lg.Trace(ctx, time.Now(), fc, errors.New("boom"))
	// ErrRecordNotFound must fall through to the info branch instead of error.
	lg.Trace(ctx, time.Now(), fc, gormlogger.ErrRecordNotFound)
	// Slow branch: elapsed exceeds the threshold at Warn level.
	slow := &GormLogger{LogLevel: gormlogger.Warn, SlowThreshold: time.Second}
	slow.Trace(ctx, time.Now().Add(-2*time.Second), fc, nil)

	data, err := os.ReadFile(logPath) //nolint:gosec // controlled test fixture path/permissions
	if err != nil {
		t.Fatalf("read log file: %v", err)
	}
	got := string(data)
	for _, want := range []string{"info line", "warn line", "error line", "Trace", "Slow SQL"} {
		if !strings.Contains(got, want) {
			t.Fatalf("log output missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "silent ") {
		t.Fatalf("silent logger emitted output:\n%s", got)
	}
}
