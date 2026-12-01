// Package logger provides a small slog-based logger with a process-wide default.
package logger

import (
	"io"
	"log/slog"
	"os"
	"sync/atomic"
	"time"
)

// defaultLogger is swapped atomically so GetLogger and the package-level
// helpers can run concurrently with SetGlobalLogger without a data race.
var defaultLogger atomic.Pointer[Logger]

func init() {
	defaultLogger.Store(NewLogger())
}

// GetLogger returns the global logger instance. It never returns nil.
func GetLogger() *Logger {
	if l := defaultLogger.Load(); l != nil {
		return l
	}
	// Defensive fallback; SetGlobalLogger ignores nil, so this is only
	// reachable if the global is zeroed by unsafe/external means.
	fallback := NewLogger()
	defaultLogger.CompareAndSwap(nil, fallback)
	return defaultLogger.Load()
}

// SetGlobalLogger sets the global logger instance. Passing nil is a no-op so
// that the package-level helpers can never dereference a nil logger.
func SetGlobalLogger(l *Logger) {
	if l == nil {
		return
	}
	defaultLogger.Store(l)
}

// LoggerConfig logging configuration
type LoggerConfig struct {
	Silent   bool
	FilePath string
}

// Logger structured logger
type Logger struct {
	logger *slog.Logger
}

// NewLogger creates a new logger
func NewLogger() *Logger {
	return NewLoggerWithConfig(nil)
}

// NewLoggerWithConfig creates a new logger with specific configuration
func NewLoggerWithConfig(cfg *LoggerConfig) *Logger {
	if cfg == nil {
		cfg = &LoggerConfig{}
	}

	if cfg.Silent {
		return &Logger{
			logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		}
	}

	// Logs belong on stderr: stdout is reserved for program output (CLI
	// responses, streamed protocol frames) and must stay parseable.
	var w io.Writer = os.Stderr
	if cfg.FilePath != "" {
		f, err := os.OpenFile(cfg.FilePath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
		if err == nil {
			w = f
		} else {
			slog.Error("Failed to open log file, falling back to stderr", "error", err, "path", cfg.FilePath)
		}
	}

	return &Logger{
		logger: slog.New(slog.NewTextHandler(w, nil)),
	}
}

// Slog 返回底层 *slog.Logger，供需要原生 slog.Logger 的子系统使用。
func (l *Logger) Slog() *slog.Logger {
	if l == nil || l.logger == nil {
		return slog.Default()
	}
	return l.logger
}

// LogExecution logs execution information
func (l *Logger) LogExecution(operation string, iteration int, message string, attrs ...slog.Attr) {
	l.logger.Info(message,
		slog.String("operation", operation),
		slog.Int("iteration", iteration),
		slog.Time("timestamp", time.Now()),
	)
}

// LogToolExecution logs tool execution information
func (l *Logger) LogToolExecution(toolName string, success bool, duration time.Duration, attrs ...slog.Attr) {
	status := "success"
	if !success {
		status = "failed"
	}
	l.logger.Info("Tool execution",
		slog.String("tool", toolName),
		slog.String("status", status),
		slog.Duration("duration", duration),
		slog.Time("timestamp", time.Now()),
	)
}

// LogError logs error information
func (l *Logger) LogError(operation string, err error, attrs ...slog.Attr) {
	l.logger.Error("Operation failed",
		slog.String("operation", operation),
		slog.String("error", err.Error()),
		slog.Time("timestamp", time.Now()),
	)
}

// Info logs informational message
func (l *Logger) Info(message string, attrs ...slog.Attr) {
	allAttrs := make([]any, 0, len(attrs)*2+2)
	allAttrs = append(allAttrs, slog.Time("timestamp", time.Now()))
	for _, attr := range attrs {
		allAttrs = append(allAttrs, attr)
	}
	l.logger.Info(message, allAttrs...)
}

// Warn logs warning message
func (l *Logger) Warn(message string, attrs ...slog.Attr) {
	allAttrs := make([]any, 0, len(attrs)*2+2)
	allAttrs = append(allAttrs, slog.Time("timestamp", time.Now()))
	for _, attr := range attrs {
		allAttrs = append(allAttrs, attr)
	}
	l.logger.Warn(message, allAttrs...)
}

// Error logs error message
func (l *Logger) Error(message string, attrs ...slog.Attr) {
	allAttrs := make([]any, 0, len(attrs)*2+2)
	allAttrs = append(allAttrs, slog.Time("timestamp", time.Now()))
	for _, attr := range attrs {
		allAttrs = append(allAttrs, attr)
	}
	l.logger.Error(message, allAttrs...)
}

// Global helper functions

// LogExecution logs execution information using the global logger
func LogExecution(operation string, iteration int, message string, attrs ...slog.Attr) {
	GetLogger().LogExecution(operation, iteration, message, attrs...)
}

// LogToolExecution logs tool execution information using the global logger
func LogToolExecution(toolName string, success bool, duration time.Duration, attrs ...slog.Attr) {
	GetLogger().LogToolExecution(toolName, success, duration, attrs...)
}

// LogError logs error information using the global logger
func LogError(operation string, err error, attrs ...slog.Attr) {
	GetLogger().LogError(operation, err, attrs...)
}

// Info logs informational message using the global logger
func Info(message string, attrs ...slog.Attr) {
	GetLogger().Info(message, attrs...)
}

// Warn logs warning message using the global logger
func Warn(message string, attrs ...slog.Attr) {
	GetLogger().Warn(message, attrs...)
}

// Error logs error message using the global logger
func Error(message string, attrs ...slog.Attr) {
	GetLogger().Error(message, attrs...)
}
