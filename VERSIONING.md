# Versioning, API Stability, and Deprecation

Cortex is a Go **agent runtime library**, not a chain builder. Its value is that
a Go service can embed one binary, run many sessions concurrently, and speak
standard protocols (MCP client, OpenTelemetry) without a Python runtime. That
promise requires a small, boring, stable public surface.

## Semantic Versioning

**v1.75.0 is a one-time breaking cleanup on the existing v1 module path.** The
project has low v1 adoption, so it deliberately does not keep v1.74 source
compatibility and does not open a `/v2` module. From **v1.75.0 onward**, the
Stable surface follows semver:

- **MAJOR** — not planned for the current line. If a future major is required,
  the module path must move to `github.com/xichan96/cortex/v2` (Go modules
  rule), with a migration guide and an RC window.
- **MINOR** — backward-compatible additions. Stable packages do not change;
  Beta/Experimental changes require a migration note.
- **PATCH** — backward-compatible bug/security fixes only.

Old v1.x tags were cut frequently before this policy. Pin `v1.75.0` exactly if
you were on an older tag; `v1.75.0` is the new compatibility baseline.

## Stability tiers

A package's tier is declared by its package comment and listed here. The list
is frozen with the v1.75.0 release candidate; until then it is the review
target.

### Stable

These packages follow semver. Breaking changes require a major release and a
deprecation window where technically possible.

| Package | Purpose |
|---|---|
| `agent/types` | Core messages, tools, LLM/usage types |
| `agent/engine` | Single/multi-turn agent loop, tool dispatch, compaction |
| `agent/model` | LLM provider/model registry and engine adapter |
| `agent/tools` | Tool contract and shared wrappers |
| `agent/pipeline` | Tool-call authorization/truncation/spill pipeline |
| `agent/approval` | Approval broker and stores |
| `agentapi` | HTTP/WS conversation service and `TaskManager` |
| `pkg/sandbox` | Backend-neutral process sandbox types |

### Beta

Backward-compatible by default, but may change with a minor release and a
changelog migration note.

| Package | Purpose |
|---|---|
| `session` | Session type, event model and lifecycle |
| `session/client`, `session/factory`, `session/config` | Session stack |
| `session/chatstore` | Chat history providers |
| `agent/skills`, `agent/memory`, `agent/memory/providers`, `agent/home`, `agent/transcript` | Host-facing agent capabilities |
| `agent/execution`, `agent/context`, `agent/conversation` | Execution plane and context assembly |
| `pkg/tokencount`, `pkg/errors`, `pkg/logger` | Small shared contracts |
| `agent/mcp` | MCP client |

### Experimental

No compatibility promise. May change or disappear in any release; pin a commit
if you depend on it.

`agent/extensions`, `agent/extensions/scheduler`, `agent/subagent`,
`session/agent`, `session/runtime` (runtime contract + round helpers),
`session/proto`, `session/store`, `session/transport`,
`session/trace`, `session/mem`, `session/task`, `session/verify`, `session/queue`,
`pkg/memkit`, `cmd/trace-replay`.

### Internal / not importable

New implementation packages must live under `internal/` (for example
`agent/engine/internal/...`, `session/factory/internal/...`). Consumers cannot
import these packages; they exist to keep the Stable surface small.

## v1.75.0 migration notes

### `agent/providers` → `agent/memory/providers`

The memory providers moved under `agent/memory/` and keep `package providers`.
The old directory and import path are removed; rewrite every import:

```go
// before
"github.com/xichan96/cortex/agent/providers"
"github.com/xichan96/cortex/agent/providers/redismemory"
// after
"github.com/xichan96/cortex/agent/memory/providers"
"github.com/xichan96/cortex/agent/memory/providers/redismemory"
```

`mongomemory` and `redismemory` moved with the parent package.

### `pkg/middle/sql`: `gorm.io/gen` removed

`pkg/middle/sql` no longer imports `gorm.io/gen`. `Corm`/`BaseOpr` parameters
are GORM-native types (`string`, `clause.Expression`, `clause.Column`,
`clause.OrderByColumn`, or `any` for Where/Having) instead of `field.Expr`:

| Before (`gorm.io/gen/field`) | After (`gorm.io/gorm/clause`) |
|---|---|
| `field.Expr` | `clause.Expression` / `string` / `clause.Column` |
| `field.NewString(table, col)` | `clause.Column{Table: table, Name: col}` |
| `u.Name.Eq("x")` | `clause.Eq{Column: clause.Column{Table: "u", Name: "name"}, Value: "x"}` or `clause.Expr{SQL: "? = ?", Vars: []any{col, "x"}}` |
| `u.TeamID.EqCol(t.ID)` (Join) | `clause.Expr{SQL: "? = ?", Vars: []any{clause.Column{...}, clause.Column{...}}}` |
| `u.Name.Asc()` (Order) | `clause.OrderByColumn{Column: col}` or `clause.Expr{SQL: "? ASC", Vars: []any{col}}` |
| `field.WithAll` | `clause.Column` keeps `Table`/`Alias`; no build options |

`NewFieldMetaMapping`, `NewGlobalFieldMetaMapping`, `NewCTable`, and `CTable`
were removed: they existed to fill generated struct fields with `field.*`
values. Generated metadata should store `clause.Column` (or pass columns
directly) and is no longer generated by `gorm.io/gen`. Strings passed to
`Where` are complete conditions and are not re-parsed for `?` placeholders;
use `clause.Expr` when a condition carries bound values.

## Deprecation policy

1. Mark the symbol or package with a `Deprecated:` doc comment and a
   replacement.
2. Add a changelog entry.
3. Keep it working for at least **one minor release**, and at least **90 days**
   for widely used symbols.
4. Remove it only at the end of the v1 line (or in a future major release,
   which requires a `/v2` module path).

Moved packages should provide a forwarding facade when the move is not itself
a layering violation. When a shim would violate the dependency rules (for
example `pkg/mcp` re-exporting `agent/mcp`), the move is treated as a major
change and documented in the migration guide instead.

## Release cadence

- Patch releases: as needed for security and correctness.
- Minor releases: at most one per two-week window, with a changelog and a green
  CI run.
- If a future major is required: move the module path to `/v2`, cut a release
  candidate (`v2.0.0-rc.N`) for at least one week, and publish a migration
  guide plus deprecation inventory.
- No more than one feature release per day. Emergency security patches are the
  only exception.

Every release must pass: build, vet, gofmt, `go test -race ./...`, layer
boundaries, coverage floor, and `govulncheck`. Release notes are generated from
`CHANGELOG.md`.

## Breaking-change process

1. Open an RFC in `docs/design/` with a status header (`proposed`, `accepted`,
   `implemented`, `rejected`).
2. Describe the old contract, the new contract, affected tiers, and the
   migration path.
3. Add a compatibility shim unless it violates layering; otherwise schedule the
   change for the next major.
4. Land the change with tests, a changelog entry, and a migration note.
5. Update `VERSIONING.md` if a package changes tier.

## API review checklist

- Is the package in the Stable tier? If not, should it be?
- Are exported types usable without importing implementation packages?
- Are interfaces small (ideally ≤5 methods) and defined by the consumer?
- Are errors sentinel-based or typed, with `errors.Is`/`errors.As` support?
- Are contexts the first parameter and never stored in structs?
- Can the behaviour be tested without a network or a real LLM?
- Is there a deprecation or migration path for existing users?
