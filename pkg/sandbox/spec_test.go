package sandbox_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/xichan96/cortex/pkg/sandbox"
)

// TestRunRejectsInvalidSpecs is the table form of the spec validation contract:
// every rejected input must map to a sentinel callers can test with errors.Is.
func TestRunRejectsInvalidSpecs(t *testing.T) {
	requireShell(t)
	root := t.TempDir()
	sb := newHost(t, sandbox.HostOptions{Root: root})

	tests := []struct {
		name string
		spec sandbox.ExecSpec
		want error
	}{
		{
			name: "empty command",
			spec: sandbox.ExecSpec{},
			want: sandbox.ErrInvalidSpec,
		},
		{
			name: "NUL in command",
			spec: sandbox.ExecSpec{Command: "ec\x00ho"},
			want: sandbox.ErrInvalidSpec,
		},
		{
			name: "negative timeout",
			spec: sandbox.ExecSpec{Command: "echo", Timeout: -time.Second},
			want: sandbox.ErrInvalidSpec,
		},
		{
			name: "env name with equals",
			spec: sandbox.ExecSpec{Command: "echo", Env: map[string]string{"A=B": "x"}},
			want: sandbox.ErrInvalidSpec,
		},
		{
			name: "empty env name",
			spec: sandbox.ExecSpec{Command: "echo", Env: map[string]string{"": "x"}},
			want: sandbox.ErrInvalidSpec,
		},
		{
			name: "NUL in env value",
			spec: sandbox.ExecSpec{Command: "echo", Env: map[string]string{"A": "x\x00y"}},
			want: sandbox.ErrInvalidSpec,
		},
		{
			name: "escaping working directory",
			spec: sandbox.ExecSpec{Command: "echo", Dir: filepath.Join("..", "escape")},
			want: sandbox.ErrPathEscape,
		},
		{
			name: "absolute working directory outside root",
			spec: sandbox.ExecSpec{Command: "echo", Dir: t.TempDir()},
			want: sandbox.ErrPathEscape,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := sb.Run(context.Background(), tc.spec)
			if !errors.Is(err, tc.want) {
				t.Fatalf("Run(%+v) err = %v, want %v", tc.spec, err, tc.want)
			}
		})
	}
}

// TestFileOperationsRejectInvalidPaths covers the path validation shared by all
// file helpers on the host backend.
func TestFileOperationsRejectInvalidPaths(t *testing.T) {
	root := t.TempDir()
	sb := newHost(t, sandbox.HostOptions{Root: root})
	ctx := context.Background()
	outside := filepath.Join(t.TempDir(), "outside.txt")

	ops := []struct {
		name string
		call func(string) error
	}{
		{"ReadFile", func(p string) error { _, err := sb.ReadFile(ctx, p); return err }},
		{"WriteFile", func(p string) error { return sb.WriteFile(ctx, p, []byte("x"), 0o644) }},
		{"Stat", func(p string) error { _, err := sb.Stat(ctx, p); return err }},
		{"ReadDir", func(p string) error { _, err := sb.ReadDir(ctx, p); return err }},
	}
	paths := []struct {
		name string
		path string
		want error
	}{
		{"NUL byte", "a\x00b", sandbox.ErrInvalidSpec},
		{"parent traversal", filepath.Join("..", "escape.txt"), sandbox.ErrPathEscape},
		{"nested traversal", filepath.Join("sub", "..", "..", "escape.txt"), sandbox.ErrPathEscape},
		{"absolute outside root", outside, sandbox.ErrPathEscape},
	}

	for _, op := range ops {
		for _, p := range paths {
			t.Run(op.name+"/"+p.name, func(t *testing.T) {
				if err := op.call(p.path); !errors.Is(err, p.want) {
					t.Fatalf("%s(%q) err = %v, want %v", op.name, p.path, err, p.want)
				}
			})
		}
	}
}

func TestRunNilContextUsesBackground(t *testing.T) {
	requireShell(t)
	sb := newHost(t, sandbox.HostOptions{})
	res, err := sb.Run(nil, sandbox.ExecSpec{Command: "echo", Args: []string{"ok"}})
	if err != nil {
		t.Fatalf("Run with nil context: %v", err)
	}
	if got := string(res.Stdout); got != "ok\n" {
		t.Fatalf("Stdout = %q, want %q", got, "ok\n")
	}
}

// TestRunCancelAfterStart cancels a running process explicitly (not through a
// deadline) and asserts both sentinels are reachable.
func TestRunCancelAfterStart(t *testing.T) {
	requireShell(t)
	sb := newHost(t, sandbox.HostOptions{})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()

	started := time.Now()
	_, err := sb.Run(ctx, sandbox.ExecSpec{
		Command: "sh",
		Args:    []string{"-c", "sleep 5"},
	})
	if !errors.Is(err, sandbox.ErrCanceled) {
		t.Fatalf("err = %v, want ErrCanceled", err)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want to wrap context.Canceled", err)
	}
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Fatalf("Run took %v, cancellation did not take effect", elapsed)
	}
}

func TestRunTimeoutAndCancelAreDistinct(t *testing.T) {
	requireShell(t)
	sb := newHost(t, sandbox.HostOptions{})

	_, timeoutErr := sb.Run(context.Background(), sandbox.ExecSpec{
		Command: "sh",
		Args:    []string{"-c", "sleep 5"},
		Timeout: 50 * time.Millisecond,
	})
	if !errors.Is(timeoutErr, sandbox.ErrTimeout) {
		t.Fatalf("timeout err = %v, want ErrTimeout", timeoutErr)
	}
	if errors.Is(timeoutErr, sandbox.ErrCanceled) {
		t.Fatalf("timeout err = %v, must not be ErrCanceled", timeoutErr)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, cancelErr := sb.Run(ctx, sandbox.ExecSpec{Command: "echo"})
	if !errors.Is(cancelErr, sandbox.ErrCanceled) {
		t.Fatalf("cancel err = %v, want ErrCanceled", cancelErr)
	}
	if errors.Is(cancelErr, sandbox.ErrTimeout) {
		t.Fatalf("cancel err = %v, must not be ErrTimeout", cancelErr)
	}
}
