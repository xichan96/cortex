package main

import (
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func runMutationScript(t *testing.T, args ...string) (string, string, int) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell script; exercised on unix CI")
	}
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	script := filepath.Join(filepath.Dir(file), "mutation.sh")

	cmd := exec.Command("bash", append([]string{script}, args...)...) //nolint:gosec // G204: runs a repository script with test-controlled args.
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := 0
	if err != nil {
		exitErr, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatalf("run script: %v", err)
		}
		code = exitErr.ExitCode()
	}
	return stdout.String(), stderr.String(), code
}

func TestMutationScriptDryRunDefaults(t *testing.T) {
	stdout, stderr, code := runMutationScript(t, "--dry-run")
	if code != 0 {
		t.Fatalf("exit = %d, stderr:\n%s", code, stderr)
	}
	for _, want := range []string{"agent/engine", "session/queue", "pkg/sandbox", "go-mutesting", "--exec-timeout 60"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("dry-run output missing %q:\n%s", want, stdout)
		}
	}
	if !strings.Contains(stdout, "[mutation] report dir:") {
		t.Fatalf("dry-run output missing report directory:\n%s", stdout)
	}
}

func TestMutationScriptPassesMatchAndPackages(t *testing.T) {
	stdout, stderr, code := runMutationScript(t, "--dry-run", "--match", "Push|Pop", "--timeout", "15", "--out", "/tmp/mutation-test", "pkg/sandbox")
	if code != 0 {
		t.Fatalf("exit = %d, stderr:\n%s", code, stderr)
	}
	for _, want := range []string{"--match Push|Pop", "--exec-timeout 15", "pkg/sandbox"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("dry-run output missing %q:\n%s", want, stdout)
		}
	}
	if strings.Contains(stdout, "agent/engine") {
		t.Fatalf("explicit package list should replace defaults:\n%s", stdout)
	}
}

func TestMutationScriptRejectsUnknownOption(t *testing.T) {
	_, stderr, code := runMutationScript(t, "--nope")
	if code == 0 {
		t.Fatalf("exit = 0, want failure")
	}
	if !strings.Contains(stderr, "unknown option") {
		t.Fatalf("missing usage error:\n%s", stderr)
	}
}
