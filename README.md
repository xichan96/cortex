# CORTEX
![cortex-desc.png](docs/images/desc.png)
<p align="center">CORTEX is a high-performance AI Agent framework built in Go, engineered for the efficient integration and orchestration of Large Language Models (LLMs).</p>

<p align="center">
  <img alt="GitHub commit activity" src="https://img.shields.io/github/commit-activity/m/xichan96/cortex"/>
  <img alt="Github Last Commit" src="https://img.shields.io/github/last-commit/xichan96/cortex"/>
</p>

<p align="center">
  <a href="#overview">Overview</a>
  · <a href="#features">Features</a>
  · <a href="#quick-start">Quick Start</a>
  · <a href="#core-components">Core Components</a>
  · <a href="#dino">Dino</a>
  · <a href="#tools">Tools</a>
  · <a href="#agent-skills">Agent Skills</a>
  · <a href="#memory-system">Memory System</a>
  · <a href="#examples">Examples</a>
  · <a href="#runtime-transports">Runtime Transports</a>
  · <a href="#license">License</a>
</p>

<p align="center">
  English | <a href="README-CN.md">简体中文</a>
</p>

## Overview

By bridging the simplicity of a lightweight framework with the robustness of Go, CORTEX enables seamless integration with leading LLMs. It provides a comprehensive toolkit for building AI agents capable of complex tool execution and reasoning.

Designed for production environments, CORTEX prioritizes reliability, configurability, and resource efficiency. It empowers developers to build next-generation AI applications with the performance and safety guarantees inherent to the Go ecosystem.

**Design Philosophy**: CORTEX adopts a minimalist approach, focusing on streamlined integration and low resource footprint. The core packages stay dependency-light; storage, database and MCP integrations live in optional subpackages. This keeps the runtime small without giving up the full framework.

**`agent` vs `session`**: **`agent`** (`github.com/xichan96/cortex/agent`) is the baseline—when you do **not** need complex multi-turn chat with the model **autonomously deciding and chaining tools**, integrate it directly into your project: one-shot report generation, summarization, extraction, classification, structured output, etc., using `engine` + `model` and optional tools (no session stack required). **`session`** (`github.com/xichan96/cortex/session`) is the advanced stack for **intelligent agents** (assistants, IDE agents, bots): multi-turn dialogue, automatic tool decisions and multi-step execution, plus session isolation, budgets, approvals, and observability. **Dino** is the assistant product built on top of this session stack.

## Features

- **Intelligent Agent Engine**: A robust core for building agents with advanced reasoning and tool-calling capabilities.
- **Broad LLM Support**: Two wire protocols — OpenAI-compatible chat completions (OpenAI, DeepSeek, Volcengine, local gateways: configure `BaseURL` + `Model`) and native Anthropic Messages.
- **Multi-Modal Native**: Effortlessly process and generate text, images, and other media formats.
- **Dynamic Skills**: File-system-based skills with lazy loading; YAML frontmatter supports `paths`, `when_to_use`, and `allowed_tools`, with path-Glob filtering (`doublestar`) and optional symlink resolve / real-path dedupe in the loader.
- **Extensible Tooling**: `agent/tools/builtin` spans fs, search, shell/background jobs, web, tasks, and `mcp_client`; register custom `types.Tool` as needed.
- **Real-Time Streaming**: Full support for response streaming, enabling interactive, low-latency user experiences.
- **Hybrid Memory Architecture**: Full history plus rolling summaries, with asynchronous compression (mutex-serialized, turn-aware via `CompactAfterTurns`) so compress work does not overlap. Prompt assembly can trim recent chat to a rough token budget (`MaxBudgetTokens`, `RemainPromptTokens`). Providers may expose cheap `StoredMessageCount` for smarter gating. Compatible with MongoDB, Redis, MySQL, and SQLite.
- **Granular Configuration**: Extensive options to fine-tune agent behavior and performance.
- **Parallel Execution**: Efficiently execute multiple tool calls concurrently to minimize wait times.
- **Production-Grade Reliability**: Comprehensive error handling and retry mechanisms built for stability.
- **Session-stack production orchestration** (the basis of Dino): Multi-session isolation, real-time event subscription, token/tool/time budgets, loop detection, approval for risky tools, priority task queue, planner mode, and subagents; session snapshot save/restore (messages window, usage, memory turn counter); YAML memory tuning (`max_budget_tokens`, `compact_after_turns`) and optional subagent replay into parent memory; curated builtins plus MCP and skills integration.

## Architecture Overview

Cortex follows a modular architecture with the following key components:

> **Note**: The `agent` package speaks two native wire protocols — OpenAI chat completions and Anthropic Messages — and does not depend on LangChain.

```
cortex/
├── agent/             # L2: core agent framework (no session/agentapi dependency)
│   ├── engine/        # Agent loop, tool dispatch, compaction
│   ├── model/         # LLM providers (OpenAI-compatible, Anthropic)
│   ├── memory/        # Memory interfaces, recall and stores
│   ├── tools/         # Builtin tools, MCP, schema/parser/param
│   ├── pipeline/      # Tool-call pipeline (authorization, truncation, spill)
│   ├── policy/        # Command/path policies, permission evaluation
│   ├── approval/      # Approval broker and stores
│   ├── skills/ hooks/ question/ transcript/
│   ├── workspace/ execution/ conversation/  # Workspace, execution plane, session logic
│   ├── runtime/       # Transport-neutral runtime (stdio RPC, HTTP/WS)
│   └── types/ utils/ home/ extensions/ subagent/ task/
├── session/           # L3: session stack
│   ├── factory/ client/ config/  # Factory, host client, configuration
│   ├── proto/ store/ transport/ runtime/  # Protocol, persistence, transports
│   ├── agent/         # Subagent orchestration
│   ├── chatstore/ mem/ # Chat history and long-term memory
│   ├── tools/ permission/ policy/ sandbox/
│   └── queue/ trace/ task/ verify/
├── agentapi/          # L4: session protocol service (HTTP/WS, manager, autocompact)
├── pkg/               # L1: base libraries (errors, eventbus, logger, shell, sandbox, tokencount)
└── examples/          # Runnable examples
```

## Quick Start

### Installation

```Bash
go get github.com/xichan96/cortex
```

### Minimal Example

Create a weather-checking AI agent in seconds:

```go
package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/xichan96/cortex/agent/engine"
	"github.com/xichan96/cortex/agent/model"
	"github.com/xichan96/cortex/agent/model/providers/openai"
	"github.com/xichan96/cortex/agent/types"
)

func main() {
	// 1. Initialize LLM Provider (OpenAI-compatible protocol)
	key := os.Getenv("OPENAI_API_KEY")
	provider := openai.New(openai.Config{APIKey: key})
	m := model.ModelFor(provider, "gpt-4o-mini", model.APIOpenAICompletions, []model.Modality{
		model.ModalityText, model.ModalityImage,
	})
	llmProvider, err := model.NewEngineProvider(provider, m, model.EngineOptions{})
	if err != nil {
		panic(err)
	}

	// 2. Configure Agent
	agentConfig := types.NewAgentConfig()
	agentConfig.SystemMessage = "You are a helpful AI assistant."
	agentConfig.Timeout = 30 * time.Second

	// 3. Create Engine
	agentEngine, err := engine.NewAgentEngine(llmProvider, engine.Options{Config: agentConfig})
	if err != nil {
		fmt.Printf("Engine creation failed: %v\n", err)
		return
	}

	// 4. Execute
	result, err := agentEngine.Execute(context.Background(), types.NewAgentInput("What is the weather in New York?"), nil)
	if err != nil {
		fmt.Printf("Execution failed: %v\n", err)
		return
	}

	fmt.Printf("Response: %s\n", result.Output)
}

```

A single `AgentEngine` runs one turn at a time (`Execute`/`ExecuteStream` use an
`isRunning` CAS). Create one engine per concurrent conversation; the session
stack already does this per session.

### Run the examples

Cortex is a library-first project: there is no bundled runtime CLI or
standalone HTTP server. (`cmd/trace-replay` is a diagnostic tool for inspecting
trace files, not a product runtime.) The examples show the intended embedding
style:

```bash
go run ./examples/basic     # minimal agent loop
go run ./examples/session   # sessions, budget, approval
go run ./examples/skills    # dynamic skills
go run ./examples/scheduler # scheduled agent tasks
go run ./examples/agentapi  # HTTP/WS server with in-memory store
```

For an HTTP/WS product, import `github.com/xichan96/cortex/agentapi` and inject
persistence, an LLM runtime factory and the host's system prompt. The host owns
auth, provider configuration and product-specific routes.


## Runtime Transports

`agent/runtime` defines the transport-neutral session protocol: commands
(`prompt`, `steer`, `follow_up`, `abort`, `get_state`, `get_entries`, `settled`,
`clear_queue`), runtime events, and settled state. Two adapters ship with it:

- `agent/runtime.Server`: JSONL RPC over stdin/stdout, for hosts that expose a
  terminal/JSONL transport.
- `agent/runtime/gateway`: HTTP/SSE + WebSocket (`/rpc`, `/events`, `/ws`,
  `/health`) plus optional `/ui/*` approval relay, for any `runtime.Runtime`
  implementation such as `session.SessionRuntime`.

## Contributing

Issues and Pull Requests are welcome!

## License

MIT License
