# Observability, Benchmarks, and Eval (P0)

> Status: proposed
> Target: v2.0.0
> Scope: OpenTelemetry GenAI spans, Prometheus metrics, pprof, cost accounting,
> reproducible benchmarks, and eval-as-code. No behavior change when disabled.

## 1. Goals

A production operator must be able to answer, without reading Cortex source:

- Which turn/session is slow or stuck, and in which phase (LLM, tool, approval,
  compaction, persistence)?
- How many tokens and how much money did each tenant/session/tool consume?
- Did a model/tool change regress output quality or latency?
- Can a failing run be replayed and compared deterministically?

## 2. OpenTelemetry (GenAI semantic conventions)

Use `go.opentelemetry.io/otel`, `otel/sdk`, `otel/exporters/otlp/otlptrace`,
`otel/exporters/otlp/otlpmetric`. Default is a no-op provider (zero overhead).

### Spans

| Span | Where | Key attributes |
|---|---|---|
| `agent.turn` | `AgentEngine.Execute` / `ExecuteStream` | `gen_ai.system`, `gen_ai.request.model`, `agent.session_id`, `agent.turn_id`, `agent.stop_cause` |
| `gen_ai.chat` | `openStreamWithTrace` / blocking LLM call | `gen_ai.operation.name=chat`, `gen_ai.usage.input_tokens`, `output_tokens`, `gen_ai.response.finish_reasons` |
| `gen_ai.tool` | `runToolCallJob` / tool execution | `gen_ai.tool.name`, `gen_ai.tool.call.id`, `agent.tool.cached`, `agent.tool.duration_ms` |
| `agent.approval` | pipeline authorizer | `agent.approval.scope`, `agent.approval.allowed` |
| `agent.compaction` | memory compression | `agent.compaction.reason`, `agent.compaction.messages_before/after` |
| `agent.persist` | chatstore writes | `db.system`, `db.operation` |

Rules:

- Do not record prompt/completion bodies by default; add an opt-in
  `CaptureContent` flag (same trust boundary as trace capture).
- Propagate the turn context into tool execution (`context.WithSpan`), and ensure
  background compression starts a linked span, not the request span.
- On error, record status + exception event; never panic in instrumentation.
- `dino/trace` remains the detailed local JSONL record; OTel is the aggregate
  production telemetry.

### Metrics (Prometheus/OTLP)

- `cortex_turns_total{status,stop_cause}`
- `cortex_turn_duration_seconds` histogram (phase labels: llm/tool/approval/persist)
- `cortex_llm_tokens_total{provider,model,kind}` counter
- `cortex_tool_calls_total{tool,status,cached}` counter
- `cortex_tool_duration_seconds` histogram
- `cortex_active_sessions` gauge
- `cortex_background_shells` gauge
- `cortex_queue_depth{priority}` gauge / `cortex_queue_pending` gauge
- `cortex_compactions_total{reason,status}`

Expose `/metrics` and `/debug/pprof` only when explicitly enabled; hosts should
mount them behind their own auth.

### Cost accounting

`agent/types.Usage` already carries token counts; add a provider/model price
table and accumulate per turn/session/tenant. Expose the result through the
metrics and an optional `CostObserver` hook. Never hard-code prices in engine
logic.

## 3. Benchmarks

Add `bench/` scenarios using a deterministic fake LLM provider (no network):

1. Single turn, no tools.
2. Streaming turn with 1k chunks.
3. 10 parallel tool calls (concurrency-safe scheduling).
4. Compaction at 100k estimated tokens.
5. 1k sessions x 20 turns (lifecycle/memory), run with `-benchtime=...`.

Acceptance:

- `make bench` runs locally and in CI (short mode or a dedicated job).
- `benchstat` baseline committed under `bench/testdata/`; CI fails on >10%
  latency/allocation regression for stable benchmarks.
- Publish a `docs/benchmarks.md` with hardware, Go version, and results.

## 4. Eval as code

A minimal, vendor-neutral harness:

- Dataset: JSONL with `input`, optional `tools`, `expected`/rubric, metadata.
- Runner: `cortex eval run --dataset ... --provider fake|openai|anthropic`.
- Scorers: exact/substring, JSON schema, tool-call assertions, and optional
  LLM-as-judge behind an interface.
- Follow-up: CI job runs a golden dataset with the fake provider; real-provider
  evals run nightly with secrets.
- Store results as JSONL and diff against a baseline; fail on regression.

CLI shape (future `cmd/cortex`): `new`, `dev`, `run`, `eval`, `trace`,
`doctor`. `cmd/trace-replay` is the first step.

## 5. Phases

1. Telemetry interfaces + no-op default; OTel spans in engine/tool/pipeline.
2. Prometheus exporter, pprof, cost accounting, `/metrics` example.
3. Deterministic fake provider + bench scenarios + CI regression gate.
4. Eval harness + golden dataset + CI report.
5. OTel GenAI conformance tests and documentation.

## 6. Non-goals

- Replacing `dino/trace` (local forensic detail).
- Shipping a hosted observability backend.
- Evaluating arbitrary third-party frameworks.
