# Release automation

This document describes `.github/workflows/release.yml`, `.goreleaser.yml`, and
the manual steps that remain with maintainers. The policy (one tag per release,
CHANGELOG required, CI green) is in [RELEASING.md](../RELEASING.md); this page
covers the mechanics.

## Current state

| Piece | Status |
| --- | --- |
| Build + test the tagged commit | automated |
| Release notes from `CHANGELOG.md` | automated (`scripts/changelog-section.sh`) |
| Cross-platform binaries (`trace-replay`) | automated (GoReleaser) |
| Checksums (`checksums.txt`, SHA-256) | automated |
| SBOM per archive (`*.sbom.json`, syft) | automated |
| GitHub Release publication | automated (`gh release create`) |
| Tag creation | **manual** |
| Tag/artifact signing | **not enabled** (permissions and config placeholders only) |
| Build provenance attestation | **not enabled** (commented step) |

## Triggering

- Push an existing tag matching `v*`.
- Or run **Actions → Release → Run workflow** with the tag name. This is the
  re-run path: the workflow updates the release notes and re-uploads assets
  with `--clobber`.

The workflow never creates a tag. It verifies that the tag exists and points at
the checked-out commit, then runs `go build`, `go vet`, and `go test -race` on
that commit before building artifacts.

## Release notes

`scripts/changelog-section.sh <version> CHANGELOG.md` extracts the
`## [vX.Y.Z]` section up to the next `##` heading. If the exact version is
missing, it falls back to `## [Unreleased]` and prints a warning, which the
workflow turns into a GitHub Actions warning. Rename `[Unreleased]` to the
release version as part of the release checklist so the published notes are
final, not a fallback.

The script fails the release when neither section exists, so an empty release
cannot be published.

## What GoReleaser does

`.goreleaser.yml` builds `cmd/trace-replay` for linux/darwin/windows and
amd64/arm64 with `CGO_ENABLED=0`, writes `tar.gz` archives (`zip` on Windows),
generates `dist/checksums.txt`, and shells out to `syft` for one SBOM per
archive. `changelog` and `release` are disabled: notes and publication belong
to the workflow.

Validate configuration changes locally:

```sh
goreleaser check
goreleaser release --snapshot --clean   # requires syft on PATH; no publish
```

## Remaining manual steps

1. **Tag creation (maintainer).** After the release checklist is green:

   ```sh
   git tag -s -a v1.75.0 -m "v1.75.0"
   git push origin v1.75.0
   ```

   Annotated, signed tags are required by policy. The workflow warns (but does
   not fail) on lightweight tags so legacy tags can still be re-published.

2. **Automated tag creation (future).** To let CI create the tag, the project
   needs a decision on key custody and a protected environment. Two viable
   designs, both requiring repository admin:
   - a GitHub App token allowed to create tags after a `release` environment
     approval, with the tag signed by a dedicated key stored as an environment
     secret; or
   - a maintainer-run workflow that signs with a hardware-backed key and pushes
     the tag; CI only builds and publishes.

   Until one is chosen, `release.yml` stays tag-driven and the
   `workflow_dispatch` input is the supported re-run path.

3. **Signing (future).** The release job already requests `id-token: write` and
   `attestations: write`, and `.goreleaser.yml` contains a commented cosign
   `signs:` block. Enabling it requires:
   - uncommenting the cosign signing block and adding `cosign` to the runner;
   - publishing the verification key (keyless: the OIDC identity and Rekor
     entry; key-based: a `*.pub` asset);
   - uncommenting `actions/attest-build-provenance@v2` for provenance.

   Consumers can then verify with `cosign verify-blob` or
   `gh attestation verify`.

## Verifying a published release

```sh
gh release download v1.75.0
sha256sum -c checksums.txt
jq -r '.artifacts | length' cortex_1.75.0_linux_amd64.tar.gz.sbom.json
# or feed the SBOM to a scanner: grype sbom:cortex_1.75.0_linux_amd64.tar.gz.sbom.json
```

## Failure and re-run behavior

- A failed verify job publishes nothing.
- A failed publish leaves `dist/` and the notes in the `release-artifacts`
  workflow artifact for 14 days.
- Re-running with the same tag does not cancel an in-flight release
  (`cancel-in-progress: false`); the publish step detects an existing release
  and replaces notes/assets instead of failing.
