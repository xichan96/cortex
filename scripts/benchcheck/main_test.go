package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testBaseline = `# baseline-goos: darwin
# baseline-goarch: arm64
# baseline-go: go1.26.11
# baseline-gomaxprocs: 4
goos: darwin
goarch: arm64
BenchmarkSlow-4   1000   1000 ns/op   100 B/op   1 allocs/op
`

const testCurrent = `goos: darwin
goarch: arm64
BenchmarkSlow-4   1000   1100 ns/op   100 B/op   1 allocs/op
`

const testCSV = `,baseline#0,,current#1,,,
,sec/op,CI,sec/op,CI,vs base,P
BenchmarkSlow-4,1e-06,1%,1.1e-06,1%,+10.00%,p=0.001 n=6

,baseline#0,,current#1,,,
,B/op,CI,B/op,CI,vs base,P
BenchmarkSlow-4,100,0%,100,0%,~,
`

func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
	return path
}

func runCheck(t *testing.T, baseline, current, csvBody string, args ...string) (int, string, string) {
	t.Helper()
	dir := t.TempDir()
	basePath := writeFile(t, dir, "baseline.txt", baseline)
	curPath := writeFile(t, dir, "current.txt", current)
	csvPath := writeFile(t, dir, "benchstat.csv", csvBody)

	baseArgs := []string{
		"-baseline", basePath,
		"-current", curPath,
		"-csv", csvPath,
	}
	var stdout, stderr bytes.Buffer
	code := run(append(baseArgs, args...), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func TestRunDetectsRegression(t *testing.T) {
	code, out, _ := runCheck(t, testBaseline, testCurrent, testCSV,
		"-threshold", "5", "-go-version", "go1.26.11", "-gomaxprocs", "4")
	if code != exitRegression {
		t.Fatalf("exit = %d, want %d; output:\n%s", code, exitRegression, out)
	}
	if !strings.Contains(out, "regression: BenchmarkSlow-4 sec/op +10.00%") {
		t.Fatalf("missing regression line in output:\n%s", out)
	}
	if strings.Contains(out, "environment mismatch") {
		t.Fatalf("unexpected environment mismatch:\n%s", out)
	}
}

func TestRunEnvironmentMismatchIsAdvisory(t *testing.T) {
	current := strings.Replace(testCurrent, "goarch: arm64", "goarch: amd64", 1)
	code, out, _ := runCheck(t, testBaseline, current, testCSV,
		"-threshold", "5", "-go-version", "go1.26.11", "-gomaxprocs", "4")
	if code != exitAdvisory {
		t.Fatalf("exit = %d, want %d; output:\n%s", code, exitAdvisory, out)
	}
	if !strings.Contains(out, "GOARCH arm64 != amd64") {
		t.Fatalf("missing GOARCH mismatch in output:\n%s", out)
	}
	if !strings.Contains(out, "advisory") {
		t.Fatalf("missing advisory note in output:\n%s", out)
	}
}

func TestRunGoVersionMismatchIsAdvisory(t *testing.T) {
	code, out, _ := runCheck(t, testBaseline, testCurrent, testCSV,
		"-threshold", "5", "-go-version", "go1.27.4", "-gomaxprocs", "4")
	if code != exitAdvisory {
		t.Fatalf("exit = %d, want %d; output:\n%s", code, exitAdvisory, out)
	}
	if !strings.Contains(out, "Go go1.26.11 != go1.27.4") {
		t.Fatalf("missing Go version mismatch in output:\n%s", out)
	}
}

func TestRunIgnoresSmallNegativeAndAllocChanges(t *testing.T) {
	csvBody := `,baseline#0,,current#1,,,
,sec/op,CI,sec/op,CI,vs base,P
BenchmarkSmall-4,1e-06,1%,1.03e-06,1%,+3.00%,p=0.1 n=6
BenchmarkFaster-4,1e-06,1%,0.9e-06,1%,-10.00%,p=0.001 n=6
BenchmarkNoise-4,1e-06,1%,1.01e-06,1%,~,
geomean,1e-06,,1.02e-06,,+20.00%,

,current#1,,baseline#0,,,
,allocs/op,CI,allocs/op,CI,vs base,P
BenchmarkSlow-4,1,0%,2,0%,+100.00%,p=0.001 n=6
`
	code, out, _ := runCheck(t, testBaseline, testCurrent, csvBody,
		"-threshold", "5", "-go-version", "go1.26.11", "-gomaxprocs", "4")
	if code != exitOK {
		t.Fatalf("exit = %d, want %d; output:\n%s", code, exitOK, out)
	}
	if strings.Contains(out, "regression:") {
		t.Fatalf("unexpected regression in output:\n%s", out)
	}
}

func TestRunReportsMissingBenchmark(t *testing.T) {
	csvBody := `,baseline#0,,current#1,,,
,sec/op,CI,sec/op,CI,vs base,P
BenchmarkGone-4,1e-06,1%,,,-,
`
	code, out, _ := runCheck(t, testBaseline, testCurrent, csvBody,
		"-threshold", "5", "-go-version", "go1.26.11", "-gomaxprocs", "4")
	if code != exitOK {
		t.Fatalf("exit = %d, want %d; output:\n%s", code, exitOK, out)
	}
	if !strings.Contains(out, "BenchmarkGone-4 has no comparable result") {
		t.Fatalf("missing benchmark warning in output:\n%s", out)
	}
}

func TestReadBaselineFingerprintFallsBackToBody(t *testing.T) {
	dir := t.TempDir()
	path := writeFile(t, dir, "baseline.txt", "goos: linux\ngoarch: amd64\n")
	fp, err := readBaselineFingerprint(path)
	if err != nil {
		t.Fatalf("readBaselineFingerprint: %v", err)
	}
	if fp.goos != "linux" || fp.goarch != "amd64" {
		t.Fatalf("fingerprint = %+v, want linux/amd64", fp)
	}
}

func TestRunRequiresInputs(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run(nil, &stdout, &stderr); code != exitUsageOrData {
		t.Fatalf("exit = %d, want %d", code, exitUsageOrData)
	}
	if !strings.Contains(stderr.String(), "required") {
		t.Fatalf("stderr = %q, want usage error", stderr.String())
	}
}

func TestReadBenchstatCSVSkipsNonTableRows(t *testing.T) {
	path := writeFile(t, t.TempDir(), "benchstat.csv", `goos: darwin
goarch: arm64
,base#0,,cur#1,,,
,sec/op,CI,sec/op,CI,vs base,P
BenchmarkX-4,1e-06,1%,1.1e-06,1%,+10.00%,p=0.001 n=6
`)
	rows, err := readBenchstatCSV(path)
	if err != nil {
		t.Fatalf("readBenchstatCSV: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1 (%+v)", len(rows), rows)
	}
	if rows[0].benchmark != "BenchmarkX-4" || rows[0].metric != "sec/op" || rows[0].comparedTo != "+10.00%" {
		t.Fatalf("unexpected row: %+v", rows[0])
	}
}
