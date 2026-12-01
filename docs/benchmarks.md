# Benchmarks

The concurrency-sensitive packages ship Go benchmarks driven by fake,
network-free providers. They are intended for local comparison before/after a
change, not as a pull-request gate: wall-clock numbers on shared runners are
too noisy for a stable threshold.

A nightly workflow (`.github/workflows/bench.yml`) compares the same benchmarks
with `bench/testdata/baseline.txt` using `benchstat` and fails only when the
baseline and the runner have the same environment fingerprint (GOOS, GOARCH,
Go version, GOMAXPROCS) and a benchmark regresses by more than 5%. It does not
run on pull requests. See [bench/README.md](../bench/README.md) for the
baseline's provenance and re-seeding steps.

## Running

```sh
make bench
```

`make bench` runs `go test -run '^$' -bench . -benchmem` for
`./agent/engine`, `./session/queue`, and `./pkg/eventbus`. To run one package:

```sh
go test ./session/queue -run '^$' -bench . -benchmem
```

None of the benchmarks open a socket. The engine benchmarks replay a fixed
stream from an in-process fake provider; the compaction benchmark uses a
deterministic summary generator.

## What is measured

| Package | Benchmark | Scope |
| --- | --- | --- |
| `agent/engine` | `BenchmarkExecuteStreamSingleTurn` | prepare messages + 16 streamed chunks + drain, one turn |
| `agent/engine` | `BenchmarkToolScheduling/parallel_reads` | 8 concurrency-safe tool calls in one layer |
| `agent/engine` | `BenchmarkToolScheduling/serial_barrier` | 8 mutating tool calls (barrier → serial) |
| `agent/engine` | `BenchmarkCompaction/legacy_tail_trim` | legacy tail-only budget trim over 200 messages |
| `agent/engine` | `BenchmarkCompaction/prefix_compaction` | three-phase head/summary/tail compaction |
| `session/queue` | `BenchmarkEnqueue/{single,batch16}/{High,Normal,Low}` | enqueue per priority tier |
| `session/queue` | `BenchmarkComplete/{single,batch16}` | completion accounting |
| `pkg/eventbus` | `BenchmarkEmitSync/handlers=N` | synchronous dispatch to N handlers |
| `pkg/eventbus` | `BenchmarkEmitAsync/handlers=N` | async dispatch (+ `WaitAsync`) to N handlers |

The engine singleton uses a default token bucket (10 burst, 10/s). The
single-turn benchmark clears it, otherwise most iterations would wait ~100ms
for a token and hide the streaming cost.

## Comparing runs with benchstat

```sh
go test ./agent/engine -run '^$' -bench . -benchmem -count=10 > old.txt
# ... apply the change ...
go test ./agent/engine -run '^$' -bench . -benchmem -count=10 > new.txt
go run golang.org/x/perf/cmd/benchstat@latest old.txt new.txt
```

Use `-count=10` (or more) and compare medians; a single run is not enough to
call a regression. Report the machine/Go version alongside any numbers.

## Reference run

Indicative numbers from an Apple M6 (arm64), Go 1.27.4, one local run
(`-benchtime=1s`). Treat them as rough magnitudes only.

```
BenchmarkExecuteStreamSingleTurn-12         111382     9074 ns/op   15451 B/op    79 allocs/op
BenchmarkToolScheduling/parallel_reads-12    76530    15722 ns/op   22418 B/op   244 allocs/op
BenchmarkToolScheduling/serial_barrier-12    69259    17234 ns/op   20064 B/op   230 allocs/op
BenchmarkCompaction/legacy_tail_trim-12    1706569      700 ns/op       0 B/op     0 allocs/op
BenchmarkCompaction/prefix_compaction-12    220759     6661 ns/op   29568 B/op     6 allocs/op
```

Queue and event bus reference numbers are in the PR description; they vary the
same way with host load.
