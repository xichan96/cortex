// Command benchcheck inspects a `benchstat -format csv` comparison between
// bench/testdata/baseline.txt and a fresh benchmark run, and reports
// regressions above a percentage threshold.
//
// It exists because parsing benchstat's human-readable table is brittle. The
// CSV table has one row per benchmark and metric; the "vs base" column carries
// the signed percentage change that the nightly workflow gates on.
//
// Environment handling: benchmarks are only comparable when the recorded
// GOOS/GOARCH/Go version/GOMAXPROCS match. The baseline file records its
// environment in comment lines (see bench/testdata/baseline.txt); when the
// current runner differs, regressions are reported as advisories (exit 2)
// instead of failures so a stale seed baseline cannot turn the nightly job red.
//
// Usage:
//
//	go run ./scripts/benchcheck \
//	  -baseline bench/testdata/baseline.txt \
//	  -current bench-current.txt \
//	  -csv benchstat.csv \
//	  -threshold 5 \
//	  -go-version "$(go env GOVERSION)" \
//	  -gomaxprocs 4
//
// Exit codes: 0 ok, 1 regression above threshold, 2 environment mismatch
// (advisory), 3 usage/parse error.
package main

import (
	"bufio"
	"encoding/csv"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

const (
	exitOK          = 0
	exitRegression  = 1
	exitAdvisory    = 2
	exitUsageOrData = 3
)

// fingerprint is the benchmark environment. An empty field means "unknown".
type fingerprint struct {
	goos       string
	goarch     string
	goVersion  string
	goMaxProcs int
}

// finding is one benchmark/metric percentage change.
type finding struct {
	benchmark string
	metric    string
	change    float64
}

var percentRE = regexp.MustCompile(`^([+-])([0-9]+(?:\.[0-9]+)?)%$`)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// outf and outln write human-readable output. Write errors on stdout/stderr
// are not actionable for a reporting CLI, so they are intentionally dropped
// (and centralised here instead of scattered over every format call).
func outf(w io.Writer, format string, args ...any) {
	_, _ = io.WriteString(w, fmt.Sprintf(format, args...))
}

func outln(w io.Writer, args ...any) {
	_, _ = io.WriteString(w, fmt.Sprintln(args...))
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("benchcheck", flag.ContinueOnError)
	fs.SetOutput(stderr)

	baselinePath := fs.String("baseline", "", "baseline benchmark output (bench/testdata/baseline.txt)")
	currentPath := fs.String("current", "", "current benchmark output")
	csvPath := fs.String("csv", "", "benchstat -format csv output comparing baseline and current")
	threshold := fs.Float64("threshold", 5, "regression threshold in percent")
	goVersion := fs.String("go-version", "", "current Go version (e.g. go1.26.11); compared with the baseline header")
	goMaxProcs := fs.Int("gomaxprocs", 0, "current GOMAXPROCS; compared with the baseline header")

	if err := fs.Parse(args); err != nil {
		return exitUsageOrData
	}
	if *baselinePath == "" || *currentPath == "" || *csvPath == "" {
		outln(stderr, "benchcheck: -baseline, -current and -csv are required")
		return exitUsageOrData
	}

	baseFP, err := readBaselineFingerprint(*baselinePath)
	if err != nil {
		outf(stderr, "benchcheck: read baseline: %v\n", err)
		return exitUsageOrData
	}
	curFP, err := readBenchmarkFingerprint(*currentPath)
	if err != nil {
		outf(stderr, "benchcheck: read current results: %v\n", err)
		return exitUsageOrData
	}
	curFP.goVersion = *goVersion
	curFP.goMaxProcs = *goMaxProcs

	rows, err := readBenchstatCSV(*csvPath)
	if err != nil {
		outf(stderr, "benchcheck: read benchstat csv: %v\n", err)
		return exitUsageOrData
	}

	mismatches := compareFingerprints(baseFP, curFP)
	reportEnvironment(stdout, baseFP, curFP, mismatches)
	regressions, missing := evaluate(rows, *threshold)
	return reportExit(stdout, mismatches, regressions, missing, *threshold)
}

func reportEnvironment(stdout io.Writer, base, cur fingerprint, mismatches []string) {
	outf(stdout, "[bench] baseline: %s\n", formatFingerprint(base))
	outf(stdout, "[bench] current:  %s\n", formatFingerprint(cur))
	for _, m := range mismatches {
		outf(stdout, "[bench] environment mismatch: %s\n", m)
	}
	if len(mismatches) > 0 {
		outln(stdout, "[bench] comparison is advisory until the baseline is re-seeded on this runner (see bench/README.md)")
	}
}

func reportExit(stdout io.Writer, mismatches []string, regressions []finding, missing []string, threshold float64) int {
	for _, f := range regressions {
		outf(stdout, "[bench] regression: %s %s %+.2f%% (threshold %.2f%%)\n", f.benchmark, f.metric, f.change, threshold)
	}
	for _, name := range missing {
		outf(stdout, "[bench] warning: %s has no comparable result in both runs\n", name)
	}

	switch {
	case len(regressions) > 0 && len(mismatches) > 0:
		outf(stdout, "[bench] %d regression(s) above %.2f%% (advisory: environment differs)\n", len(regressions), threshold)
		return exitAdvisory
	case len(regressions) > 0:
		outf(stdout, "[bench] %d regression(s) above %.2f%%\n", len(regressions), threshold)
		return exitRegression
	case len(mismatches) > 0:
		return exitAdvisory
	default:
		outf(stdout, "[bench] no regression above %.2f%%\n", threshold)
		return exitOK
	}
}

// readBaselineFingerprint reads the "# baseline-*:" comment header written by
// bench/testdata/baseline.txt, falling back to the goos/goarch lines that
// `go test -bench` emits.
func readBaselineFingerprint(path string) (fingerprint, error) {
	f, err := openInput(path)
	if err != nil {
		return fingerprint{}, err
	}
	defer func() { _ = f.Close() }()

	fp := fingerprint{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case strings.HasPrefix(line, "# baseline-goos:"):
			fp.goos = trimValue(line, "# baseline-goos:")
		case strings.HasPrefix(line, "# baseline-goarch:"):
			fp.goarch = trimValue(line, "# baseline-goarch:")
		case strings.HasPrefix(line, "# baseline-go:"):
			fp.goVersion = trimValue(line, "# baseline-go:")
		case strings.HasPrefix(line, "# baseline-gomaxprocs:"):
			if n, err := strconv.Atoi(trimValue(line, "# baseline-gomaxprocs:")); err == nil {
				fp.goMaxProcs = n
			}
		case strings.HasPrefix(line, "goos:"):
			if fp.goos == "" {
				fp.goos = trimValue(line, "goos:")
			}
		case strings.HasPrefix(line, "goarch:"):
			if fp.goarch == "" {
				fp.goarch = trimValue(line, "goarch:")
			}
		}
	}
	return fp, sc.Err()
}

func trimValue(line, prefix string) string {
	return strings.TrimSpace(strings.TrimPrefix(line, prefix))
}

// readBenchmarkFingerprint reads the goos/goarch header from a `go test -bench`
// output file.
func readBenchmarkFingerprint(path string) (fingerprint, error) {
	f, err := openInput(path)
	if err != nil {
		return fingerprint{}, err
	}
	defer func() { _ = f.Close() }()

	fp := fingerprint{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case strings.HasPrefix(line, "goos:"):
			fp.goos = trimValue(line, "goos:")
		case strings.HasPrefix(line, "goarch:"):
			fp.goarch = trimValue(line, "goarch:")
		}
	}
	return fp, sc.Err()
}

// openInput opens an operator-supplied benchmark file. The paths come from
// workflow flags, never from untrusted network input.
func openInput(path string) (*os.File, error) {
	return os.Open(path) //nolint:gosec // G304: operator-supplied benchmark path.
}

func compareFingerprints(base, cur fingerprint) []string {
	var out []string
	if base.goos != "" && cur.goos != "" && base.goos != cur.goos {
		out = append(out, fmt.Sprintf("GOOS %s != %s", base.goos, cur.goos))
	}
	if base.goarch != "" && cur.goarch != "" && base.goarch != cur.goarch {
		out = append(out, fmt.Sprintf("GOARCH %s != %s", base.goarch, cur.goarch))
	}
	if base.goVersion != "" && cur.goVersion != "" && base.goVersion != cur.goVersion {
		out = append(out, fmt.Sprintf("Go %s != %s", base.goVersion, cur.goVersion))
	}
	if base.goMaxProcs != 0 && cur.goMaxProcs != 0 && base.goMaxProcs != cur.goMaxProcs {
		out = append(out, fmt.Sprintf("GOMAXPROCS %d != %d", base.goMaxProcs, cur.goMaxProcs))
	}
	return out
}

func formatFingerprint(fp fingerprint) string {
	parts := make([]string, 0, 4)
	if fp.goos != "" || fp.goarch != "" {
		parts = append(parts, strings.TrimSpace(fp.goos+"/"+fp.goarch))
	}
	if fp.goVersion != "" {
		parts = append(parts, fp.goVersion)
	}
	if fp.goMaxProcs != 0 {
		parts = append(parts, fmt.Sprintf("GOMAXPROCS=%d", fp.goMaxProcs))
	}
	if len(parts) == 0 {
		return "(unknown)"
	}
	return strings.Join(parts, " ")
}

// csvRow is the subset of a benchstat CSV row that benchcheck needs.
type csvRow struct {
	benchmark  string
	metric     string
	baseValue  string
	curValue   string
	comparedTo string
}

// readBenchstatCSV parses `benchstat -format csv` output. Rows that are not
// benchmark comparisons (table headers, the leading goos/goarch lines) are
// skipped; a metric is selected by the "vs base" sub-header row.
func readBenchstatCSV(path string) ([]csvRow, error) {
	f, err := openInput(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	r := csv.NewReader(f)
	r.FieldsPerRecord = -1
	r.TrimLeadingSpace = true

	var rows []csvRow
	metric := ""
	for {
		rec, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if len(rec) < 6 {
			continue
		}
		// Sub-header: ",sec/op,CI,sec/op,CI,vs base,P".
		if rec[5] == "vs base" && isMetric(rec[1]) {
			metric = rec[1]
			continue
		}
		if metric == "" || rec[0] == "" || rec[0] == "geomean" {
			continue
		}
		rows = append(rows, csvRow{
			benchmark:  rec[0],
			metric:     metric,
			baseValue:  rec[1],
			curValue:   rec[3],
			comparedTo: rec[5],
		})
	}
	return rows, nil
}

func isMetric(s string) bool {
	return s == "sec/op" || s == "B/op" || s == "allocs/op"
}

// evaluate returns regressions over threshold and benchmarks that lack a value
// in one of the two runs. Allocation counts are integer-quantized and noisy at
// small deltas, so only time and bytes per op are gated; a change in allocs/op
// still surfaces through B/op and sec/op in practice.
func evaluate(rows []csvRow, threshold float64) (regressions []finding, missing []string) {
	seen := make(map[string]bool)
	for _, row := range rows {
		if row.metric == "allocs/op" {
			continue
		}
		if row.curValue == "" || row.baseValue == "" || row.comparedTo == "" || row.comparedTo == "?" {
			if !seen[row.benchmark] {
				seen[row.benchmark] = true
				missing = append(missing, row.benchmark)
			}
			continue
		}
		m := percentRE.FindStringSubmatch(row.comparedTo)
		if m == nil {
			continue // "~" (no significant change) and other markers.
		}
		value, err := strconv.ParseFloat(m[2], 64)
		if err != nil {
			continue
		}
		if m[1] == "-" {
			continue // Faster is not a regression.
		}
		if value > threshold {
			regressions = append(regressions, finding{
				benchmark: row.benchmark,
				metric:    row.metric,
				change:    value,
			})
		}
	}
	sort.Strings(missing)
	return regressions, missing
}
