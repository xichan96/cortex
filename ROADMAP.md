# Roadmap

## Positioning

Cortex is a **Go-native agent runtime**: embed it in an existing Go service,
run many concurrent sessions in one process, and speak standard protocols —
MCP, A2A, OpenTelemetry — without a Python runtime.

It is deliberately **not** a chain-builder breadth race. The differentiators
are embedding, concurrency, typed tool contracts, low-latency streaming, and
operational trust.

## P0 — Trust foundation (now → 1–2 sprints)

Goal: a Go team can depend on it without reading the source.

- [x] README Quick Start compiles in CI (`examples/quickstart`).
- [x] Layer-boundary CI gate and coverage floor.
- [x] Governance: `VERSIONING.md`, `CHANGELOG.md`, `CONTRIBUTING.md`,
  `SECURITY.md`, issue/PR templates.
- [ ] Freeze the v2.0.0 stable surface and publish a migration guide.
- [ ] Release discipline: tagged RC, generated release notes, no daily minors.
- [ ] `govulncheck` in CI; SBOM and signed release artifacts.
- [ ] OpenTelemetry GenAI semantic conventions (`gen_ai.*`) for LLM, tool, and
  turn spans.
- [ ] Prometheus metrics, pprof endpoint, audit log, cost accounting.
- [ ] Public reproducible benchmark + CI regression gate.
- [ ] Eval-as-code skeleton: datasets, fake LLM, golden traces, CI report.
- [ ] Close the high/medium findings from the production review (shutdown lock
  boundaries, bounded WebFetch, process-level map growth, manager context).

## P1 — Interoperability (1 quarter)

Goal: be usable from the surrounding ecosystem, not only from Go code.

- MCP **Server** mode (expose Cortex tools/agents to Claude Desktop, IDEs, and
  other MCP clients) in addition to the existing MCP client.
- A2A agent-to-agent protocol.
- AG-UI/SSE event alignment for `agent/runtime/gateway`.
- Multi-language runtime server (gRPC/HTTP) so Python/TS teams can call the Go
  runtime.
- Provider coverage: Gemini, Bedrock, Vertex, Azure, Ollama/vLLM; structured
  output, function calling, reasoning, multimodal parity.
- Typed tools: `Tool[In, Out]` with schema generation and an escape hatch.

## P2 — Production reliability (1–2 quarters)

Goal: survive crash, restart, load, and hostile input.

- Durable execution: checkpoint/resume, tool idempotency, at-least-once
  semantics for long-running tasks.
- Deterministic replay: re-run inference/tool decisions from `dino/trace`.
- Multi-tenant governance: per-tenant quotas, token/concurrency/memory limits,
  session-scoped maps instead of process globals.
- Real sandbox backends: seccomp/landlock, gVisor, microVM; egress policy;
  CPU/memory limits.
- Graceful-shutdown guarantees documented and load-tested.
- 10k-session load test and memory/throughput report.

## P3 — Ecosystem (continuous)

- Documentation site and versioned guides.
- Tool/skill registry, SDKs, showcase projects.
- Case studies: coding agent, on-call copilot, edge assistant.
- Community governance: RFC process, maintainers, reproducible benchmarks.

## Non-goals

- Reimplementing every orchestration DSL.
- Bundling a Python runtime.
- Shipping a general-purpose workflow engine.
