# Roadmap

## Positioning

Cortex is a **Go-native agent runtime**: embed it in an existing Go service,
run many concurrent sessions in one process, and speak standard protocols —
MCP (client), OpenTelemetry — without a Python runtime.

It is deliberately **not** a chain-builder breadth race. The differentiators
are embedding, concurrency, typed tool contracts, low-latency streaming, and
operational trust.

## P0 — Trust foundation (now → 1–2 sprints)

Goal: a Go team can depend on it without reading the source.

- [x] README Quick Start compiles in CI (`examples/quickstart`).
- [x] Layer-boundary CI gate and coverage floor.
- [x] Governance: `VERSIONING.md`, `CHANGELOG.md`, `CONTRIBUTING.md`,
  `SECURITY.md`, issue/PR templates.
- [ ] Freeze the v1.75.0 stable surface and publish a migration guide.
- [ ] Release discipline: tagged RC, generated release notes, no daily minors;
  keep Stable APIs source-compatible on the v1 module path.
- [x] `govulncheck` in CI; SBOM and signed release artifacts remain for the
  release workflow.
- [ ] OpenTelemetry GenAI semantic conventions (`gen_ai.*`) for LLM, tool, and
  turn spans.
- [ ] Prometheus metrics, pprof endpoint, audit log, cost accounting.
- [ ] Public reproducible benchmark + CI regression gate.
- [ ] Eval-as-code skeleton: datasets, fake LLM, golden traces, CI report.
- [x] Close the high/medium findings from the production review (shutdown lock
  boundaries, bounded WebFetch, process-level map growth, manager context).
- [ ] Remaining hardening: bounded eventbus async concurrency, fileops dedupe,
  scheduler split, csync lazy-load robustness.

## P1 — Integration (demand-driven)

Goal: integrate with the surrounding ecosystem where there is a concrete
design partner. No speculative protocol surface.

- Provider coverage: Gemini, Bedrock, Vertex, Azure, Ollama/vLLM; structured
  output, function calling, reasoning, multimodal parity.
- Typed tools: `Tool[In, Out]` with schema generation and an escape hatch.
- Deeper MCP **client** support (reconnect, auth, tool filtering).
- OpenTelemetry conformance tests and dashboards.

### Deferred until a design partner requires it

- MCP **Server** mode (exposing Cortex tools to other clients).
- A2A agent-to-agent protocol.
- AG-UI/SSE standard alignment.
- Multi-language runtime server and SDKs.
- Tool/skill registry and documentation site.

## P2 — Production reliability (1–2 quarters)

Goal: survive crash, restart, load, and hostile input.

- Durable execution: checkpoint/resume, tool idempotency, at-least-once
  semantics for long-running tasks.
- Deterministic replay: re-run inference/tool decisions from `session/trace`.
- Multi-tenant governance: per-tenant quotas, token/concurrency/memory limits,
  session-scoped maps instead of process globals.
- Real sandbox backends: seccomp/landlock, gVisor, microVM; egress policy;
  CPU/memory limits.
- Graceful-shutdown guarantees documented and load-tested.
- 10k-session load test and memory/throughput report.

## P3 — Ecosystem (continuous)

- Case studies: coding agent, on-call copilot, edge assistant.
- Documentation site and versioned guides once there is external adoption.
- Community governance: RFC process, maintainers, reproducible benchmarks.

## Non-goals

- Reimplementing every orchestration DSL.
- Bundling a Python runtime.
- MCP Server mode: Cortex remains an MCP client plus an embedded runtime. Hosts
  that need to expose tools should do so behind their own auth and gateway.
- A2A / AG-UI / multi-language runtime surfaces until a concrete design partner
  requires them.
- Shipping a general-purpose workflow engine.
