package runtime

import (
	"context"
	"runtime"
	"testing"

	"github.com/xichan96/cortex/pkg/shell"
)

// requireSleep skips tests whose long-running job uses the external sleep
// utility, which is not part of the POSIX shell emulation and does not exist
// on Windows.
func requireSleep(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("sleep is not available on Windows")
	}
}

func startBackground(t *testing.T, ctx context.Context, command string) string {
	t.Helper()
	tool := NewCommandTool(t.TempDir())
	res, err := tool.Execute(ctx, map[string]interface{}{
		"command":    command,
		"background": true,
	})
	if err != nil {
		t.Fatalf("background command: %v", err)
	}
	m, ok := res.(map[string]interface{})
	if !ok {
		t.Fatalf("unexpected result type %T", res)
	}
	shellID, _ := m["shell_id"].(string)
	if shellID == "" {
		t.Fatalf("result has no shell_id: %v", m)
	}
	return shellID
}

// TestBackgroundToolsUseContextManager verifies the runtime tools resolve the
// per-session manager from the context: command starts the job there, and
// job_output/job_kill address the same manager. Before this, all three shared
// one process-wide manager, leaking jobs across sessions.
func TestBackgroundToolsUseContextManager(t *testing.T) {
	requireSleep(t)
	mgr := shell.NewBackgroundShellManager()
	ctx := shell.WithBackgroundShellManager(context.Background(), mgr)
	t.Cleanup(func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), shell.DefaultBackgroundCloseTimeout)
		defer cancel()
		_ = mgr.Close(closeCtx)
	})

	shellID := startBackground(t, ctx, "sleep 30")
	if _, ok := mgr.Get(shellID); !ok {
		t.Fatal("job should be registered on the context manager")
	}
	if _, ok := defaultBgManager.Get(shellID); ok {
		t.Fatal("job must not leak into the process-wide manager")
	}

	out, err := NewJobOutputTool().Execute(ctx, map[string]interface{}{"shell_id": shellID})
	if err != nil {
		t.Fatalf("job_output: %v", err)
	}
	if status := out.(map[string]interface{})["status"]; status != "running" {
		t.Fatalf("status = %v, want running", status)
	}

	if _, err := NewJobKillTool().Execute(ctx, map[string]interface{}{"shell_id": shellID}); err != nil {
		t.Fatalf("job_kill: %v", err)
	}
	if _, ok := mgr.Get(shellID); ok {
		t.Fatal("job should be gone from the manager after kill")
	}
}

// TestBackgroundToolsIsolateSessions verifies job_output cannot see a shell
// started by a different session (different manager on the context).
func TestBackgroundToolsIsolateSessions(t *testing.T) {
	requireSleep(t)
	sessionA := shell.NewBackgroundShellManager()
	sessionB := shell.NewBackgroundShellManager()
	t.Cleanup(func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), shell.DefaultBackgroundCloseTimeout)
		defer cancel()
		_ = sessionA.Close(closeCtx)
		_ = sessionB.Close(closeCtx)
	})

	ctxA := shell.WithBackgroundShellManager(context.Background(), sessionA)
	ctxB := shell.WithBackgroundShellManager(context.Background(), sessionB)

	shellID := startBackground(t, ctxA, "sleep 30")

	if _, err := NewJobOutputTool().Execute(ctxB, map[string]interface{}{"shell_id": shellID}); err == nil {
		t.Fatal("session B must not read session A's background job")
	}
	if _, err := NewJobKillTool().Execute(ctxB, map[string]interface{}{"shell_id": shellID}); err == nil {
		t.Fatal("session B must not kill session A's background job")
	}
	if _, ok := sessionA.Get(shellID); !ok {
		t.Fatal("session A's job should still be alive")
	}
}

// TestBackgroundToolsFallbackManager keeps the pre-existing behavior for tool
// calls without a session context: they use the package-wide manager.
func TestBackgroundToolsFallbackManager(t *testing.T) {
	requireSleep(t)
	shellID := startBackground(t, context.Background(), "sleep 30")
	t.Cleanup(func() { _ = defaultBgManager.Kill(shellID) })

	if _, ok := defaultBgManager.Get(shellID); !ok {
		t.Fatal("job should be registered on the fallback manager")
	}
	if _, err := NewJobKillTool().Execute(context.Background(), map[string]interface{}{"shell_id": shellID}); err != nil {
		t.Fatalf("job_kill: %v", err)
	}
}
