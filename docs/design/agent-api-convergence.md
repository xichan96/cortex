# Agent API Convergence (v1.75.0 breaking cleanup)

> Status: accepted
> Target: v1.75.0
> Scope: `agent/engine.Agent`, `AgentEngine` construction, and the old `dino`
> root facade (now removed). This is a deliberate one-time breaking change; see `VERSIONING.md`.

## 1. Problems

- `Agent` has 22 methods, 16 of which are runtime setters.
- Almost every setter takes a `context.Context` even when it performs no I/O
  (`SetTemperature(ctx, …)`), which makes the contract look effectful and
  invites accidental cancellation.
- Engine state is mutated after construction, so behaviour depends on call
  order and is hard to test.
- `session/facade.go` re-exports 111 types and 59 functions, obscuring the real
  public surface.

## 2. Target contract

```go
type Agent interface {
    Execute(ctx context.Context, input types.AgentInput, previous []types.ToolCallData) (*types.AgentResult, error)
    ExecuteStream(ctx context.Context, input types.AgentInput, previous []types.ToolCallData) (<-chan types.StreamResult, error)
    Stop(ctx context.Context)
    Close(ctx context.Context) error
}
```

`AgentEngine` is constructed once with immutable-ish dependencies:

```go
type Options struct {
    Config      *types.AgentConfig
    Tools       []types.Tool
    Memory      types.MemoryProvider
    Hooks       hooks.Hooks
    RateLimiter utils.RateLimiter
    ToolPipeline *pipeline.Pipeline
    Callbacks    Callbacks // tool callback, stream sender, tracer, compaction observer
}

func NewAgentEngine(model types.LLMProvider, opts Options) (*AgentEngine, error)
```

Rules:

- Configuration, memory, tools, hooks, callbacks and tracer are set at
  construction. Per-turn values travel in `AgentInput`/context, not through
  engine mutation.
- No `SetXxx(ctx, …)` methods remain on the `Agent` interface. Concrete
  setters, if kept temporarily for internal wiring, are unexported or
  `Deprecated:` and not part of the interface.
- `Agent` stays small; `AgentEngine` may expose additional concrete methods
  (`Usage`, `Wait`, `CompactMemory`) without widening the interface.
- Every option is validated once in the constructor and returns an error
  instead of silently mutating state later.

## 3. The old dino facade (removed in v1.75.0)

- Delete `session/facade.go` and the root `dino` package (done in v1.75.0).
- Import `session/config`, `session/client`, `session/factory`, `session/policy` directly.
- Update `examples/session`, `session/task` and documentation to subpackages.
- No type aliases or forwarding functions are retained. This is intentional;
  see the migration guide.

## 4. Migration map

| Old | New |
|---|---|
| `engine.NewAgentEngine(llm, cfg)` | `engine.NewAgentEngine(llm, engine.Options{Config: cfg, …})` |
| `agent.SetTemperature(ctx, v)` | `cfg.Temperature = v` before construction |
| `agent.SetToolCallback(ctx, cb)` / stream sender | `Options.Callbacks` |
| `agent.SetHooks(ctx, h)` | `Options.Hooks` |
| `dino.Config` / `dino.NewDinoFactory` | `session/config.Config` / `session/factory.New` |
| `dino.Client` / `dino.NewClient` | `session/client.Client` / `session/client.NewClient` |
| other `dino.*` aliases | import the owning subpackage |

## 5. Phases and acceptance

1. Introduce `engine.Options` + constructor; keep `NewAgentEngine` temporarily
   as a wrapper that builds `Options` from `AgentConfig`.
2. Move callbacks/hooks/tracer/rate-limit wiring to construction; update
   `session/factory`, tests and examples.
3. Shrink `Agent` to Execute/ExecuteStream/Stop/Close; update consumers that
   stored `Agent` but called setters to use `*AgentEngine`/`Options`.
4. Delete `session/facade.go`; update `session/task` and `examples/session`.
5. Remove obsolete setters; run `go build`, `go vet`, `go test -race ./...`,
   gofmt and the layer gate.

Acceptance:

- `Agent` interface has ≤5 methods and no setters.
- No exported `SetXxx(ctx context.Context, …)` configuration setter.
- `dino` root package no longer exists.
- Examples and docs compile; full race suite passes.
