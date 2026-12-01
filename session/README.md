# Session — Cortex Advanced Orchestration

<p align="center">
  <strong>English</strong> | <a href="README-CN.md">简体中文</a>
</p>

The session stack is the advanced orchestration layer of the [Cortex](https://github.com/xichan96/cortex) framework. It provides enterprise-grade session management, resource budgeting, loop detection, and tool orchestration capabilities for building production-ready AI agents. **Dino** is the assistant product built on top of this stack.

---

## Overview

The session stack extends the core Cortex agent capabilities with advanced features designed for production environments:

- **Multi-Session Management**: Handle multiple concurrent user sessions with isolated context
- **Resource Budgeting**: Prevent runaway costs with token, tool call, and time limits
- **Loop Detection**: Automatically detect and prevent repetitive action loops
- **Tool Approval Workflows**: Require human approval for dangerous operations
- **Task Queue**: Built-in priority queue for batch processing
- **Planner Mode**: Break down complex tasks into executable plans

---

## Features

### Session Management
- Channel-based input/output for non-blocking communication
- Observer pattern for real-time event subscription
- Automatic session cleanup and resource management

### Budget Control
- Configurable token limits per session
- Tool call count restrictions
- Time-based budget enforcement

### Loop Detection
- Semantic similarity detection for action patterns
- Configurable threshold and max repeat counts
- Automatic loop prevention with user notifications

### Tool System
- Built-in tools: `Read`, `Write`, `Edit`, `Bash`, `Glob`, `Grep`, `WebFetch`, `WebSearch`
- Extensible tool registry
- Dangerous tool approval workflows
- MCP (Model Context Protocol) support

### Planner Mode
- Step-by-step plan generation before execution
- Auto-approval option for trusted workflows
- Plan visualization through events

### Long-running tasks (`session/task`)
- **`session/task`**: neutral types (`Task`, `TaskConfig`, `StopReason`, checkpoint `TaskSession`, `SessionSwapper`, …)

### Chat history vs structured memory (naming)
- **`session/chatstore`**: per-session **chat transcript** `Provider` for the factory (`OpenSharedChatStore`, SQLite / in-memory backends)
- **`pkg/memkit`**: **preferences, knowledge, index, PageIndex** — structured memory; complements `chatstore`, different role

### Embedding the session stack in a host app (`mem`)
- **`session/mem`**: optional **memory ingest loop** and **memory tool** wiring over `memkit`. Conversation history is read from cortex's own chat SQLite by default, or from a host-supplied **`mem.IngestSource`** (set `MemLongTermConfig.IngestSource`, e.g. for a MySQL-backed host). Host supplies the LLM factory, paths, and logging via options; **`DisableIngest`** keeps Phase 1 running in exactly one factory in multi-factory deployments.

### On-disk state
State lives in the working directory under `.cortex/`: `sessions/` (chatstore and memory), `sessions/transcripts/` (JSONL transcripts), and `traces/` (context traces). `factory.New` migrates a legacy `./dino_sessions` tree once at startup (see `session/statedir`).

---

## Installation

```Bash
go get github.com/xichan96/cortex/session
```

---

## Quick Start

```go
package main

import (
    "context"
    "fmt"
    "log"

    "github.com/xichan96/cortex/session/client"
    "github.com/xichan96/cortex/session/config"
    "github.com/xichan96/cortex/session/factory"
)

func main() {
    // 1. Create configuration
    cfg := config.DefaultConfig()
    cfg.Provider.APIKey = "your-api-key"
    cfg.WorkspaceRoot = "/path/to/workspace"

    // 2. Create factory
    f, err := factory.New(cfg)
    if err != nil {
        log.Fatal(err)
    }
    defer f.Shutdown(context.Background())

    // 3. Create client
    c := client.NewClient(f)

    // 4. Create session
    sess, err := c.CreateSession(context.Background(), "session-1")
    if err != nil {
        log.Fatal(err)
    }

    // 5. Send message and get response
    ctx := context.Background()
    event, err := sess.SendAndWait(ctx, "List files in the current directory")
    if err != nil {
        log.Fatal(err)
    }

    fmt.Println("Response:", event.Content)
}
```

---

## Configuration

```yaml
# session.yaml
default_model: gpt-4o-mini
default_provider: openai
temperature: 0.7
max_tokens: 4096
timeout: 30s
max_iterations: 10

workspace_root: "."

# Tool configuration
tools:
  allowed:
    - Read
    - Write
    - Edit
    - Glob
    - Grep
    - Bash

  approval_required:
    - Bash
    - Write
    - Edit

# Loop detection
loop_detection:
  enabled: true
  max_repeats: 3
  similarity_threshold: 0.8

# Budget control
budget:
  enabled: true
  max_tokens: 100000
  max_tool_calls: 50
  max_time_ms: 300000

# Planner mode
planner_mode:
  enabled: false
  prompt_plan: "First, analyze the task and create a step-by-step plan."
  auto_approve: false
```

---

## Advanced Usage

### With Stream Events

```go
type StreamHandler struct{}

func (h *StreamHandler) SendStreamEvent(sessionID string, event interface{}) {
    // Handle stream events
}

f, _ := factory.New(cfg, factory.WithStreamEventSender(handler))
```

### With Task Queue

```go
import "github.com/xichan96/cortex/session/queue"

sess, _ := c.CreateSession(ctx, "queue-session", client.WithQueueEnabled(100, 10))
resultChan, _ := sess.Enqueue("task 1", queue.PriorityNormal)
result := <-resultChan
```

### With Event Observers

```go
sess.SubscribeFunc(func(event *session.Event) {
    switch event.Type {
    case session.EventTypeMessage:
        fmt.Println("Message:", event.Content)
    case session.EventTypeThinking:
        fmt.Println("Thinking:", event.Thinking)
    case session.EventTypeToolCall:
        fmt.Println("Tool:", event.ToolName)
    case session.EventTypeDone:
        fmt.Println("Done")
    }
})
```

---

## Core Types

| Type | Description |
|------|-------------|
| `client.Client` | Main entry point for session management |
| `session.Session` | Represents a single user conversation |
| `config.Config` | Configuration for the session factory |
| `session.Event` | Real-time event during execution |
| `client.Skill` | Custom prompt template for specific tasks |
| `client.Budget` | Resource usage tracking and limits |

---

## Architecture

```
session/
├── session.go       # Core session logic
├── event.go         # Event definitions
├── info.go          # Session info
├── planner.go       # Planner helper
├── client/          # Host-facing client and session management
├── factory/         # Session factory, tool registry, budget
├── config/          # Configuration types
├── queue/           # Task queue
├── task/            # Long-task types (Task, StopReason, SessionStore)
├── chatstore/       # Session chat transcript Provider (SQLite / in-memory)
├── mem/             # Memory ingest loop + memory tools (host-injected deps)
├── permission/      # Tool permission
├── policy/          # Command policy
├── sandbox/         # Sandboxed tool wrappers
├── agent/           # Subagent and prompts
├── tools/           # Registry, builtin, skill, MCP
├── trace/  verify/  # Context traces, verification
├── statedir/        # On-disk layout and legacy migration
└── proto/ store/ transport/ runtime/  # Protocol, persistence, transports
```

---

## License

MIT License - see [LICENSE](../LICENSE) for details.
