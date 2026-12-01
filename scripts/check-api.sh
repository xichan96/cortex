#!/bin/bash
# Check the Stable API surface against a previous tag.
#
# gorelease reports every incompatible change, including Beta/Experimental
# packages and type aliases. This gate only fails for packages listed in
# VERSIONING.md as Stable; Beta/Experimental changes are covered by
# docs/migration/v1.75.0.md.
#
# Usage: scripts/check-api.sh [base-tag]   (default: v1.74.0)
set -euo pipefail

BASE="${1:-v1.74.0}"

if ! command -v gorelease >/dev/null 2>&1; then
  echo "gorelease not found; install with:" >&2
  echo "  go install golang.org/x/exp/cmd/gorelease@latest" >&2
  exit 2
fi

set +e
OUT="$(GOFLAGS=-mod=mod gorelease -base="$BASE" 2>&1)"
RC=$?
set -e

# gorelease exits non-zero when it finds incompatible changes. Any other
# failure (network, missing tag, module error) must not silently pass.
if [ "$RC" -ne 0 ] && ! grep -q '^## incompatible changes' <<<"$OUT"; then
  echo "$OUT" >&2
  exit "$RC"
fi

STABLE=(
  agent/types
  agent/engine
  agent/tools
  agent/pipeline
  agent/approval
  agentapi
  pkg/sandbox
  pkg/tokencount
  pkg/errors
  pkg/logger
)

fail=0
for pkg in "${STABLE[@]}"; do
  header="# github.com/xichan96/cortex/$pkg"
  section="$(printf '%s\n' "$OUT" | awk -v header="$header" '
    $0 == header { in_section = 1; next }
    /^# / { in_section = 0 }
    in_section { print }
  ')"
  if grep -q '^## incompatible changes' <<<"$section"; then
    echo "ERROR: incompatible change in Stable package $pkg" >&2
    printf '%s\n' "$section" >&2
    fail=1
  fi
done

if [ "$fail" -ne 0 ]; then
  echo "Stable API check failed against $BASE" >&2
  exit 1
fi

echo "Stable API is source-compatible with $BASE"
