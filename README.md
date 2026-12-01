# CORTEX

<p align="center"><img src="docs/images/cortex-overview.png" alt="CORTEX overview"></p>
<p align="center">CORTEX is a Go-native AI agent framework: one engine for one-shot calls, and a session stack for multi-step agents in production.</p>

<p align="center">
  <img alt="GitHub commit activity" src="https://img.shields.io/github/commit-activity/m/xichan96/cortex"/>
  <img alt="Github Last Commit" src="https://img.shields.io/github/last-commit/xichan96/cortex"/>
</p>

<p align="center">
  <a href="#overview">Overview</a>
  · <a href="#features">Features</a>
  · <a href="#architecture">Architecture</a>
  · <a href="#quick-start">Quick Start</a>
  · <a href="#session-stack">Session Stack</a>
  · <a href="#tools">Tools</a>
  · <a href="#agent-skills">Agent Skills</a>
  · <a href="#task-scheduling-xcron">Scheduling</a>
  · <a href="#memory">Memory</a>
  · <a href="#examples">Examples</a>
  · <a href="#runtime-transports">Runtime Transports</a>
  · <a href="#license">License</a>
</p>

<p align="center">
  English | <a href="README-CN.md">简体中文</a>
</p>

## Overview

CORTEX offers two entry points over the same engine, so you can start small and add orchestration only when the job needs it.

**`agent` vs `session`**:

- **`agent`** (`github.com/xichan96/cortex/agent`) is the baseline. Use it directly when you do **not** need a multi-turn conversation where the model autonomously decides and chains tools: one-shot report generation, summarization, extraction, classification, structured output, and similar tasks, with `engine` + `model` and optional tools. No session stack required.
- **`session`** (`github.com/xichan96/cortex/session`) is the advanced stack for agents that run a loop: multi-turn dialogue, automatic tool decisions and multi-step execution, plus session isolation, budgets, approvals and observability.

**Design philosophy**: CORTEX is library-first. There is no bundled CLI or standalone HTTP server; the host imports the framework, injects persistence and providers, and keeps auth, product routes and UI in its own code. Core packages stay dependency-light, while storage, database and MCP integrations live in optional subpackages.

## Features

- **Agent engine**: a robust core for reasoning and tool calling.
- **Two wire protocols**: OpenAI-compatible chat completions (OpenAI, DeepSeek, Volcengine, local gateways — configure `BaseURL` + `Model`) and native Anthropic Messages.
- **Multi-modal**: process text and images through the same model abstraction.
- **Dynamic skills**: file-system-based skills with lazy loading; YAML frontmatter supports `paths`, `when_to_use` and `allowed_tools`, with path-Glob filtering (`doublestar`) and optional symlink resolution / real-path dedupe.
- **Extensible tooling**: `agent/tools/builtin` covers fs, search, shell/background jobs, web, tasks, questions and `mcp_client`; register your own `types.Tool` as needed.
- **Real-time streaming**: response streaming end to end for interactive applications.
- **Hybrid memory**: full history plus rolling summaries, with asynchronous compaction (mutex-serialized, turn-aware via `CompactAfterTurns`). Prompt assembly can trim recent chat to a rough token budget (`MaxBudgetTokens`, `RemainPromptTokens`). Providers may expose a cheap `StoredMessageCount` for smarter gating. Works with MongoDB, Redis, MySQL and SQLite.
- **Granular configuration**: fine-grained options for agent behavior and performance.
- **Parallel execution**: multiple tool calls execute concurrently.
- **Production reliability**: comprehensive error handling and retry mechanisms.
- **Session-stack orchestration**: multi-session isolation, real-time event subscription, token/tool/time budgets, loop detection, approval for risky tools, priority task queue, planner mode and subagents; session snapshot save/restore (message window, usage, memory turn counter); YAML memory tuning (`max_budget_tokens`, `compact_after_turns`) and optional subagent replay into parent memory; built-in tools plus MCP and Skills integration.

## Architecture

<p align="center"><img src="docs/images/cortex-architecture.png" alt="CORTEX architecture"></p>

CORTEX is split into four layers. Dependencies point upward: the host imports downward, and **L2 never imports L3 or L4**.

- **L1 `pkg`** — base libraries: `errors`, `eventbus`, `logger`, `shell`, `sandbox`, `tokencount`, `xcron`, `memkit`, `file`, `csync`, `sets`, `middle`, `telemetry`.
- **L2 `agent`** — core agent framework: engine loop, model providers, tools, pipeline/policy, memory, skills, workspace and execution. Usable on its own.
- **L3 `session`** — session stack: lifecycle, runtime contract, state and I/O, governance (budgets, approvals, loop detection, queues, subagents, planner, sandbox).
- **L4 `agentapi`** — session protocol service: manager, HTTP/WebSocket, event broker, watchdog and compaction; storage is injected by the host.

The layer boundary is enforced in CI by the `Check layer boundaries` step.

## Quick Start

### Installation

```bash
go get github.com/xichan96/cortex
```

### Minimal example

Create a weather-checking agent:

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
	// 1. Initialize the LLM provider (OpenAI-compatible protocol)
	key := os.Getenv("OPENAI_API_KEY")
	provider := openai.New(openai.Config{APIKey: key})
	m := model.ModelFor(provider, "gpt-4o-mini", model.APIOpenAICompletions, []model.Modality{
		model.ModalityText, model.ModalityImage,
	})
	llmProvider, err := model.NewEngineProvider(provider, m, model.EngineOptions{})
	if err != nil {
		panic(err)
	}

	// 2. Configure the agent
	agentConfig := types.NewAgentConfig()
	agentConfig.SystemMessage = "You are a helpful AI assistant."
	agentConfig.Timeout = 30 * time.Second

	// 3. Create the engine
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
go run ./examples/basic        # minimal agent loop
go run ./examples/quickstart   # the minimal example above, compiled by CI
go run ./examples/session      # sessions, budgets, approvals
go run ./examples/skills       # dynamic skills
go run ./examples/scheduler    # scheduled agent tasks
go run ./examples/agentapi     # HTTP/WS server with an in-memory store
go run ./examples/minimal-host # production-shaped host wired through sessionruntime
```

For an HTTP/WS product, import `github.com/xichan96/cortex/agentapi` and inject
persistence, an LLM runtime factory and the host's system prompt. The host owns
auth, provider configuration and product-specific routes.

## Session Stack

The [`session` stack](session/README.md) builds **agent products**: multi-turn
conversation where the model decides whether to call tools, which ones, and how
to chain steps, while the stack supplies the controls a product needs in
production.

### Positioning

- **`agent`**: baseline integration; single requests, batch processing, one-shot
  generation, simple APIs. Components: LLM provider, engine, skills, memory
  provider, hooks, built-in tools.
- **`session`**: agent-shaped workloads; multi-turn plus an automatic tool
  decision/execution loop. Includes `factory.New` / `client.NewClient` /
  `Session`, an event bus, `DefinedTool` and tool callbacks, per-tool timeouts
  and global budgets, loop detection, allow/deny lists and approvals, SQLite
  memory, subagents and Manager, plus optional `queue` batching and Planner.

### Sessions and observability

- Each session has an isolated context; `Send` / `SendAndWait` drive one or more
  tool loops.
- `Subscribe` / `SubscribeFunc` stream `Message`, `Thinking`, `ToolCall`, `Done`
  and other events for terminal UIs, logging and telemetry.
- A streaming event sender can be injected through factory options to connect
  to your own SSE/WebSocket pipeline.

### Tools and security

- `Config.Tools`: `Allowed` / `Denied` / `ApprovalRequired`; `ToolTimeouts` and
  `ToolTimeoutCalculator` refine timeouts per tool and input.
- `defined_tool`: `DefinedTool`, `ToolContext` and an approval store (risky
  operations can block for human confirmation).
- Built-in tools cover file read/write/edit, `Grep`/`Glob`, `command`,
  `WebFetch`/`WebSearch`, and more; MCP servers and directory-based Skills
  (`cfg.Skills`) can be attached.

### Resources and stability

- **Budget**: caps tokens, tool calls and wall-clock time to prevent runaway
  consumption.
- **Memory tuning (YAML / factory)**: `memory.max_budget_tokens`,
  `memory.compact_after_turns`; subagent history limit (default 48); optional
  `replay_to_parent_memory` writes subagent tasks and outputs (truncated) into
  the parent session memory.
- **Session snapshots**: save/restore the message window, cumulative usage and
  the engine's memory compaction turn counter.
- **Loop detection**: `LoopDetection` interrupts repetitive loops based on
  semantic similarity and repeat counts.
- **Planner mode**: `PlannerMode` can produce a step plan before execution, with
  optional auto-approval.

### Minimal usage

```bash
go get github.com/xichan96/cortex/session
```

```go
package main

import (
	"context"
	"fmt"
	"log"

	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/session/client"
	"github.com/xichan96/cortex/session/config"
	"github.com/xichan96/cortex/session/factory"
)

func main() {
	cfg := config.DefaultConfig()
	cfg.Provider.APIKey = "your-api-key"
	cfg.WorkspaceRoot = "/path/to/workspace"

	f, err := factory.New(cfg)
	if err != nil {
		log.Fatal(err)
	}
	defer f.Shutdown(context.Background())

	c := client.NewClient(f)
	sess, err := c.CreateSession(context.Background(), "sid-1")
	if err != nil {
		log.Fatal(err)
	}
	ev, err := sess.SendAndWait(context.Background(), types.NewAgentInput("List the current directory"))
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(ev.Content)
}
```

See [session/README.md](session/README.md) for the full configuration, queues,
subagents and event types; a runnable example lives in
[examples/session](examples/session).

## Tools

Built-in tools live in `agent/tools/builtin/`, grouped by subpackage. Implement
`types.Tool` and register it with the engine to enable it (the default set
depends on your agent configuration).

| Directory | Tools |
|-----------|-------|
| `fs/` | `Read`, `Write`, `Edit`, `file` |
| `search/` | `Glob`, `Grep` |
| `runtime/` | `command` (local shell), `question` (ask the user), `job_kill`, `job_output` (background jobs), `tool_search` |
| `task/` | `todo` (in-process tasks: ID, pending / in_progress / completed / cancelled; list and update) |
| `web/` | `WebSearch`, `WebFetch` |
| `system/` | `get_time` |
| `mcp/` | `mcp_client` (connect to an external MCP server) |

### Custom tools

Implement the `types.Tool` interface:

```go
type MyTool struct{}

func (t *MyTool) Name() string { return "my_tool" }
func (t *MyTool) Description() string { return "A custom tool" }
func (t *MyTool) Execute(ctx context.Context, input map[string]interface{}) (interface{}, error) {
    // business logic
    return "result", nil
}
```

## Agent Skills

CORTEX implements a **file-system-based skill system** that extends an agent
without recompiling code.

### How it works

1. **Define**: create a `SKILL.md` file in a skills directory (for example
   `./skills/my-skill/SKILL.md`).
2. **Describe**: use Markdown to describe the task and provide runnable examples
   (`curl`, SQL, ...). Optional YAML frontmatter can set `name`, `description`,
   `paths` (Glob for applicable paths), `when_to_use` and `allowed_tools`;
   after filtering by the active paths, only matching skills are merged into
   the system prompt.
3. **Discover**: scan the skills directory (optionally resolving symlinks and
   deduplicating by real path) and inject applicable skills.
4. **Execute**: the agent follows the `SKILL.md` instructions.

### Example (`skills/weather/SKILL.md`)

````markdown
---
name: weather
description: Get current weather using command line tools.
---

# Weather

To check the weather, use `curl` with wttr.in:

```bash
curl -s "wttr.in/New+York?format=3"
```
````

This turns any CLI tool, API or script into a first-class agent capability.

## Task Scheduling (xcron)

CORTEX includes a task scheduler (`pkg/xcron`, wired through
`agent/extensions/scheduler`) that lets an agent manage scheduled work. The
agent is not limited to immediate requests; it can handle periodic and delayed
tasks.

- **Modes**:
  - `oneshot`: run once after a delay (for example, "remind me in 10 minutes").
  - `periodic`: run on an interval (for example, every 2 hours).
  - `cron`: precise scheduling from a cron expression (for example, every day
    at 08:00).
- **Persistence**: jobs survive process restarts.
- **Agent-driven**: built-in tools `schedule_job`, `list_jobs`, `delete_job` and
  `stop_job` let the agent create, inspect, cancel and stop jobs.

Example:

> "Every morning at 09:00, summarize yesterday's Hacker News highlights."

The agent calls `schedule_job`:

```json
{
  "name": "hn_daily_summary",
  "type": "cron",
  "schedule": "0 0 9 * * *",
  "payload": "Summarize yesterday's Hacker News highlights and send them to me.",
  "task_type": "agent_task"
}
```

A runnable example lives in [examples/scheduler](examples/scheduler).

## Memory

CORTEX uses a **hybrid memory architecture** to balance token consumption and
context loss in long conversations.

### Design

1. **Raw history**: the full interaction record is preserved (read paths are
   usually windowed, depending on the backend).
2. **Rolling summary**: background asynchronous compaction; can be gated by
   turn count (`CompactAfterTurns`) and optionally message count.
3. **Smart retrieval**: combine summary plus recent chat; recent chat can be
   trimmed to a rough token budget before the request (`MaxBudgetTokens`,
   `RemainPromptTokens`; estimation lives in `agent/types`).
4. **Asynchronous**: summaries and compaction run in the background with panic
   recovery and locks, so they do not contend with user turns.

### Storage backends

Switch backends with configuration:

- **Memory (default)**: in-process, useful for tests.
- **Redis**: high-performance key/value store, recommended for production.
- **MongoDB**: flexible document storage.
- **MySQL / SQLite**: relational database support.

```go
import (
	"github.com/redis/go-redis/v9"

	"github.com/xichan96/cortex/agent/engine"
	redismemory "github.com/xichan96/cortex/agent/memory/providers/redismemory"
)

redisClient := redis.NewClient(&redis.Options{Addr: "localhost:6379"})
memory := redismemory.NewRedisMemoryProvider(redisClient, "session-id")
agentEngine, err := engine.NewAgentEngine(llmProvider, engine.Options{
	Config: agentConfig,
	Memory: memory,
})
if err != nil {
	panic(err)
}
```

## Examples

- [Basic](examples/basic): minimal agent loop.
- [Quickstart](examples/quickstart): the README example, compiled by CI.
- [Session](examples/session): the session stack (sessions, budgets, tool approvals).
- [Agent Skills](examples/skills): load and use dynamic skills.
- [Scheduler](examples/scheduler): scheduled tasks with xcron.
- [AgentAPI](examples/agentapi): HTTP/WS server with an in-memory store.
- [Minimal host](examples/minimal-host): production-shaped host wired through
  `sessionruntime`.
- [CHANGELOG.md](CHANGELOG.md): release notes and migration details.

## Runtime Transports

`session/runtime` defines the transport-neutral session contract: commands
(`prompt`, `steer`, `follow_up`, `abort`), an append-only entry log, a totally
ordered event stream and settled state. Transports are thin I/O adapters over
this interface and must not duplicate agent logic:

- **`agentapi`** exposes HTTP JSON endpoints (`/conversations`, messages, read,
  stop and question answers) plus a WebSocket endpoint (`/ws`).
- **`session/transport`** provides the WebSocket transport used by hosts.
- **In-process**: `session/client` drives a session directly, without a
  transport.
- **`agentapi/sessionruntime`** adapts a session to the runtime contract for
  hosts that need the HTTP/WS surface.

`cmd/trace-replay` is a diagnostic CLI for inspecting `session/trace` JSONL
files; it is not a product runtime.

## Contributing

Issues and Pull Requests are welcome!

## License

MIT License
