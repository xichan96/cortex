package verify

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func intPtr(v int) *int { return &v }

func TestVerifyShell(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("VerifyShell requires a POSIX sh")
	}
	t.Parallel()

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "marker.txt"), []byte("ok"), 0o644); err != nil {
		t.Fatalf("write marker: %v", err)
	}

	tests := []struct {
		name         string
		workDir      string
		command      string
		wantOK       bool
		wantExit     *int
		wantReason   string
		wantContains string
	}{
		{
			name:     "empty command is a no-op success",
			workDir:  dir,
			command:  "   \t\n ",
			wantOK:   true,
			wantExit: nil,
		},
		{
			name:     "successful command ignores output",
			workDir:  dir,
			command:  "echo hello",
			wantOK:   true,
			wantExit: intPtr(0),
		},
		{
			name:       "failing command reports trimmed output",
			workDir:    dir,
			command:    "echo boom >&2; exit 3",
			wantOK:     false,
			wantExit:   intPtr(3),
			wantReason: "boom",
		},
		{
			name:       "failing command without output gets generic reason",
			workDir:    dir,
			command:    "exit 7",
			wantOK:     false,
			wantExit:   intPtr(7),
			wantReason: "command exited with non-zero status",
		},
		{
			name:     "work dir is used",
			workDir:  dir,
			command:  "test -f marker.txt",
			wantOK:   true,
			wantExit: intPtr(0),
		},
		{
			name:     "empty work dir falls back to current directory",
			workDir:  "",
			command:  "true",
			wantOK:   true,
			wantExit: intPtr(0),
		},
		{
			name:       "missing work dir cannot start the process",
			workDir:    filepath.Join(dir, "does-not-exist"),
			command:    "true",
			wantOK:     false,
			wantExit:   intPtr(-1),
			wantReason: "command exited with non-zero status",
		},
		{
			name:         "shell syntax error surfaces stderr",
			workDir:      dir,
			command:      "if",
			wantOK:       false,
			wantExit:     intPtr(2),
			wantContains: "syntax error",
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ok, reason, exit := VerifyShell(context.Background(), tt.workDir, tt.command)
			if ok != tt.wantOK {
				t.Fatalf("ok = %v, want %v (reason %q)", ok, tt.wantOK, reason)
			}
			if tt.wantReason != "" && reason != tt.wantReason {
				t.Fatalf("reason = %q, want %q", reason, tt.wantReason)
			}
			if tt.wantContains != "" && !strings.Contains(strings.ToLower(reason), strings.ToLower(tt.wantContains)) {
				t.Fatalf("reason = %q, want it to contain %q", reason, tt.wantContains)
			}
			switch {
			case tt.wantExit == nil:
				if exit != nil {
					t.Fatalf("exit = %v, want nil", *exit)
				}
			case exit == nil:
				t.Fatalf("exit = nil, want %d", *tt.wantExit)
			case *exit != *tt.wantExit:
				t.Fatalf("exit = %d, want %d", *exit, *tt.wantExit)
			}
		})
	}
}

func TestVerifyShellTimeout(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	start := time.Now()
	ok, reason, exit := VerifyShell(ctx, t.TempDir(), "exec sleep 5")
	if ok {
		t.Fatal("ok = true, want false on timeout")
	}
	if exit == nil || *exit != -1 {
		t.Fatalf("exit = %v, want -1", exit)
	}
	if reason == "" {
		t.Fatal("reason is empty, want a failure explanation")
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("VerifyShell ignored the context deadline, took %s", elapsed)
	}
}

func TestVerifyShellWithCancelledContext(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	ok, _, exit := VerifyShell(ctx, t.TempDir(), "exec sleep 5")
	if ok {
		t.Fatal("ok = true, want false with cancelled context")
	}
	if exit == nil || *exit != -1 {
		t.Fatalf("exit = %v, want -1", exit)
	}
}
