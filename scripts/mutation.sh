#!/usr/bin/env bash
# mutation.sh runs mutation testing over the concurrency-sensitive packages.
#
# Usage:
#
#   scripts/mutation.sh [options] [package ...]
#
# Options:
#   --match REGEX    Only mutate functions whose name matches REGEX. Use this
#                    for a bounded first run; a full package run is slow.
#   --timeout SECS   Per-mutation exec timeout (default: 60).
#   --out DIR        Report directory (default: reports/mutation).
#   --dry-run        Print the commands without running mutation testing.
#   -h, --help       Show this help.
#
# Packages default to agent/engine, session/queue and pkg/sandbox.
#
# Install go-mutesting (pinned; the project has no tagged releases):
#
#   go install github.com/avito-tech/go-mutesting/cmd/go-mutesting@v0.0.0-20261002081621-9ce5f731e321
#
# Every invocation writes a full log, the go-mutesting JSON report, and a
# survivors list per package into the report directory. Survivors are reported,
# not gated: mutation scores are tracked over time, not enforced per commit.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
OUT="${MUTATION_REPORT_DIR:-$ROOT/reports/mutation}"
TIMEOUT="${MUTATION_EXEC_TIMEOUT:-60}"
MATCH="${MUTATION_MATCH:-}"
DRY_RUN=0
PACKAGES=()

usage() {
	cat <<'EOF'
usage: scripts/mutation.sh [options] [package ...]

Options:
  --match REGEX    Only mutate functions whose name matches REGEX.
  --timeout SECS   Per-mutation exec timeout (default: 60).
  --out DIR        Report directory (default: reports/mutation).
  --dry-run        Print the commands without running mutation testing.
  -h, --help       Show this help.

Packages default to agent/engine, session/queue and pkg/sandbox.
EOF
}

while [ $# -gt 0 ]; do
	case "$1" in
	-h | --help)
		usage
		exit 0
		;;
	--dry-run)
		DRY_RUN=1
		shift
		;;
	--match)
		MATCH="${2:?--match requires a regular expression}"
		shift 2
		;;
	--timeout)
		TIMEOUT="${2:?--timeout requires seconds}"
		shift 2
		;;
	--out)
		OUT="${2:?--out requires a directory}"
		shift 2
		;;
	--)
		shift
		while [ $# -gt 0 ]; do
			PACKAGES+=("$1")
			shift
		done
		;;
	-*)
		echo "mutation.sh: unknown option: $1" >&2
		usage >&2
		exit 2
		;;
	*)
		PACKAGES+=("$1")
		shift
		;;
	esac
done

if [ ${#PACKAGES[@]} -eq 0 ]; then
	PACKAGES=(agent/engine session/queue pkg/sandbox)
fi

# The report directory is used from the GOPATH shim as well; make relative
# --out values absolute against the repository root.
case "$OUT" in
/*) ;;
*) OUT="$ROOT/$OUT" ;;
esac

find_mutesting() {
	if command -v go-mutesting >/dev/null 2>&1; then
		command -v go-mutesting
		return 0
	fi
	local gopath_bin
	gopath_bin="$(go env GOPATH 2>/dev/null || true)/bin/go-mutesting"
	if [ -n "$gopath_bin" ] && [ -x "$gopath_bin" ]; then
		printf '%s\n' "$gopath_bin"
		return 0
	fi
	return 1
}

if ! MUTESTING_BIN="$(find_mutesting)"; then
	if [ "$DRY_RUN" -eq 1 ]; then
		MUTESTING_BIN="go-mutesting"
	else
		cat >&2 <<'EOF'
mutation.sh: go-mutesting is not installed.

Install it with:

  go install github.com/avito-tech/go-mutesting/cmd/go-mutesting@v0.0.0-20261002081621-9ce5f731e321
EOF
		exit 2
	fi
fi

if [ "$DRY_RUN" -eq 0 ]; then
	mkdir -p "$OUT"
	cat >"$OUT/go-mutesting.yml" <<'EOF'
skip_without_test: true
skip_with_build_tags: true
json_output: true
html_output: false
silent_mode: false
EOF
fi

# go-mutesting type-checks one file at a time through go/build, which only
# resolves an import path when the package sits under GOPATH. Without a shim
# it falls back to a single-file package, so files that reference sibling
# types (pkg/sandbox/dir.go -> FileInfo) fail to compile and produce no
# mutants. Run from a temporary GOPATH symlink to the repository instead.
RUN_DIR="$ROOT"
SHIM_ROOT=""
cleanup_shim() {
	if [ -n "$SHIM_ROOT" ]; then
		rm -rf "$SHIM_ROOT"
	fi
}
trap cleanup_shim EXIT

if [ "$DRY_RUN" -eq 0 ]; then
	module_path="$(go list -m)"
	gomodcache="$(go env GOMODCACHE)"
	SHIM_ROOT="$(mktemp -d "${TMPDIR:-/tmp}/cortex-mutation.XXXXXX")"
	mkdir -p "$SHIM_ROOT/src/$(dirname "$module_path")"
	ln -s "$ROOT" "$SHIM_ROOT/src/$module_path"
	export GOPATH="$SHIM_ROOT"
	export GOMODCACHE="$gomodcache"
	RUN_DIR="$SHIM_ROOT/src/$module_path"
	echo "[mutation] GOPATH shim: $SHIM_ROOT"
fi

cd "$RUN_DIR"

failed=0
for pkg in "${PACKAGES[@]}"; do
	name="${pkg//\//_}"
	log="$OUT/$name.log"
	cmd=("$MUTESTING_BIN" --config "$OUT/go-mutesting.yml" --exec-timeout "$TIMEOUT")
	if [ -n "$MATCH" ]; then
		cmd+=(--match "$MATCH")
	fi
	cmd+=("$pkg")

	if [ "$DRY_RUN" -eq 1 ]; then
		printf '[mutation] would run:'
		printf ' %s' "${cmd[@]}"
		printf '\n'
		continue
	fi

	echo "[mutation] $pkg -> $log"
	status=0
	"${cmd[@]}" 2>&1 | tee "$log" || status=${PIPESTATUS[0]}

	if [ -f "$ROOT/report.json" ]; then
		mv "$ROOT/report.json" "$OUT/$name.report.json"
	fi

	survivors_file="$OUT/$name.survivors.txt"
	grep -E '^FAIL ' "$log" >"$survivors_file" 2>/dev/null || true
	survivors="$(wc -l <"$survivors_file" | tr -d ' ')"
	score="$(grep -E '^The mutation score is' "$log" | tail -n 1 || true)"

	if [ -n "$score" ]; then
		echo "[mutation] $pkg: exit=$status survivors=$survivors $score"
	else
		echo "[mutation] $pkg: exit=$status survivors=$survivors (no score)"
	fi
	if [ "$status" -ne 0 ]; then
		failed=1
	fi
done

echo "[mutation] report dir: $OUT"
exit "$failed"
