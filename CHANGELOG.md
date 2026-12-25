# Changelog

All notable changes are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the project
follows [Semantic Versioning](https://semver.org/spec/v2.0.0.html) from v1.75.0
onward.

**Release discipline:** v1.x tags up to `v1.74.0` predate this policy.
**v1.75.0 is a one-time breaking cleanup on the existing v1 module path.** The
project has low v1 adoption, so it deliberately does not keep v1.74 source
compatibility and does not open a `/v2` module. Pin `v1.75.0` exactly if you
were on an older tag; from v1.75.0 onward, the Stable surface follows semver.
See [VERSIONING.md](VERSIONING.md).

## [Unreleased]

## [1.75.10] - 2026-12-25

### Fixed

- Anthropic provider: `thinking_level` `off` now sends
  `thinking: {"type":"disabled"}` on the wire instead of omitting the field,
  so gateways that default to hidden reasoning can actually turn it off.
  `wireThinking.budget_tokens` is omitted when disabled.
- Tool pipeline/engine: tool execution timeouts now bound only the execute
  stage (`pipeline.Call.ExecTimeout`, `pipeline.Result.TimedOut`). Waiting for
  a human approval decision in the authorize stage no longer consumes the tool
  timeout, so slow approvals (for example `Edit` with its 15s limit) no longer
  fail with `tool execution timeout`.

## [1.75.9] - 2026-12-25

### Added

- Mid-turn steering: `AgentEngine.Steer` queues a user message that is appended
  to the conversation before the model's next iteration, and `Session.Steer` /
  `Session.TrySteer` expose it to hosts. A steered message continues the turn
  when the model was about to stop without cancelling in-flight model calls or
  tool execution; it emits a `steer` stream result / `EventTypeSteer` session
  event, earns one extra iteration when the iteration budget is exhausted, and
  is persisted in order around its injection point.
  `SessionRuntime.Steer` now injects into the active turn instead of enqueueing
  a high-priority follow-up turn.

## [1.75.8] - 2026-12-24

### Added

- Unlimited per-turn iterations: `AgentConfig.MaxIterations` and
  `session/config.Config.MaxIterations` now treat `<= 0` as unlimited in both
  the streaming and non-streaming engine loops. The default remains 10 via
  `DefaultConfig`/`NewAgentConfig`; set 0 (or clear the cap) to let a turn end
  only when the model stops calling tools or a guard (context compaction, loop
  detection) stops it.

### Fixed

- Reaching `MaxIterations` no longer skips the final round's tool calls and no
  longer drops `StopCause=max_iterations`. Both streaming and non-streaming
  loops now execute the tools of the last allowed round and report
  `StopCause=max_iterations` on the result / `done` stream event, so hosts can
  surface the cut-off instead of seeing a silent normal completion.
- The streaming loop no longer preallocates `maxIterations * 3` tool-call slots
  directly, avoiding a negative or overflowing capacity when iterations are
  unlimited.

## [1.75.7] - 2026-12-24

### Added

- Streaming execution now emits a per-iteration `llm_usage` stream result and
  session `EventTypeLLMUsage` event carrying that model request's token usage
  right after the response stream ends (before tool events), so hosts can
  attribute prompt/completion/cached tokens to individual LLM spans. The
  cumulative turn-level `token_usage` event is unchanged.
- `session/config.Config` gains `ThinkingLevel` (`off`/`minimal`/`low`/`medium`/
  `high`/`xhigh`/`max`), wired into `model.EngineOptions.Thinking` by both the
  Anthropic and OpenAI-compatible provider factories. A non-off level also
  opts custom/gateway model IDs (not in the built-in catalog) into reasoning
  request parameters.

### Fixed

- Anthropic extended-thinking requests now reserve at least 1024 tokens for
  the final answer when clamping `thinking.budget_tokens`, preventing a huge
  thinking budget from consuming the entire `max_tokens` response.

## [1.75.6] - 2026-12-24

### Added

- The model/engine layer now propagates `stop_reason=length` as
  `AgentStopCauseLength` through `StreamMessage`/`Message`, `AgentResult.StopCause`,
  and the session `done` event's `StopCause` (`"length"`), so hosts can report
  output-limit truncation accurately instead of treating a truncated reply
  without text as an empty response.

### Fixed

- When a streaming or non-streaming response stops at the output token limit
  (`stop_reason=length`), tool calls in that response are no longer executed
  with possibly truncated arguments; they are failed with an explicit
  `tool_error` event and matching intermediate-step observation.
- A length stop that ended below the requested output budget
  (`usage.output < max_tokens`) now compacts memory and retries the same
  iteration once before surfacing truncation.
- The model adapter also reads `StopReason` from the terminal `done` message
  when the stream event itself omits it.

## [1.75.5] - 2026-12-20

### Changed

- Builtin tool descriptions and guidance are now concise, pi/Codex-style
  per-tool rules: parallel independent Reads, merging same-file replacements
  into one Edit call (including `hunks`), issuing multi-file Edit calls in one
  response, using `output_mode=files_with_matches|count`/`head_limit` for broad
  Grep searches, avoiding repeated/contained Glob calls, and reserving Bash
  for build/test/git/run commands instead of file reading/searching/exploration.
- Read/Edit/Write schemas prefer workspace-relative paths and Grep documents
  its lowercase `glob` filter.

### Fixed

- Read tool guidance no longer claims directory paths return listings; Read
  rejects directories and points to Glob/Grep.
- Grep accepts the lowercase `glob` filter key described by its schema/prompt
  while keeping the legacy `Glob` key as an alias.

## [1.75.4] - 2026-12-18

### Added

- `agent/engine` mid-turn automatic context compaction (`AutoCompact` /
  `AutoCompactTriggerTokens`), configured via `session/config.MemoryConfig`.
- `types.Usage.LastPromptTokens` records the final LLM request prompt size of a
  turn (distinct from the cumulative `PromptTokens` sum across iterations).

### Fixed

- `session/chatstore`: `splitTailUserMessages` now charges the whole range of
  messages pulled into the tail (including assistant/tool messages) against
  the tail token budget. Single-turn long tool sessions no longer absorb the
  entire history into the tail and leave `older` empty.
- `Hybrid.Compress` returns early when there is no older history to summarize,
  so it no longer clears stored messages / replaces tool results with
  placeholders and runs a summary call on empty input.
- `LLMSummaryAdapter.GenerateSummary` skips summary LLM calls for empty
  conversation input.
- Background memory compression preserves turn context values (e.g. the host
  session id) while retaining engine-lifetime cancellation.
- CI: synced README quickstart snippets with `examples/quickstart/main.go`,
  bumped CI Go toolchain to 1.26.12, and upgraded `golang.org/x/net` (and
  transitive x/* modules) to clear govulncheck findings.

## [1.75.0] - 2026-12-01 (breaking cleanup)

### Added

- `cmd/trace-replay`: offline diagnostic CLI for `session/trace` JSONL files
  (`--format text|json`, `--jsonl`, session/trace/thread filters).
- True three-tier priority in `session/queue` (High > Normal > Low, FIFO within a
  tier), with starvation policy documented and tested.
- `pkg/eventbus.EmitE` and exported error sentinels; standard bus dispatch no
  longer panics on nil or mismatched handler arguments.
- `AgentEngine.Close`/`Wait` for draining asynchronous memory compression.
- `BackgroundShellManager.Close(ctx)`, per-session background managers, and a
  bounded output buffer (4 MiB per stream by default).
- `pkg/tokencount`: one rough token estimator used by engine budgets, chatstore
  compaction, and memkit.
- `agentapi.TaskManager` and `session/conversation` adapters for the L2/L3
  boundary.
- `session/statedir` owns the `.cortex` layout and migrates legacy
  `./dino_sessions` state without data loss.
- CI layer-boundary gate, 55% aggregate coverage floor, `govulncheck`, and
  short fuzz runs for untrusted parsers.
- `examples/quickstart`: the README snippet is compiled by CI.
- Fuzz targets for tool-argument repair, JSON schema parsing, and image data
  URLs.
- `agent/engine` split into `internal/stream` and `internal/compact`; the
  public engine surface is unchanged. `session/proto` split persistence
  and WebSocket transport into `session/store` and
  `session/transport`.
- Governance: `VERSIONING.md`, `CONTRIBUTING.md`, `SECURITY.md`,
  `CODE_OF_CONDUCT.md`, issue/PR templates, and `ROADMAP.md`.

### Changed

- **Go 1.26+ is required** (driven by the upgraded module set).
- Dependencies raised to clear all 13 reachable `govulncheck` findings:
  `golang.org/x/net`, `x/crypto`, `x/sys`, `x/text`, `gorilla/websocket`,
  `buger/jsonparser`, `klauspost/compress`, `go-redis`, `goldmark`,
  `mongo-driver`, `edwards25519`, and `mcp-go` (pre-release pseudo-version
  until an upstream tag exists). `govulncheck ./...` reports none reachable.
- **`agent/engine` is construction-configured.** `NewAgentEngine` now takes
  `engine.Options` and returns `(*AgentEngine, error)`; the `Agent` interface
  is `Execute`/`ExecuteStream`/`Stop`/`Close` only. Configuration, memory,
  tools, hooks, rate limiter, tool pipeline, session id, compaction options,
  tracer, tool callback, stream sender and compaction observer are all passed
  at construction. `session/factory`, `session/agent`, the scheduler extension
  and every example were migrated; sessions install hooks/tracer/memory/tools
  through the engine options instead of post-construction setters.
- `session/queue.New` copies the caller's config instead of mutating it.
- `pkg/logger` defaults to stderr (stdout remains usable for stdio protocols).
- `pkg/middle/sql` default resolver is synchronized; `SqlTX` fails closed on a
  nil default DB and on `Begin` errors.
- `pkg/csync.Map.Reset` and `NewMapFrom` copy their input map.
- Token estimation for CJK is consistently `2 tokens/rune` in snapshot/UI
  estimates as well.
- The event bus shares one core implementation between generic and reflection
  buses; transactional batches are per topic and ordered.
- `session/factory` now splits session wiring into `internal/homecfg`,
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
- Permission rules now give specific rules precedence over the `"*"` wildcard
  and match tool names case-insensitively, so mode gates (plan-mode `Edit`
  denial, question/plan tool gates) actually apply. `read` glob overrides such
  as `*.env` were previously unreachable because `Extra` values were never
  type-asserted; they now produce `ask`.

### Deprecated

- `pkg/errors.WrapWithSkip` remains for compatibility; use `WrapSQL`.

### Removed / Breaking

v1.75.0 is **not** source-compatible with v1.74.0. See
[`docs/migration/v1.75.0.md`](docs/migration/v1.75.0.md).

- **The `dino/` tree is renamed to `session/`.** Imports move from
  `github.com/xichan96/cortex/dino/...` to `.../session/...`; the module path
  stays `github.com/xichan96/cortex` (no `/v2`). `dino/session` becomes the
  root `session` package, `proto`/`store`/`transport`/`runtime` move up one
  level, and the old `dino` facade is deleted. `client.DinoFactory` →
  `client.Factory`, `factory.NewDinoFactory` → `factory.New`, and
  `agentapi/dinoruntime` → `agentapi/sessionruntime`.
- **On-disk state moves to `.cortex/`:** `./dino_sessions` →
  `.cortex/sessions`, `./dino_sessions/traces` → `.cortex/traces`, and
  `dino_sessions/transcripts` → `.cortex/sessions/transcripts`.
  `factory.New` performs a one-time, idempotent migration; if both trees exist
  the legacy directory is left untouched with a warning.

- **Removed the exported `agent/engine` configuration setters** (`SetConfig`,
  `SetMemory`, `SetOutputParser`, `SetTemperature`, `SetMaxTokens`, `SetTopP`,
  `SetFrequencyPenalty`, `SetPresencePenalty`, `SetStopSequences`, `SetTimeout`,
  `SetRetryAttempts`, `SetRetryDelay`, `SetEnableToolRetry`, `SetRateLimiter`,
  `SetToolCallback`, `SetHooks`, `SetTracer`, `SetToolPipeline`,
  `SetCompactionOptions`, `SetCompactionObserver`, `SetSessionID`) and
  `AddTool`/`AddTools`/`GetTotalUsage` from the `Agent` interface. Use
  `engine.Options` (and concrete `AgentEngine.AddTools` for runtime tool
  discovery) instead; see `docs/migration/v1.75.0.md`.
- Removed the unused LangChain layer (`LangChainAgentEngine`,
  `LangChainToolWrapper`, `LangChainToolAdapter`). Cortex never depended on
  LangChain.
- `pkg/mcp` is removed; import `agent/mcp`.
- `agent/task.Request.Manager` is now the narrow `task.Manager` interface, and
  `Parts` uses `[]types.MessagePart`. Use `agentapi.TaskManager`.
- `agent/conversation` export/snapshot consume a neutral message view; map
  protocol rows with `session/conversation`.
- `agent/subagent.Config` requires a `Backend`; use
  `sessionagent.NewReadonlyBackend` on the L3 side.
- `agent/subagent/manager.New` takes a `Backend`; `Capabilities`/`Factory` are
  replaced by the backend contract.
- `session/proto` persistence and WebSocket constructors moved to
  `session/store` and `session/transport`.
- **Removed `agent/runtime`** (including `MemoryRuntime`, the JSONL RPC server,
  and `agent/runtime/gateway`). The transport-neutral `Runtime` contract and
  event model moved to `session/runtime`; `factory.NewSessionRuntime` still
  returns the `session/client` adapter, now implementing
  `sessionruntime.Runtime`. `runtime.State` is `sessionruntime.StateSnapshot`.
  Hosts that exposed HTTP/WS should mount `agentapi`; see
  `docs/design/runtime-ownership.md`.
- `session/sandbox` keeps forwarding aliases for the moved sandbox core; new code
  should import `pkg/sandbox`.
- Builds require **Go 1.26+**.

## [v1.74.0] and earlier

See the git tags. v1.x releases before v1.75.0 predate this policy; security
fixes for older tags are best-effort only.
