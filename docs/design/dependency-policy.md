# Dependency Policy

> Status: accepted
> Applies to: all modules, vendor, CI, and release tags

## Principles

1. **The core stays light.** `agent/engine`, `agent/types`, `agent/tools`, and
   `session` must not gain database, cache, or protocol-server dependencies just
   to support an optional integration. Optional backends live in their own
   packages and are only pulled in by hosts that use them.
2. **Optional does not mean unmaintained.** Optional packages still need
   contract tests, govulncheck coverage, and a documented owner.
3. **Vendoring is deliberate.** `vendor/` is committed so on-prem/offline
   builds work. After changing dependencies: `go mod tidy && go mod vendor`,
   and commit the vendor delta. Do not remove `vendor/` in a feature PR.
4. **One dependency per job.** Avoid adding a library for a single helper. If a
   helper is small, implement it locally and test it.

## Current exceptions and plans

- `gorm.io/gen`: previously used only for `field.Expr` in `pkg/middle/sql`.
  v1.75 removes it in favour of gorm-native expressions.
- `mcp-go`: the version is a pre-release pseudo-version required by the latest
  security fix. Treat it as pinned: record the commit, watch upstream for a
  tagged release, and upgrade only with green build/race/govulncheck.
- `modernc` SQLite is large (the bulk of `vendor/`). It backs optional local
  storage; do not make the core agent depend on it.
- `mongo-driver` v1 is upstream-deprecated. A v2 migration is separate work;
  track it rather than mixing it into a feature release.

## Adding or upgrading a dependency

1. Open an issue/PR explaining the job, alternatives, and why the stdlib or an
   existing dependency is insufficient.
2. Prefer tagged releases. Pseudo-versions require a comment with the upstream
   commit and rationale; pin the commit in `go.mod`.
3. Run `go mod tidy`, `go mod vendor`, `go build ./...`, `go vet ./...`,
   `go test -race ./...`, and `govulncheck ./...`.
4. Update `CHANGELOG.md`; if the dependency is security-relevant, note the
   advisory/commit.
5. Dependabot groups updates weekly; a Dependabot PR still needs the same
   checks and a human review.

## Budgets

- Direct dependencies should trend down, not up. Removing a dependency for a
  small helper is a valid PR.
- Do not add an orchestrator, workflow engine, or another agent framework.
- Optional integrations must not be imported by `agent/engine` or `session`
  root unless they are interfaces with no concrete backend import.
