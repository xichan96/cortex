#!/usr/bin/env sh
# changelog-section extracts one release section from CHANGELOG.md.
#
# Usage:
#
#   scripts/changelog-section.sh <version> [changelog-file]
#
# <version> may be given with or without the leading "v" (1.75.0 or v1.75.0).
# The section runs from the matching "## [version]" heading up to the next
# level-2 heading. When no exact section exists, the script falls back to
# "[Unreleased]" and prints a warning on stderr; the release workflow turns
# that into a GitHub Actions warning before publishing.
#
# The script exits 1 when the changelog has neither section, so a release can
# never publish empty notes.
set -eu

usage() {
	cat >&2 <<'EOF'
usage: changelog-section.sh <version> [changelog-file]

Extracts a "## [version]" section from CHANGELOG.md. Falls back to
"[Unreleased]" with a warning when the exact version is missing.
EOF
}

case "${1:-}" in
-h | --help)
	usage
	exit 0
	;;
"")
	usage
	exit 2
	;;
esac

version="$1"
file="${2:-CHANGELOG.md}"
ver="${version#v}"

if [ ! -f "$file" ]; then
	echo "changelog-section: no such changelog: $file" >&2
	exit 1
fi

# section prints the body of "## [<heading>]" (heading may carry a "v" prefix).
section() {
	awk -v ver="$1" '
		/^## / {
			if (started) exit
			line = $0
			if (substr(line, 1, 4) == "## [" &&
			    (substr(line, 5, length(ver) + 1) == ver "]" ||
			     substr(line, 5, length(ver) + 2) == "v" ver "]")) {
				started = 1
				next
			}
		}
		started { print }
	' "$file"
}

has_content() {
	[ -n "$(printf '%s' "$1" | tr -d '[:space:]')" ]
}

body="$(section "$ver")"
if ! has_content "$body"; then
	body="$(section "Unreleased")"
	if has_content "$body"; then
		echo "changelog-section: no section for $version in $file; falling back to [Unreleased]" >&2
	fi
fi

if ! has_content "$body"; then
	echo "changelog-section: no section for $version (or [Unreleased]) in $file" >&2
	exit 1
fi

printf '%s\n' "$body"
