# Lint burn-down register

Every lint exemption in `.golangci.yml` (whole tree) and `.golangci.strict.yml`
(new code, `--new-from-rev=origin/main`) is listed here with an owner, the date
it was recorded, and a cleanup target. The policy is:

- No global linter disables for legacy code. Exemptions are precise
  `(path, linter, message)` tuples, except the one documented category policy
  for test-file complexity below.
- New code is checked with the strict configuration from the moment it is
  added; an exemption in the same file does not cover a new finding.
- Retiring an exemption means deleting its rule from the config and this table
  in the same change.
- Review this register each release. Owners are the default maintainer alias
  until a subsystem owner is assigned; confirm at the next release review.
  Recorded: **2026-12-01**.

Tooling used for the inventory: golangci-lint v2.15.0 (CI pins the same
version). Reproduce with:

```sh
golangci-lint run --config=.golangci.yml
golangci-lint run --config=.golangci.strict.yml \
  --new-from-rev=origin/main --max-issues-per-linter=0 --max-same-issues=0
```

## 1. Baseline configuration (`.golangci.yml`)

These rules suppress known findings in the whole-tree job. The linters stay
enabled; only the exact messages below are ignored.

| ID | Linter | Path / message | Owner | Opened | Target | Notes |
| --- | --- | --- | --- | --- | --- | --- |
| base-01 | ineffassign | `session/mem/subsystem.go`: ineffectual assignment to `interval` | @xichan96 (platform) | 2026-12-01 | v1.76.0 | Remove assignment or use the value. |
| base-02 | ineffassign | `pkg/xcron/scheduler.go`: ineffectual assignment to `timeout` | @xichan96 (platform) | 2026-12-01 | v1.76.0 | Same. |
| base-03 | staticcheck | `_test.go`: SA1012, SA4006, SA4023 | @xichan96 (platform) | 2026-12-01 | v1.77.0 | Test-only nil-context / unused-value findings. |
| base-04 | staticcheck | `agent/engine/agent_execution.go`: SA1029 | @xichan96 (platform) | 2026-12-01 | v1.76.0 | Context key uses a string; use a typed key. |
| base-05 | staticcheck | `agent/memory/providers/{mongomemory,redismemory}/`: SA9003 | @xichan96 (platform) | 2026-12-01 | v1.77.0 | Empty branch; replace with a comment or error. |
| base-06 | staticcheck | `session/trace/replay.go`: SA9003 | @xichan96 (platform) | 2026-12-01 | v1.77.0 | Same. |
| base-07 | staticcheck | `session/mem/ingest.go`: SA1029 | @xichan96 (platform) | 2026-12-01 | v1.76.0 | Typed context key. |
| base-08 | staticcheck | `pkg/memkit/sqlite/sqlite_knowledge.go`: SA9003 | @xichan96 (platform) | 2026-12-01 | v1.77.0 | Empty branch. |
| base-09 | staticcheck | `pkg/xcron/scheduler.go`: SA4006 | @xichan96 (platform) | 2026-12-01 | v1.76.0 | Unused assignment. |
| base-10 | staticcheck | `pkg/middle/redis/client.go`: SA5008 | @xichan96 (platform) | 2026-12-01 | v1.77.0 | Struct tag check. |
| base-11 | staticcheck | `session/config/clone.go`: SA1026 | @xichan96 (platform) | 2026-12-01 | v1.77.0 | Unmarshal check. |
| base-12 | unused | `_test.go` | @xichan96 (platform) | 2026-12-01 | v1.77.0 | Dead test helpers; delete when touching the file. |
| base-13 | unused | `^examples/` | @xichan96 (platform) | 2026-12-01 | v1.77.0 | Examples are compiled, not executed. |
| base-14 | unused | `turnSearchPageSize`, `executeToolWithTimeout`, `limitMemory`, `traceErrorPayload`, `executionDefaultTimeout`, `sendError`, `isSameHandler`, `matchKnowledgeQuery`, `makeUserIndexKey` | @xichan96 (platform) | 2026-12-01 | v1.76.0 | Delete or wire up each dead symbol. |

## 2. Strict configuration — pre-existing non-complexity rules

These predate the complexity gates and cover code that this round is not
allowed to edit. All are measured against `origin/main`.

| ID | Linter | Path / message | Owner | Opened | Target | Notes |
| --- | --- | --- | --- | --- | --- | --- |
| strict-01 | bodyclose | `session/transport/ws_test.go`: response body | @xichan96 (platform) | 2026-12-01 | keep | The response belongs to the upgraded connection; closing it is wrong. Documented in-config. |
| strict-02/03 | errcheck | `agent/engine/execution_stream.go`, `execution_tools.go`: hook callbacks | @xichan96 (platform) | 2026-12-01 | keep | Hooks are best-effort by contract; the error cannot abort a turn. |
| strict-04…11 | errcheck | `admin_test.go`, `sqlite_extra_test.go`, `transcript_test.go`, `lifecycle_test.go`, `store/sqlite_test.go`, `ws_test.go`, `eventbus_safety_test.go`, `mongodb/client_test.go`: `Close`/`Shutdown` | @xichan96 (platform) | 2026-12-01 | v1.77.0 | Test fixtures; convert to `t.Cleanup` with error assertions where cheap. |
| strict-12…15 | gosec | same fixtures: G104 | @xichan96 (platform) | 2026-12-01 | v1.77.0 | Duplicates errcheck; disappears with strict-04…11. |
| strict-16 | gosec | permissive fixture modes: G301/G306 | @xichan96 (platform) | 2026-12-01 | keep | The mode is the input under test, not a production default. |
| strict-17 | gosec | `session/factory/lifecycle.go`: G301 | @xichan96 (platform) | 2026-12-01 | v1.77.0 | Pre-existing 0755 home bootstrap; tighten with the factory cleanup. |
| strict-18/19 | gocritic | `session/factory/session.go`: ifElseChain/unlambda; `examples/agentapi/main.go`: exitAfterDefer | @xichan96 (platform) | 2026-12-01 | v1.76.0 | Scheduled with the factory/example cleanup. |
| strict-20…27 | revive | exported comments in `agent/conversation/snapshot.go`, `agent/engine/internal/stream/callback.go`, `session/factory/aliases.go`, `memadapter.go`, `session/store/sqlite.go`, `pkg/mcp/mcp.go`, `pkg/memkit/sqlite/phase2.go`, `web/ssrf` + `session/sandbox/forward` package comments | @xichan96 (platform) | 2026-12-01 | v1.76.0 | Add doc comments as files are touched. |

## 3. Complexity gates (new in this round)

`.golangci.strict.yml` now enables:

| Linter | Threshold |
| --- | --- |
| gocyclo | cyclomatic complexity ≤ 15 |
| funlen | ≤ 80 lines, ≤ 60 statements, comments ignored |
| gocognit | cognitive complexity ≤ 20 |

The strict job only reports lines new since `origin/main`. The v1.75 branch
already contains 76 findings at the moment the gates were enabled (22
production findings across 14 functions, 54 in test files), so those are
exempted as follows.

### 3.1 Test-file category exemption

`*_test.go` files are exempt from `gocyclo`, `funlen`, and `gocognit` only
(three rules, no other linter). Measured at enable time: 54 findings
(6 `funlen`, 41 `gocognit`, 7 `gocyclo`). Rationale: table-driven tests are
intentionally long and branchy, and the gates target production control flow.
This is a category policy, not a per-function exemption.

Owner: @xichan96 (platform) · Opened: 2026-12-01 · Review: quarterly
(next 2027-03-01). If test complexity becomes a maintenance problem, replace
this with per-file rules and split the worst offenders first.

### 3.2 Production functions

Each rule pins the exact function name; a new function in the same file is
still checked. Measured 2026-12-01 (`golangci-lint v2.15.0`).

| ID | Linter | File / function | Measured | Owner | Opened | Target |
| --- | --- | --- | --- | --- | --- | --- |
| cplx-01 | gocyclo | `agent/conversation/export.go` / `renderMessageMarkdown` | 20 | @xichan96 (platform) | 2026-12-01 | v1.77.0 |
| cplx-02 | gocognit | same | 25 | @xichan96 (platform) | 2026-12-01 | v1.77.0 |
| cplx-03 | gocyclo | `agent/engine/execution_messages.go` / `(*AgentEngine).prepareMessages` | 29 | @xichan96 (platform) | 2026-12-01 | v1.76.0 |
| cplx-04 | gocognit | same | 40 | @xichan96 (platform) | 2026-12-01 | v1.76.0 |
| cplx-05 | funlen | same | 118 lines | @xichan96 (platform) | 2026-12-01 | v1.76.0 |
| cplx-06 | gocyclo | `agent/engine/execution_messages.go` / `repairLLMMessageToolOrdering` | 23 | @xichan96 (platform) | 2026-12-01 | v1.76.0 |
| cplx-07 | gocognit | same | 46 | @xichan96 (platform) | 2026-12-01 | v1.76.0 |
| cplx-08 | gocognit | `agent/engine/execution_messages.go` / `repairToolPairing` | 24 | @xichan96 (platform) | 2026-12-01 | v1.76.0 |
| cplx-09 | gocognit | `agent/engine/internal/compact/compaction.go` / `TrimOlderImageParts` | 30 | @xichan96 (platform) | 2026-12-01 | v1.76.0 |
| cplx-10 | gocognit | `agent/extensions/scheduler/service.go` / `(*Service).newAgentEngine` | 21 | @xichan96 (platform) | 2026-12-01 | v1.77.0 |
| cplx-11/12 | gocognit | `scripts/check-godoc.go` / `scanPackage` (24), `undocumentedTopLevel` (37) | 24 / 37 | @xichan96 (platform) | 2026-12-01 | v1.77.0 |
| cplx-13 | funlen | `session/factory/factory.go` / `New` | 90 lines | @xichan96 (platform) | 2026-12-01 | v1.77.0 |
| cplx-14 | funlen | `session/factory/session.go` / `CreateSession` | 109 lines | @xichan96 (platform) | 2026-12-01 | v1.77.0 |
| cplx-15 | funlen | `session/factory/session.go` / `wrapSessionTools` | 84 statements | @xichan96 (platform) | 2026-12-01 | v1.77.0 |
| cplx-16 | gocyclo | `session/factory/session.go` / `wrapSessionTools` | 21 | @xichan96 (platform) | 2026-12-01 | v1.77.0 |
| cplx-17 | gocognit | same | 39 | @xichan96 (platform) | 2026-12-01 | v1.77.0 |
| cplx-18 | gocognit | `session/factory/internal/memadapter/memadapter.go` / `(*Adapter).SaveContext` | 42 | @xichan96 (platform) | 2026-12-01 | v1.76.0 |
| cplx-19 | funlen | `session/store/sqlite.go` / `Append` | 82 lines | @xichan96 (platform) | 2026-12-01 | v1.77.0 |
| cplx-20 | gocyclo | same | 20 | @xichan96 (platform) | 2026-12-01 | v1.77.0 |
| cplx-21 | gocognit | same | 24 | @xichan96 (platform) | 2026-12-01 | v1.77.0 |
| cplx-22 | gocyclo | `session/statedir/statedir.go` / `MigrateLegacy` | 18 | @xichan96 (platform) | 2026-12-01 | v1.77.0 |

The engine functions (cplx-03…09) are the highest priority: they sit on the
streaming/compaction hot path, and the v1.76.0 engine cleanup is the natural
place to split them. `prepareMessages` and `repairLLMMessageToolOrdering`
should be decomposed together because they share the message-history model.

## 4. Retiring an exemption

1. Fix the underlying code (or add a precise `//nolint:<linter> // reason`
   when the finding is a false positive).
2. Delete the matching rule from the config.
3. Delete or update the row here, keeping the measured value in the commit
   message.
4. Run both lint commands above and confirm zero findings before pushing.

## 5. Known tooling note

When the complexity rules were first added, golangci-lint v2.15.0 surfaced
three additional pre-existing `funlen` findings (`prepareMessages`,
`wrapSessionTools`, `Append`) only once an exclusion rule for the same linter
existed. The rules above therefore list every production function measured
with the rules enabled, not only those reported by the first probe run. If a
future golangci-lint release changes this behaviour, re-run the inventory with
`--max-issues-per-linter=0 --max-same-issues=0` and update this register.
