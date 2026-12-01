package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const changelogFixture = `# Changelog

## [Unreleased] — next

### Added

- unreleased work

## [v1.2.3] — 2026-01-02

### Fixed

- exact work

### Removed

- old thing

## [v1.2.2]

- older work
`

func runChangelogSection(t *testing.T, args ...string) (string, string, int) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell script; exercised on unix CI")
	}
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	script := filepath.Join(filepath.Dir(file), "changelog-section.sh")

	cmd := exec.Command("sh", append([]string{script}, args...)...) //nolint:gosec // G204: runs a repository script with test-controlled args.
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

func writeChangelog(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "CHANGELOG.md")
	if err := os.WriteFile(path, []byte(changelogFixture), 0o600); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	return path
}

func TestChangelogSectionExactVersion(t *testing.T) {
	out, errOut, code := runChangelogSection(t, "1.2.3", writeChangelog(t))
	if code != 0 {
		t.Fatalf("exit = %d, stderr:\n%s", code, errOut)
	}
	if !strings.Contains(out, "- exact work") || !strings.Contains(out, "- old thing") {
		t.Fatalf("section body missing entries:\n%s", out)
	}
	if strings.Contains(out, "unreleased work") || strings.Contains(out, "- older work") {
		t.Fatalf("section leaked into neighbours:\n%s", out)
	}
	if errOut != "" {
		t.Fatalf("unexpected stderr:\n%s", errOut)
	}
}

func TestChangelogSectionAcceptsVPrefix(t *testing.T) {
	out, errOut, code := runChangelogSection(t, "v1.2.3", writeChangelog(t))
	if code != 0 {
		t.Fatalf("exit = %d, stderr:\n%s", code, errOut)
	}
	if !strings.Contains(out, "- exact work") {
		t.Fatalf("section body missing entries:\n%s", out)
	}
}

func TestChangelogSectionFallsBackToUnreleased(t *testing.T) {
	out, errOut, code := runChangelogSection(t, "9.9.9", writeChangelog(t))
	if code != 0 {
		t.Fatalf("exit = %d, stderr:\n%s", code, errOut)
	}
	if !strings.Contains(out, "- unreleased work") {
		t.Fatalf("fallback body missing entries:\n%s", out)
	}
	if !strings.Contains(errOut, "falling back to [Unreleased]") {
		t.Fatalf("missing fallback warning:\n%s", errOut)
	}
}

func TestChangelogSectionFailsWhenNoSection(t *testing.T) {
	path := filepath.Join(t.TempDir(), "CHANGELOG.md")
	if err := os.WriteFile(path, []byte("# Changelog\n\nNothing here.\n"), 0o600); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	_, errOut, code := runChangelogSection(t, "1.2.3", path)
	if code == 0 {
		t.Fatalf("exit = 0, want failure; stderr:\n%s", errOut)
	}
}

func TestChangelogSectionMissingFile(t *testing.T) {
	_, errOut, code := runChangelogSection(t, "1.2.3", filepath.Join(t.TempDir(), "missing.md"))
	if code == 0 {
		t.Fatalf("exit = 0, want failure; stderr:\n%s", errOut)
	}
	if !strings.Contains(errOut, "no such changelog") {
		t.Fatalf("missing error message:\n%s", errOut)
	}
}
