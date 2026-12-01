# Changelog

All notable changes are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the project
follows [Semantic Versioning](https://semver.org/spec/v2.0.0.html) from v1.75.0
onward.

**Release discipline:** v1.x tags up to `v1.74.0` predate this policy. The next
release is **v1.75.0** on the existing v1 module path. Stable APIs are kept
source-compatible; changes in Beta/Experimental packages are listed in the
migration notes. No v2 tag is planned. See [VERSIONING.md](VERSIONING.md).

## [Unreleased] — target v1.75.0 (backward-compatible)

### Added

- `cmd/trace-replay`: offline diagnostic CLI for `dino/trace` JSONL files
  (`--format text|json`, `--jsonl`, session/trace/thread filters).
- True three-tier priority in `dino/queue` (High > Normal > Low, FIFO within a
  tier), with starvation policy documented and tested.
- `pkg/eventbus.EmitE` and exported error sentinels; standard bus dispatch no
  longer panics on nil or mismatched handler arguments.
- `AgentEngine.Close`/`Wait` for draining asynchronous memory compression.
- `BackgroundShellManager.Close(ctx)`, per-session background managers, and a
  bounded output buffer (4 MiB per stream by default).
- `pkg/tokencount`: one rough token estimator used by engine budgets, chatstore
  compaction, and memkit.
- `agentapi.TaskManager` and `dino/conversation` adapters for the L2/L3
  boundary.
- CI layer-boundary gate, 55% aggregate coverage floor, `govulncheck`, and
  short fuzz runs for untrusted parsers.
- `examples/quickstart`: the README snippet is compiled by CI.
- Fuzz targets for tool-argument repair, JSON schema parsing, and image data
  URLs.
- `agent/engine` split into `internal/stream` and `internal/compact`; the
  public engine surface is unchanged. `dino/session/proto` split persistence
  and WebSocket transport into `dino/session/store` and
  `dino/session/transport`.
- Governance: `VERSIONING.md`, `CONTRIBUTING.md`, `SECURITY.md`,
  `CODE_OF_CONDUCT.md`, issue/PR templates, and `ROADMAP.md`.

### Changed

- **Go 1.26+ is required** (driven by the upgraded module set).
- Dependencies raised to clear all 13 reachable `govulncheck` findings:
  `golang.org/x/net`, `x/crypto`, `x/sys`, `x/text`, `gorilla/websocket`,
  `buger/jsonparser`, `klauspost/compress`, `go-redis`, `goldmark`,
  `mongo-driver`, `edwards25519`, and `mcp-go` (pre-release pseudo-version
  until an upstream tag exists). `govulncheck ./...` reports none reachable.
- `dino/queue.New` copies the caller's config instead of mutating it.
- `pkg/logger` defaults to stderr (stdout remains usable for stdio protocols).
- `pkg/middle/sql` default resolver is synchronized; `SqlTX` fails closed on a
  nil default DB and on `Begin` errors.
- `pkg/csync.Map.Reset` and `NewMapFrom` copy their input map.
- Token estimation for CJK is consistently `2 tokens/rune` in snapshot/UI
  estimates as well.
- The event bus shares one core implementation between generic and reflection
  buses; transactional batches are per topic and ordered.
- `dino/factory` now splits session wiring into `internal/homecfg`,
  `internal/transcript`, and `internal/memadapter` (6280 → 4755 non-test lines).
  `CloseSession` and `Shutdown` remove entries under `f.mu` and perform slow
  teardown outside it, so one slow session cannot block the factory and a
  shutdown timeout cannot leave the lock held.
- `agent/engine` splits pure helpers into `internal/stream` and
  `internal/compact` (5016 → 4284 non-test lines) without changing its public
  API.

### Fixed

- Priority queue previously accepted a `Priority` but dequeued FIFO.
- `eventbus.Emit(topic, nil)` panicked with
  `reflect: Call using zero Value argument`.
- Background shells and asynchronous compression could outlive their session
  and write to released resources.
- WebFetch read response bodies without a hard byte limit when
  `Content-Length` was missing or false; reads are now bounded at 5 MiB.
- `pkg/errors` `Is`/`Unwrap` are nil-safe; `WrapWithSkip` is deprecated in
  favour of `WrapSQL`.
- File edit errors preserve the `%w` chain.
- Process-level filesystem state is bounded: per-path mutation locks are
  reference-counted, read hashes are capped at 4096 entries with a 24h TTL,
  and credential-store locks use a fixed shard set instead of a growing map.
- The example HTTP server sets `ReadHeaderTimeout`/`ReadTimeout`/
  `WriteTimeout`/`IdleTimeout`.

### Deprecated

- The LangChain compatibility layer (`LangChainAgentEngine`,
  `LangChainToolWrapper`, `LangChainToolAdapter`) is retained and marked
  `Deprecated:`. Cortex never depended on LangChain; these symbols remain only
  for v1 source compatibility and will be removed at the end of the v1 line.
- The old `pkg/mcp` import path is a forwarding shim to `agent/mcp`. It is
  excluded from the L1 layering gate by a time-boxed exception.
- `pkg/errors.WrapWithSkip` remains for compatibility; use `WrapSQL`.

### Migration (Beta / Experimental)

These packages may change in a v1 minor with a migration note; see
[`docs/migration/v1.75.0.md`](docs/migration/v1.75.0.md).

- `agent/task.Request.Manager` is now the narrow `task.Manager` interface, and
  `Parts` uses `[]types.MessagePart`. Use `agentapi.TaskManager`.
- `agent/conversation` export/snapshot consume a neutral message view; map
  protocol rows with `dino/conversation`.
- `agent/subagent.Config` requires a `Backend`; use
  `dinoagent.NewReadonlyBackend` on the L3 side.
- `dino/session/proto` persistence and WebSocket constructors moved to
  `dino/session/store` and `dino/session/transport`.
- `agentapi.Options.WSHost` keeps the `sessionproto.WSHost` type; the interface
  is re-exported by `transport` for source compatibility.

### Stable compatibility

- LangChain symbols are restored as deprecated shims.
- `pkg/mcp` keeps its old import path as a deprecated shim.
- `dino/sandbox` keeps forwarding aliases for the moved sandbox core.
- `agentapi.Options.WSHost` retains its original type.

## [v1.74.0] and earlier

See the git tags. v1.x releases before v1.75.0 predate this policy; security
fixes for older tags are best-effort only.
