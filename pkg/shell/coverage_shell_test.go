package shell

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"mvdan.cc/sh/v3/interp"
)

func TestShellEnvAccessors(t *testing.T) {
	sh := NewShell(&Options{Env: []string{"FOO=bar"}})

	env := sh.GetEnv()
	if len(env) != 1 || env[0] != "FOO=bar" {
		t.Fatalf("GetEnv() = %v, want [FOO=bar]", env)
	}
	// GetEnv must hand out a copy: mutating it must not change the shell.
	env[0] = "MUTATED=1"
	if got := sh.GetEnv(); len(got) != 1 || got[0] != "FOO=bar" {
		t.Fatalf("GetEnv() after mutating the copy = %v, want [FOO=bar]", got)
	}

	sh.SetEnv("FOO", "baz")
	if got := sh.GetEnv(); len(got) != 1 || got[0] != "FOO=baz" {
		t.Fatalf("GetEnv() after update = %v, want [FOO=baz]", got)
	}

	sh.SetEnv("NEW", "value")
	got := sh.GetEnv()
	if !containsString(got, "FOO=baz") || !containsString(got, "NEW=value") || len(got) != 2 {
		t.Fatalf("GetEnv() after append = %v, want FOO=baz and NEW=value", got)
	}
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func TestShellWorkingDir(t *testing.T) {
	dir := t.TempDir()
	sh := NewShell(&Options{WorkingDir: dir})
	if got := sh.GetWorkingDir(); got != dir {
		t.Fatalf("GetWorkingDir() = %q, want %q", got, dir)
	}

	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o750); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := sh.SetWorkingDir(sub); err != nil {
		t.Fatalf("SetWorkingDir: %v", err)
	}
	if got := sh.GetWorkingDir(); got != sub {
		t.Fatalf("GetWorkingDir() = %q, want %q", got, sub)
	}

	missing := filepath.Join(dir, "missing")
	if err := sh.SetWorkingDir(missing); err == nil {
		t.Fatal("SetWorkingDir accepted a missing directory")
	}
	if got := sh.GetWorkingDir(); got != sub {
		t.Fatalf("failed SetWorkingDir changed cwd to %q, want %q", got, sub)
	}
}

func TestEnvironNonInteractiveOverrides(t *testing.T) {
	// Pre-set a few override keys so both the replace and append paths run.
	t.Setenv("CI", "0")
	t.Setenv("PAGER", "less")
	t.Setenv("NO_COLOR", "0")

	env := EnvironNonInteractive()

	for _, kv := range nonInteractiveEnvOverrides {
		prefix := kv.key + "="
		count := 0
		for _, entry := range env {
			if !strings.HasPrefix(entry, prefix) {
				continue
			}
			count++
			if entry != prefix+kv.value {
				t.Fatalf("%s = %q, want %q", kv.key, entry, prefix+kv.value)
			}
		}
		if count != 1 {
			t.Fatalf("%s appears %d times, want exactly once", kv.key, count)
		}
	}

	// The deprecated alias must still return a usable environment.
	alias := EnvironWithNoPager()
	if !containsString(alias, "PAGER=cat") {
		t.Fatalf("EnvironWithNoPager() = %v, want PAGER=cat", alias)
	}
}

func TestCommandsBlocker(t *testing.T) {
	block := CommandsBlocker([]string{"rm", "curl"})
	tests := []struct {
		name string
		args []string
		want bool
	}{
		{name: "empty", args: nil, want: false},
		{name: "blocked first", args: []string{"rm", "-rf", "/"}, want: true},
		{name: "blocked second", args: []string{"curl", "example.com"}, want: true},
		{name: "allowed", args: []string{"ls", "-la"}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := block(tt.args); got != tt.want {
				t.Fatalf("blocker(%v) = %v, want %v", tt.args, got, tt.want)
			}
		})
	}
}

func TestShellSetBlockFuncsAndBlockHandler(t *testing.T) {
	sh := NewShell(nil)
	nextCalls := 0
	next := func(context.Context, []string) error {
		nextCalls++
		return nil
	}
	handler := sh.blockHandler()(next)
	ctx := context.Background()

	// No arguments bypasses the block funcs and calls through.
	if err := handler(ctx, nil); err != nil {
		t.Fatalf("handler(nil) = %v", err)
	}

	sh.SetBlockFuncs([]BlockFunc{CommandsBlocker([]string{"rm"})})
	if err := handler(ctx, []string{"echo", "hi"}); err != nil {
		t.Fatalf("handler(echo) = %v", err)
	}
	err := handler(ctx, []string{"rm", "-rf", "/"})
	if err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("handler(rm) = %v, want a security error", err)
	}

	if nextCalls != 2 {
		t.Fatalf("next called %d times, want 2 (nil and allowed only)", nextCalls)
	}
}

// TestShellExecBlocksCommands proves the block middleware is wired into real
// command execution, not just the handler in isolation.
func TestShellExecBlocksCommands(t *testing.T) {
	// Use a path-qualified external command so the interpreter's builtin echo
	// does not bypass the exec-handler middleware.
	echoPath, err := exec.LookPath("echo")
	if err != nil {
		t.Skipf("no external echo available: %v", err)
	}

	sh := NewShell(&Options{BlockFuncs: []BlockFunc{CommandsBlocker([]string{echoPath})}})
	if _, _, err := sh.Exec(context.Background(), echoPath+" blocked"); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("Exec(blocked) = %v, want a security error", err)
	}

	sh.SetBlockFuncs([]BlockFunc{CommandsBlocker([]string{"rm"})})
	stdout, stderr, err := sh.Exec(context.Background(), echoPath+" allowed")
	if err != nil {
		t.Fatalf("Exec(allowed) = %v (stderr %q)", err, stderr)
	}
	if got := strings.TrimSpace(stdout); got != "allowed" {
		t.Fatalf("stdout = %q, want %q", got, "allowed")
	}
}

func TestShellExecErrorBranches(t *testing.T) {
	sh := NewShell(nil)
	ctx := context.Background()

	// Parse failure.
	if _, _, err := sh.Exec(ctx, "if true"); err == nil || !strings.Contains(err.Error(), "could not parse") {
		t.Fatalf("Exec(invalid) = %v, want a parse error", err)
	}

	// Interpreter construction failure: the working directory disappears.
	dir := t.TempDir()
	gone := NewShell(&Options{WorkingDir: dir})
	if err := os.RemoveAll(dir); err != nil {
		t.Fatalf("remove dir: %v", err)
	}
	if _, _, err := gone.Exec(ctx, "echo hi"); err == nil || !strings.Contains(err.Error(), "could not run") {
		t.Fatalf("Exec(removed cwd) = %v, want a construction error", err)
	}

	// A failing command returns its exit status as an error. "false" is a
	// portable interpreter builtin, so no external binary is required.
	if _, _, err := sh.Exec(ctx, "false"); err == nil {
		t.Fatal("Exec(false) = nil, want a non-zero exit error")
	} else if code := ExitCode(err); code != 1 {
		t.Fatalf("ExitCode(false) = %d, want 1", code)
	}
}

func TestIsInterrupt(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil", err: nil, want: false},
		{name: "canceled", err: context.Canceled, want: true},
		{name: "deadline", err: context.DeadlineExceeded, want: true},
		{name: "wrapped canceled", err: fmt.Errorf("run: %w", context.Canceled), want: true},
		{name: "other", err: errors.New("boom"), want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsInterrupt(tt.err); got != tt.want {
				t.Fatalf("IsInterrupt(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}

func TestExitCode(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want int
	}{
		{name: "nil", err: nil, want: 0},
		{name: "exit status", err: interp.ExitStatus(7), want: 7},
		{name: "new exit status", err: interp.NewExitStatus(3), want: 3},
		{name: "wrapped exit status", err: fmt.Errorf("command: %w", interp.NewExitStatus(4)), want: 4},
		{name: "other error", err: errors.New("boom"), want: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ExitCode(tt.err); got != tt.want {
				t.Fatalf("ExitCode(%v) = %d, want %d", tt.err, got, tt.want)
			}
		})
	}
}

func TestNoopLoggerInfoPersist(t *testing.T) {
	var lg Logger = noopLogger{}
	lg.InfoPersist("command finished", "command", "true", "err", nil)

	sh := NewShell(nil)
	if sh.logger == nil {
		t.Fatal("NewShell(nil) should install the noop logger")
	}
}

func TestShellExecHandlersCoreUtilsToggle(t *testing.T) {
	old := useGoCoreUtils
	t.Cleanup(func() { useGoCoreUtils = old })

	sh := NewShell(nil)

	useGoCoreUtils = false
	if got := len(sh.execHandlers()); got != 1 {
		t.Fatalf("execHandlers() = %d, want only the block handler", got)
	}

	useGoCoreUtils = true
	if got := len(sh.execHandlers()); got != 2 {
		t.Fatalf("execHandlers() = %d, want the block handler plus coreutils", got)
	}
}
