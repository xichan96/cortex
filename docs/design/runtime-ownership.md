# Runtime ownership

> Status: 2026-12-02. Decision record for the P8 runtime cleanup. Supersedes
> the "agent/runtime 去留" open item in `package-layout.md`.

## Decision

`agent/runtime` is **deleted**. Its transport-neutral session contract (the
`Runtime` interface, the event/entry model, dispositions and errors) moved to
`session/runtime`; the `SessionRuntime` adapter that implements it stays in
`session/client`. The in-process implementation (`MemoryRuntime`, `Driver`,
JSONL RPC server) and the generic HTTP/WS `gateway` were removed with the
package: none had an in-tree consumer, and `session/session` + `agentapi`
already own those responsibilities.

`session/runtime` is a single package with two clearly separated concerns:

| Concern | Files | Consumer |
|---|---|---|
| Transport-neutral runtime contract (`Runtime`, `Event`, `Entry`, `StateSnapshot`, payloads) | `protocol.go`, `event.go` | `session/client.SessionRuntime`, transports |
| Round lifecycle state machine, pump and watchdog helpers (`State`, `Round`, `Collect`) | `state.go`, `watchdog.go` | `agentapi.Manager` |

The snapshot type is `StateSnapshot`, not `State`, so the runtime view and the
round-slot state machine cannot be confused.

## Single owners

| Layer | Package | Owns | Must not |
|---|---|---|---|
| L3 session runtime contract | `session/runtime` | `Runtime` interface, event/entry wire model, round state machine, watchdog helpers | import `agent/`, `agentapi/`, or open transports |
| L3 client | `session/client` | `Client`, `ClientSession`, `SessionRuntime` adapter (event translation, settled/cancel/close semantics) | define a second runtime interface |
| L4 conversation protocol | `agentapi` | conversation CRUD, message persistence, broker, WS/HTTP transport, per-turn `EventMapper`, compaction policy | define a second runtime contract or re-implement event translation |
| L2 agent core | `agent/engine` | one agent turn (model + tools) | own session lifecycle or transports |

Rules:

1. Any new transport (HTTP, WS, JSONL, in-process SDK) is an I/O adapter over
   `session/runtime.Runtime` or `agentapi`. It must not introduce a new runtime
   interface.
2. `session/client.SessionRuntime` is the only production implementation of
   `session/runtime.Runtime`. If a second implementation is genuinely needed,
   it belongs in `session/`, not `agent/`.
3. `session/runtime` must stay free of transport and host dependencies
   (`go list -deps ./session/runtime` must not contain `agent/`, `agentapi/`,
   or an HTTP/WS library).

## Removed in this cleanup

| Removed | Reason |
|---|---|
| `agent/runtime.MemoryRuntime` + `Driver`/`RunRequest`/`RunResult` | Duplicated `session/session` + `agent/engine`; tests only |
| `agent/runtime.Server` (JSONL RPC) + client | No in-tree consumer |
| `agent/runtime/gateway` (HTTP/SSE, WS) | No in-tree consumer; `agentapi` owns the transport |
| Optional capability interfaces (`QueueController`, `Compactor`, `SessionController`, `CommandProvider`, `SessionManager`, `PromptHandler`) | Only implemented by the deleted `MemoryRuntime` |

## Migration

| v1.75.0 before | After |
|---|---|
| `runtime.Event`, `runtime.EventType`, payloads | `sessionruntime.Event`, `sessionruntime.EventType`, payloads (`github.com/xichan96/cortex/session/runtime`) |
| `runtime.Runtime`, `runtime.PromptInput`, `runtime.Message`, `runtime.Image` | same names in `session/runtime` |
| `runtime.State` | `sessionruntime.StateSnapshot` |
| `runtime.ErrBusy`, `ErrClosed`, `ErrNotStreaming`, `ErrEntryNotFound` | same names in `session/runtime` |
| `factory.NewSessionRuntime(cs)` | unchanged; returns the adapter over `session/runtime.Runtime` |
| `runtime.NewMemoryRuntime`, `runtime.Server`, `runtime/gateway` | deleted; mount `agentapi` (HTTP/WS) or write a host-specific adapter |

## Residual risk

- `README.md` / `README-CN.md` still describe `agent/runtime`; docs-only,
  tracked for the next docs pass (they were out of scope for this change).
- External (out-of-tree) users of `MemoryRuntime` or the JSONL RPC server must
  migrate to `agentapi` or keep a private adapter. v1.75.0 is the declared
  breaking window, so no compatibility shim is provided.
