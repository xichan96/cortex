# Agent API Convergence (v1.75.0 breaking cleanup)

> Status: implemented (v1.75.0)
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
    Config       *types.AgentConfig
    Tools        []types.Tool
    Memory       types.MemoryProvider
    OutputParser types.OutputParser
    Hooks        hooks.Hooks
    RateLimiter  utils.RateLimiter
    ToolPipeline *pipeline.Pipeline
    SessionID    string
    Compaction   *CompactionOptions
    Callbacks    Callbacks // tool callback, stream sender, tracer, compaction observer
}

type Callbacks struct {
    ToolCallback       types.ToolCallback
    StreamSender       ResultSender
    Tracer             hooks.Tracer
    CompactionObserver func(reason string, result CompactResult)
}

func NewAgentEngine(model types.LLMProvider, opts Options) (*AgentEngine, error)
```

`Options.Tools` is the initial set. `AgentEngine.AddTools` remains as a
concrete (non-interface) method because `tool_search` discovers tools at
runtime; it is the only post-construction mutator the engine keeps.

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
| `engine.NewAgentEngine(llm, cfg)` | `engine.NewAgentEngine(llm, engine.Options{Config: cfg, …})` (now returns `(*AgentEngine, error)`) |
| `agent.SetTemperature(ctx, v)` | `cfg.Temperature = v` before construction |
| `agent.SetMemory(ctx, m)` | `Options.Memory` |
| `agent.SetOutputParser(ctx, p)` | `Options.OutputParser` |
| `agent.SetRateLimiter(ctx, l)` | `Options.RateLimiter` (nil = default token bucket) |
| `agent.SetToolCallback(ctx, cb)` / stream sender | `Options.Callbacks.ToolCallback` / `Options.Callbacks.StreamSender` |
| `agent.SetHooks(ctx, h)` | `Options.Hooks` |
| `agent.AddTool(ctx, t)` / `AddTools(ctx, ts)` | `Options.Tools`, or concrete `AgentEngine.AddTools(ts)` for runtime discovery |
| `agent.SetToolPipeline(p)` | `Options.ToolPipeline` |
| `agent.SetSessionID(id)` | `Options.SessionID` |
| `agent.SetCompactionOptions(o)` | `Options.Compaction` |
| `agent.SetCompactionObserver(f)` | `Options.Callbacks.CompactionObserver` |
| `agent.SetTracer(t)` | `Options.Callbacks.Tracer` |
| `dino.Config` / `dino.NewDinoFactory` | `session/config.Config` / `session/factory.New` |
| `dino.Client` / `dino.NewClient` | `session/client.Client` / `session/client.NewClient` |
| other `dino.*` aliases | import the owning subpackage |

## 5. Phases and acceptance

The one-time breaking change landed directly in its final form — there is no
compatibility constructor that accepts a bare `*types.AgentConfig`:

1. `engine.Options` + `NewAgentEngine(model, Options) (*AgentEngine, error)`
   replaced the old constructor.
2. Callbacks/hooks/tracer/rate-limit/tool-pipeline/compaction wiring moved to
   construction; `session/factory`, `session/agent`, the scheduler extension,
   examples and tests were migrated.
3. `Agent` shrank to Execute/ExecuteStream/Stop/Close.
4. `session/facade.go` was already deleted together with the `dino` tree.
5. All exported configuration setters were removed; `go build`, `go vet`,
   `go test -race ./...`, gofmt and the layer gate pass.

Acceptance:

- `Agent` interface has ≤5 methods and no setters.
- No exported `SetXxx(ctx context.Context, …)` configuration setter.
- `dino` root package no longer exists.
- Examples and docs compile; full race suite passes.
