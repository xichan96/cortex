# Contributing to Cortex

Thanks for helping build a Go-native agent runtime. The project optimizes for
**trust, interoperability, and long-running production use** — not for adding
the largest possible list of integrations.

## Prerequisites

- Go **1.26+** (see `go.mod`; CI uses `go-version-file`).
- A POSIX shell for the example commands.
- No Python runtime is required.

## Setup

```bash
git clone https://github.com/xichan96/cortex.git
cd cortex
go build ./...
```

The repository intentionally tracks `vendor/` so CI and on-prem builds can run
offline. When you change dependencies, run `go mod tidy && go mod vendor` and
commit the vendor delta. Do not remove `vendor/` in a feature PR.

## Required checks

Run these before opening a pull request:

```bash
gofmt -l agent session pkg agentapi cmd examples
go build ./...
go vet ./...
go test -race ./... -count=1 -timeout=10m
go test ./... -coverprofile=coverage.out
go tool cover -func=coverage.out | tail -1     # must stay >= 70%
go list -deps ./agent/... | grep -E 'cortex/(session|agentapi)'   # must be empty
go list -deps ./pkg/...   | grep 'cortex/agent/'               # must be empty
go mod tidy -diff
```

CI additionally runs `govulncheck`.

## Tests

- Every behaviour change needs a focused test; concurrency changes must pass
  `-race`.
- Prefer table-driven tests and fakes over sleeps or live services.
- Unit tests must not require network, MongoDB, Redis, MySQL, or an LLM API
  key. Use in-memory SQLite, `httptest`, and fake providers.
- Add a benchmark when you change a hot path (streaming, tool dispatch,
  compaction, session lifecycle).
- For parser/protocol code, add a `Fuzz` target when practical.

## Documentation and language

- Public API godoc must be written in English. This includes exported types,
  functions, constants, and their doc comments in Stable and Beta packages.
- Implementation comments may mix Chinese and English. Do not mass-translate
  existing comments: translation churn hides real changes in review.
- New or edited public API comments must be English even when the surrounding
  implementation comments are Chinese.
- After changing `session/factory`, `session/client`, or `session`, run
  `make godoc` (or `go run ./scripts/check-godoc.go -strict`). It lists exported
  top-level identifiers that lack a doc comment. The target is a local aid, not
  a CI gate; known intentional gaps belong in the script's exemption list.

## Layering

`docs/design/package-layout.md` defines L1 `pkg/`, L2 `agent/`, L3 `session/`, and
L4 `agentapi/`. The CI gate is authoritative:

- `pkg/` must not import `agent/`, `session/`, or `agentapi/`.
- `agent/` must not import `session/` or `agentapi/`.
- `session/` may import `agent/` and `pkg/`.
- `agentapi/` may import `agent/` and `session/` (root, protocol and runtime),
  but no product code.

New implementation packages should live under `internal/`; only packages listed
as Stable/Beta in [VERSIONING.md](VERSIONING.md) should be importable.

## Commits and pull requests

- Use Conventional Commits (`feat:`, `fix:`, `refactor:`, `test:`, `docs:`,
  `ci:`).
- Keep pulls small and single-purpose. Include tests and a changelog entry for
  user-visible changes.
- Breaking changes need an RFC in `docs/design/`, a migration note, and a
  changelog entry under `Unreleased`.
- Do not commit generated binaries or local worktrees.
- Do not bump version tags from a feature PR; releases are cut by maintainers.

## Design RFCs

Use `docs/design/<topic>.md` with a status header:

```markdown
> Status: proposed | accepted | implemented | rejected
> Owner:
> Target release:
```

Include the current behaviour, the proposed contract, alternatives, migration,
and test plan. A design is not approved until it is merged with the status set
to `accepted`.

## Security

Do not report vulnerabilities in public issues. See [SECURITY.md](SECURITY.md).
