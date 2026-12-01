# Releasing Cortex

Cortex is on the v1 module path (`github.com/xichan96/cortex`). No `/v2` module
is planned. v1.75.0 is a one-time breaking cleanup; from there, Stable packages
follow semver (see `VERSIONING.md`).

## Tag policy

- **Tags are consumable releases only.** Checkpoints, integration cuts, and
  daily work use commits/branches, never tags.
- **One tag per release.** Do not cut v1.65…v1.74-style bursts. A release
  candidate (`vX.Y.Z-rc.N`) is allowed for a breaking or risky release, followed
  by one final tag after verification.
- **CI must be green** for the exact commit being tagged: build, vet, gofmt,
  race, layer boundaries, coverage floor, strict lint, fuzz, govulncheck,
  platform builds, and CodeQL.
- **CHANGELOG.md must have an entry** for the release, including migration
  notes for Beta/Experimental changes and any security fixes.
- **No more than one feature release per day.** Patch/security releases may be
  more frequent when required.

## Release flow

1. Update `CHANGELOG.md` under `[Unreleased]` and bump the version.
2. Run the full local gate and wait for the GitHub CI matrix to pass.
3. For breaking/risky releases: tag `vX.Y.Z-rc.N`, publish release notes, and
   give downstream hosts a migration window.
4. Tag the final release from the verified commit.
5. Push the tag. `.github/workflows/release.yml` builds the binaries, attaches
   SBOM/checksums, and publishes notes extracted from `CHANGELOG.md`. See
   [docs/release-automation.md](docs/release-automation.md) for the mechanics
   and the still-manual signing steps.
6. Announce the migration table for any Stable/Beta break.

## v1.75.0 checklist

- [ ] `CHANGELOG.md` entry and `docs/migration/v1.75.0.md` reviewed.
- [ ] `dino → session` imports/identifiers/disk migration verified by a host.
- [ ] GitHub CI green (strict lint, platform matrix, fuzz, vuln, CodeQL).
- [ ] `v1.75.0-rc.1` tagged, migration feedback collected.
- [ ] Final `v1.75.0` tag; downstream pins the exact version.

## What not to do

- Do not tag a commit that is not on the release branch.
- Do not tag while lint/CI is red.
- Do not publish a release without a changelog or migration note.
- Do not use tags as bookmarks for work-in-progress.
