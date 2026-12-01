# Benchmark baseline and nightly comparison

`.github/workflows/bench.yml` runs the benchmarks in `agent/engine`,
`session/queue`, and `pkg/eventbus` every night, compares them with
`bench/testdata/baseline.txt` via `benchstat`, and fails the nightly job when a
benchmark regresses by more than 5%. It is deliberately not a pull-request
gate.

## Baseline provenance

`bench/testdata/baseline.txt` was captured on 2026-12-01 from `opt/p9-release`
(`ba23c9b`) with:

```sh
GOMAXPROCS=4 go test -run '^$' -bench . -benchmem -count=6 \
  ./agent/engine ./session/queue ./pkg/eventbus
```

Host: Apple M6 (darwin/arm64), Go 1.27.4. The file records this fingerprint in
`# baseline-*` comment lines; `scripts/benchcheck` reads them and treats the
comparison as advisory (warning, exit 2) whenever GOOS, GOARCH, Go version, or
GOMAXPROCS differ. The nightly runner is ubuntu-latest/amd64 with Go 1.26.11,
so the committed seed currently yields advisories until it is re-seeded.

## Re-seeding on a CI runner

Wall-clock numbers must come from the environment that will compare them.

1. Run the **Benchmarks** workflow manually with `update_baseline=true`
   (Actions → Benchmarks → Run workflow).
2. Download the `bench-baseline` artifact. It already carries the
   `# baseline-goos/goarch/go/gomaxprocs` fingerprint header generated on the
   runner.
3. Review the run, then commit the artifact as `bench/testdata/baseline.txt`.

Re-seed whenever the runner CPU class or image, the Go version, GOMAXPROCS, or
the benchmark set changes. Otherwise the comparison measures the machine, not
the code.

## Local comparison

```sh
GOMAXPROCS=4 go test -run '^$' -bench . -benchmem -count=6 \
  ./agent/engine ./session/queue ./pkg/eventbus >bench-current.txt
go install golang.org/x/perf/cmd/benchstat@v0.0.0-20261117185222-4febdb082b2c
benchstat -format csv bench/testdata/baseline.txt bench-current.txt >benchstat.csv
benchstat bench/testdata/baseline.txt bench-current.txt
go run ./scripts/benchcheck -baseline bench/testdata/baseline.txt \
  -current bench-current.txt -csv benchstat.csv -threshold 5 \
  -go-version "$(go env GOVERSION)" -gomaxprocs 4
```

Exit codes: `0` no regression, `1` regression above the threshold, `2`
environment mismatch (advisory), `3` usage or parse error.

## Notes

- Numbers from different machines, Go versions, or GOMAXPROCS are not
  comparable; the fingerprint check exists to make that explicit.
- `scripts/benchcheck` gates `sec/op` and `B/op`. `allocs/op` is integer-valued
  and jumps between 0/1 for small changes, so it is reported by `benchstat`
  but not used for pass/fail.
- The baseline is a fixed reference, not a continuously updated rolling
  window: updating it is a deliberate, reviewed change.
