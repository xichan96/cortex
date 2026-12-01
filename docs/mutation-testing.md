# Mutation testing

`scripts/mutation.sh` runs [go-mutesting](https://github.com/avito-tech/go-mutesting)
over the concurrency-sensitive packages:

- `agent/engine`
- `session/queue`
- `pkg/sandbox`

Mutation testing is a reporting tool here, not a merge gate. The script exits
non-zero only when the tool itself fails; surviving mutants are recorded for
follow-up. Full runs are slow (every mutant runs the package tests), so start
with a `--match` filter.

## Install

The tool has no tagged releases; install the pinned build:

```sh
go install github.com/avito-tech/go-mutesting/cmd/go-mutesting@v0.0.0-20261002081621-9ce5f731e321
```

The script finds `go-mutesting` on `PATH` or in `$(go env GOPATH)/bin`.

## Usage

```sh
# Full run (slow) over the default packages.
scripts/mutation.sh

# Bounded first run: only functions whose name matches a regex.
scripts/mutation.sh --match 'Push|Pop' session/queue

# Custom timeout/report directory.
scripts/mutation.sh --timeout 120 --out /tmp/mutation pkg/sandbox

# Print the commands without running anything.
scripts/mutation.sh --dry-run
```

Per package, the report directory (`reports/mutation` by default, gitignored)
contains:

| File | Contents |
| --- | --- |
| `<pkg>.log` | full go-mutesting output, including the mutation score |
| `<pkg>.report.json` | structured report (killed/escaped/timeout) |
| `<pkg>.survivors.txt` | one `FAIL` line per surviving mutant |

The script prints the report directory as `[mutation] report dir: ...`.

## Why the GOPATH shim

go-mutesting type-checks one file at a time through `go/build`, which does not
understand modules. Outside `GOPATH` it falls back to a single-file package, so
a file that references a sibling's type (`pkg/sandbox/dir.go` uses `FileInfo`
from `sandbox.go`) fails to compile and yields zero mutants. The script therefore
runs the tool through a temporary `$GOPATH/src/github.com/xichan96/cortex`
symlink, which makes `go/build` resolve the real import path. The shim is
removed on exit and `GOMODCACHE` is preserved so nothing is re-downloaded.

## Short run recorded 2026-12-01

Local bounded runs on macOS/arm64, Go 1.27.4, from `opt/p9-release` (`ba23c9b`):

| Package | `--match` | Mutants | Killed | Survived | MSI |
| --- | --- | --- | --- | --- | --- |
| `agent/engine` | `trimMessagesForOverflow` | 29 | 12 | 17 | 0.41 |
| `session/queue` | `normalizePriority\|DefaultConfig` | 12 | 5 | 7 | 0.42 |
| `pkg/sandbox` | `ReadDir\|fileInfoFromOS` | 8 | 3 | 5 | 0.38 |

Survivor themes (full diffs in the generated reports):

- `agent/engine` (`llm_retry.go`): the system-message trimming loop is not
  exercised for boundary cases (`keep <= 0`, `len(rest) <= keep`, empty input),
  and the removed early-return branches still pass the suite.
- `session/queue` (`DefaultConfig`): default field values (`MaxSize`,
  `MaxPending`, `Timeout`) are not asserted by tests; arithmetic/number
  mutations of the constants survive.
- `pkg/sandbox` (`ReadDir`): error-return branches for `ctx.Err()`,
  `resolve`, and `checkReal` are not asserted (statement/return removal
  survives), and `continue` vs `break` on an unreadable entry is not
  distinguished.

These are test-quality gaps, not confirmed production defects. Track them as
follow-up work; adding assertions to the existing tests should kill most of the
survivors without changing production code.

## CI

Mutation testing is not wired into CI: a full run takes far longer than the
normal gate, and the score is a trend, not a pass/fail criterion. Run it before
large refactors of the three packages and compare scores locally or in an
ad-hoc job.
