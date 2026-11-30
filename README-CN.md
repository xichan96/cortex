# CORTEX
![cortex-desc.png](docs/images/desc.png)
<p align="center">CORTEX 是一个基于 Go 语言构建的高性能 AI Agent 框架，专为高效集成大型语言模型 (LLM) 而设计。</p>

<p align="center">
  <img alt="GitHub commit activity" src="https://img.shields.io/github/commit-activity/m/xichan96/cortex"/>
  <img alt="Github Last Commit" src="https://img.shields.io/github/last-commit/xichan96/cortex"/>
</p>

<p align="center">
  <a href="#概述">概述</a>
  · <a href="#特性">特性</a>
  · <a href="#快速开始">快速开始</a>
  · <a href="#核心组件">核心组件</a>
  · <a href="#dino-高级编排">Dino 高级编排</a>
  · <a href="#工具生态">工具生态</a>
  · <a href="#技能系统-agent-skills">技能系统</a>
  · <a href="#记忆系统">记忆系统</a>
  · <a href="#示例">示例</a>
  · <a href="#运行时传输">运行时传输</a>
  · <a href="#许可证">许可证</a>
</p>

<p align="center">
  <a href="README.md">English</a> | 简体中文
</p>

## 概述

CORTEX 旨在融合轻量级框架的易用性与 Go 语言的稳健性能。它不仅提供了与各类主流 LLM 的深度集成，还内置了一套完整的工具链，助力开发者快速构建具备复杂工具调用能力的 AI Agent。

与传统框架相比，CORTEX 更专注于生产环境的落地，具备工业级的错误处理机制、灵活的配置系统以及极致的资源利用率。得益于 Go 语言的并发优势，CORTEX 能够为下一代 AI 应用提供卓越的性能表现和安全保障。

设计理念上，CORTEX 侧重于轻量化和易集成性。针对无需复杂流程编排的场景，CORTEX 摒弃了繁重的依赖和配置负担，在保留核心 Agent 能力的同时，大幅降低了集成门槛和资源占用，是构建高效、嵌入式 AI 应用的理想选择。

**`agent` 与 Dino**：**`agent`**（`github.com/xichan96/cortex/agent`）是基础用法——不需要复杂多轮对话与「模型自动决策并连续调用工具」时，直接集成进业务项目即可：例如单次调用生成报告、摘要、抽取、分类、结构化输出等，用 `engine` + `llm` + 可选工具，不必引入 Dino。**Dino**（`github.com/xichan96/cortex/dino`）是高级用法——面向多轮对话、自动决策并多步工具调用的**智能体**（助手、IDE Agent、客服机器人等），并叠加上下文隔离、预算、审批、事件观测等治理能力。

## 特性

- **智能代理引擎**：核心引擎支持复杂的工具调用与逻辑推理，轻松构建智能 Agent。
- **广泛的 LLM 支持**：只保留两种协议——OpenAI-compatible chat completions（OpenAI、DeepSeek、火山引擎、本地网关等通过 `BaseURL` + `Model` 配置）与原生 Anthropic Messages。
- **多模态交互**：原生支持文本、图像等多模态数据的处理与交互。
- **动态技能 (Skills)**：基于文件系统的技能与懒加载；YAML 头可配置 `paths`、`when_to_use`、`allowed_tools`，支持路径 Glob（`doublestar`）过滤，加载器可选解析符号链接与按真实路径去重。
- **开放工具生态**：`agent/tools/builtin` 覆盖文件、搜索、Shell/后台任务、网络与 Web、Docker、邮件、数学及 `mcp_client`；可自注册工具扩展。
- **实时流式响应**：全链路支持流式 (Streaming) 传输，为交互式应用提供丝滑的用户体验。
- **混合记忆架构**：“全量记录 + 滚动摘要”，异步压缩经互斥与按轮计数（`CompactAfterTurns`）避免重叠；组 prompt 时可按粗略 Token 预算裁剪近期对话（`MaxBudgetTokens`、`RemainPromptTokens`）；Provider 可实现廉价 `StoredMessageCount` 辅助门控。支持 LangChain、MongoDB、Redis、MySQL 及 SQLite。
- **灵活配置**：提供细粒度的配置选项，满足对 Agent 行为的精准控制需求。
- **高并发工具调用**：支持并行执行多个工具调用，显著提升任务处理效率。
- **企业级错误处理**：内置完善的错误重试与降级机制，确保系统稳健运行。
- **Dino 生产编排**：多会话隔离、实时事件订阅、Token/工具/时间预算、循环检测、危险工具审批、优先任务队列、计划模式与子代理；会话快照保存/恢复（消息窗口、用量、记忆压缩轮次计数）；YAML 记忆调优（`max_budget_tokens`、`compact_after_turns`）及可选子代理结果回灌父会话记忆；内置工具与 MCP、Skills 集成。

## 架构概述

Cortex 采用模块化架构设计，核心组件如下：

> **注**：`agent` 包原生支持两种线路协议——OpenAI chat completions 与 Anthropic Messages，不依赖 LangChain。

```
cortex/
├── agent/             # 核心代理功能
│   ├── engine/       # 代理引擎实现
│   ├── llm/          # LLM 提供商集成
│   ├── skills/       # 技能加载与管理（含 prompt/ 模板）
│   ├── tools/        # 工具生态系统（MCP、HTTP、内置工具）
│   ├── types/        # 核心类型定义
│   ├── providers/    # 外部服务提供商（记忆、LLM 适配等）
│   ├── hooks/        # 生命周期钩子
│   ├── runtime/      # 传输中性的运行时（stdio RPC、HTTP/WS gateway）
│   └── utils/        # 限流、循环检测、权限、预算等工具
├── dino/             # 高级编排（Client/Factory、预算、审批、队列、事件总线）
│   ├── agent/        # 子代理与提示模板
│   ├── session/      # 会话实现与计划辅助
│   ├── memory/       # 记忆管理（如 SQLite）
│   ├── queue/        # 优先任务队列
│   ├── tools/        # 工具注册、内置工具、MCP、技能工具
│   └── permission/   # 工具权限与审批
└── examples/         # 示例应用程序
```

## 快速开始

### 安装

```Bash
go get github.com/xichan96/cortex
```

### 极简示例

以下代码展示了如何快速构建一个具备天气查询能力的 AI Agent：

```go
package main

import (
	"context"
	"fmt"
	"time"

	"github.com/xichan96/cortex/agent/engine"
	"github.com/xichan96/cortex/agent/model"
	"github.com/xichan96/cortex/agent/model/providers/openai"
	"github.com/xichan96/cortex/agent/types"
)

func main() {
	// 1. 初始化 LLM Provider（OpenAI-compatible 协议）
	provider := openai.New(openai.Config{APIKey: "your-api-key"})
	m := model.ModelFor(provider, "gpt-4o-mini", model.APIOpenAICompletions, []model.Modality{
		model.ModalityText, model.ModalityImage,
	})
	llmProvider, err := model.NewEngineProvider(provider, m, model.EngineOptions{})
	if err != nil {
		panic(err)
	}

	// 2. 配置 Agent
	agentConfig := types.NewAgentConfig()
	agentConfig.SystemMessage = "你是一个有帮助的 AI 助手。"
	agentConfig.Timeout = 30 * time.Second

	// 3. 创建引擎实例
	agentEngine := engine.NewAgentEngine(llmProvider, agentConfig)

	// 4. 执行任务
	result, err := agentEngine.Execute(context.Background(), "今天纽约的天气怎么样？", nil)
	if err != nil {
		fmt.Printf("执行失败: %v\n", err)
		return
	}

	fmt.Printf("回复: %s\n", result.Output)
}
```

### 运行 CLI

Cortex 提供了一个基于 Dino 会话的 CLI：

```Bash
# 单轮对话；运行时事件以 JSONL 输出
go run ./cmd/cortex -prompt "纽约天气怎么样？" -provider openai -model gpt-4.1

# 在 stdin/stdout 上使用 JSONL RPC
go run ./cmd/cortex -mode rpc

# 独立 HTTP/SSE/WebSocket 后端（开箱即用）
go run ./cmd/cortex -mode serve
```

API Key 会从 `CORTEX_API_KEY`，或按 provider 从 `OPENAI_API_KEY`
（OpenAI-compatible 协议，含 DeepSeek / 火山引擎）/ `ANTHROPIC_API_KEY` /
`ANTHROPIC_AUTH_TOKEN` 读取。通过 `-config` 传入的 YAML 会叠加在
`dino.DefaultConfig()` 之上。

### 独立后端（serve）

`-mode serve` 启动一个多会话 HTTP 后端，默认监听 `127.0.0.1:8080`，会话持久化到
`./.cortex/sessions`，工作区为当前目录。最简用法：

```bash
export ANTHROPIC_API_KEY=...            # 或 OPENAI_API_KEY / CORTEX_API_KEY
go run ./cmd/cortex -mode serve

# 一次性 SSE 对话（推荐；流结束自动断开）
curl -N -X POST http://127.0.0.1:8080/chat \
  -H 'Content-Type: application/json' \
  -d '{"text":"用一句话介绍这个目录"}'

# 多会话
curl -s -X POST http://127.0.0.1:8080/sessions -d '{"id":"demo"}'
curl -N -X POST http://127.0.0.1:8080/sessions/demo/chat \
  -H 'Content-Type: application/json' -d '{"text":"继续"}'
curl -s http://127.0.0.1:8080/sessions
```

端点：

- `GET /health` 健康检查
- `GET|POST /sessions`、`GET|DELETE /sessions/{id}` 会话管理
- `POST /chat`、`POST /sessions/{id}/chat` 一次性 SSE 对话
- `POST /sessions/{id}/rpc`、`GET /sessions/{id}/events`、`GET /sessions/{id}/ws`
  复用 `agent/runtime/gateway` 的完整命令/事件协议（`/rpc`、`/events`、`/ws`
  默认作用于 `default` 会话）

配置项（flag / 环境变量）：

| flag | 环境变量 | 默认 | 说明 |
|---|---|---|---|
| `-addr` | `CORTEX_ADDR` | `127.0.0.1:8080` | 监听地址 |
| `-workspace` | `CORTEX_WORKSPACE` | `.` | 工作区根 |
| `-provider` | `CORTEX_PROVIDER` | 自动识别 | `openai` / `anthropic` |
| `-model` | `CORTEX_MODEL` | 按 provider | 默认模型 |
| `-base-url` | `CORTEX_BASE_URL` | 按 provider | 上游地址 |
| `-session-dir` | `CORTEX_SESSION_DIR` | `./.cortex/sessions` | 会话持久化目录 |
| `-persist` | `CORTEX_PERSIST` | `true` | 是否落盘 |
| `-approval` | `CORTEX_APPROVAL` | `auto` | `auto` / `allow` / `deny` |
| `-http-token` | `CORTEX_HTTP_TOKEN` | 空 | 可选的 Bearer Token |

审批策略：`auto`（默认）只自动放行**只读 Bash**与**工作区内写入**，危险命令、
凭据路径和工作区外写入会被拒绝；`allow` 全部放行（仅限可信本地环境）；
`deny` 全部拒绝。服务默认只监听回环地址；如果要暴露到非回环地址，请设置
`CORTEX_HTTP_TOKEN`。

容器直接跑后端：

```bash
docker build -t cortex -f build/Dockerfile .
docker run --rm -p 8080:8080 \
  -e ANTHROPIC_API_KEY=... \
  -v "$PWD/workspace:/workspace" \
  -v cortex-data:/data \
  cortex
```

镜像默认 `-mode serve`、监听 `0.0.0.0:8080`、工作区 `/workspace`、会话目录
`/data/sessions`；对外暴露前请加 `-e CORTEX_HTTP_TOKEN=...`。

> 注意：`/chat` 在客户端断开时会中止当前轮次；需要后台长任务请使用
> `/sessions/{id}/rpc` + `/events`，并在完成后停止。

## 核心组件

### `agent` 包（基础）

不依赖 Dino 时，`agent` 即完整基础层：LLM、引擎、工具与记忆等积木，适合单次或浅层调用、自行编排请求生命周期。典型场景是管道里「调一次模型（+ 可选工具）出结果」，而非长会话里由模型反复选工具。下面 LLM 示例属于该路径。

### LLM 集成

Cortex 只保留两种线路协议：

- **OpenAI-compatible**（`agent/model/providers/openai`）：OpenAI、DeepSeek、
  火山引擎、本地网关等，通过 `BaseURL` 选择端点，通过 `ModelFor` 选择模型 ID。
- **Anthropic Messages**（`agent/model/providers/anthropic`）。

```go
import (
	"github.com/xichan96/cortex/agent/model"
	"github.com/xichan96/cortex/agent/model/providers/anthropic"
	"github.com/xichan96/cortex/agent/model/providers/openai"
)

modalities := []model.Modality{model.ModalityText, model.ModalityImage}

// OpenAI-compatible：OpenAI
p := openai.New(openai.Config{APIKey: "sk-..."})
m := model.ModelFor(p, "gpt-4o", model.APIOpenAICompletions, modalities)
llmProvider, _ := model.NewEngineProvider(p, m, model.EngineOptions{})

// OpenAI-compatible：DeepSeek / 火山引擎 / 任意网关
p = openai.New(openai.Config{
	APIKey:                    "sk-...",
	BaseURL:                   "https://api.deepseek.com",
	PreferMaxCompletionTokens: true,
})
m = model.ModelFor(p, "deepseek-chat", model.APIOpenAICompletions, modalities)
llmProvider, _ = model.NewEngineProvider(p, m, model.EngineOptions{})

// Anthropic 原生 Messages API
ap := anthropic.New(anthropic.Config{APIKey: "sk-ant-..."})
am := model.ModelFor(ap, "claude-sonnet-4-20250514", model.APIAnthropicMessages, modalities)
llmProvider, _ = model.NewEngineProvider(ap, am, model.EngineOptions{})
```

## Dino 高级编排

<p align="center"><img src="docs/images/dino.png" alt="dino" width="120" /></p>

[Dino](dino/README-CN.md) 用于构建**智能体产品**：多轮对话、模型根据上下文**自动决定是否调用工具、调用哪几个、如何衔接多步**，并在长会话中持续迭代；同时满足多用户、多会话、预算与审批等上线要求。底层仍依赖 `agent` 的执行能力，由 **`dino` 管会话生命周期、观测面与风控面**。

### 定位

- **`agent`**：基础集成；单请求/批处理、单次生成报告类任务、简单 API；组件含 LLM Provider、Engine、Skills、记忆 Provider、hooks、内置工具。
- **`dino`**：智能体形态；多轮 + 自动工具决策与执行闭环；含 `NewDinoFactory` / `NewClient` / `Session`、事件总线（`bus`）、`DefinedTool` 与工具回调、按工具超时与全局预算、循环检测、白名单/黑名单与审批、SQLite 记忆、子代理与 Manager、可选 `queue` 批处理与 Planner。

### 会话与可观测性

- 每会话独立上下文；`Send` / `SendAndWait` 等 API 驱动一轮或多轮工具循环。
- `Subscribe` / `SubscribeFunc` 订阅执行过程：`Message`、`Thinking`、`ToolCall`、`Done` 等事件，便于终端 UI、日志与埋点。
- 支持注入流式事件发送方（工厂 Option），对接自有 SSE/WebSocket 管道。

### 工具与安全

- `Config.Tools`：`Allowed` / `Denied` / `ApprovalRequired` 控制面；`ToolTimeouts` 与 `ToolTimeoutCalculator` 按工具与入参细化超时。
- `defined_tool`：`DefinedTool`、`ToolContext`、审批存储（危险操作可阻塞至人工确认）。
- 内置工具覆盖读写编辑文件、`Grep`/`Glob`、`Bash`、`WebFetch`/`WebSearch` 等；可接 MCP 与基于目录的 Skills（`cfg.Skills`）。

### 资源与稳定性

- **预算**：`Budget` 限制 Token、工具调用次数、 wall-clock，防止失控消耗。
- **记忆调优（YAML / 工厂）**：`memory.max_budget_tokens`、`memory.compact_after_turns`；子代理历史条数上限（默认 48）；可选 `replay_to_parent_memory`，将子任务与输出（截断）写入父会话记忆。
- **会话快照**：保存/恢复窗口内消息、累计用量及引擎记忆压缩轮次计数，便于持久化会话。
- **循环检测**：`LoopDetection` 基于语义相似度与重复次数中断死循环。
- **计划模式**：`PlannerMode` 可先产出步骤计划再执行，可选自动批准。

### 最小用法

```Bash
go get github.com/xichan96/cortex/dino
```

```go
import (
	"context"
	"fmt"
	"log"

	"github.com/xichan96/cortex/dino"
)

func main() {
	cfg := dino.DefaultConfig()
	cfg.Provider.APIKey = "your-api-key"
	cfg.WorkspaceRoot = "/path/to/workspace"

	factory, err := dino.NewDinoFactory(cfg)
	if err != nil {
		log.Fatal(err)
	}
	defer factory.Shutdown(context.Background())

	client := dino.NewClient(factory)
	session, err := client.CreateSession(context.Background(), "sid-1")
	if err != nil {
		log.Fatal(err)
	}
	ev, err := session.SendAndWait(context.Background(), "列出当前目录")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(ev.Content)
}
```

完整配置项、队列、子代理与事件类型见 [dino/README-CN.md](dino/README-CN.md)；可运行示例：[examples/dino](examples/dino)。

## 工具生态

内置工具源码在 `agent/tools/builtin/`，按子包划分；实现 `types.Tool` 注册进引擎即可启用（具体默认集取决于你的 Agent 配置）。

| 目录 | 工具名 |
|------|--------|
| `fs/` | `Read`、`Write`、`Edit`、`file` |
| `search/` | `Glob`、`Grep`、`codesearch`（当前为占位实现） |
| `runtime/` | `command`（本地 Shell）、`question`（向用户澄清）、`job_kill`、`job_output`（后台命令任务） |
| `task/` | `todo`（进程内任务：ID、pending / in_progress / completed / cancelled，支持列出与更新） |
| `net/` | `ssh`、`net_check`（连通性检测） |
| `web/` | `WebSearch`、`WebFetch` |
| `system/` | `get_time`、`http_request` |
| `email/` | `send_email` |
| `math/` | `math_calculate` |
| `docker/` | `docker_list_containers`、`docker_inspect_container`、`docker_container_logs`、`docker_exec`、`docker_create_container`、`docker_start_container`、`docker_stop_container`、`docker_restart_container`、`docker_remove_container`、`docker_pull_image` |
| `mcp/` | `mcp_client`（连接外部 MCP Server） |

### 自定义工具

实现 `types.Tool` 接口即可轻松扩展自定义工具：

```go
type MyTool struct{}

func (t *MyTool) Name() string { return "my_tool" }
func (t *MyTool) Description() string { return "这是一个自定义工具" }
func (t *MyTool) Execute(ctx context.Context, input map[string]interface{}) (interface{}, error) {
    // 业务逻辑...
    return "执行结果", nil
}
```

## 技能系统 (Agent Skills)

Cortex 实现了一套独特的**基于文件系统的技能系统**，允许您在不重新编译代码的情况下扩展 Agent 的能力。

### 工作原理

1.  **定义**：在技能目录中创建 `SKILL.md` 文件（例如 `./skills/my-skill/SKILL.md`）。
2.  **描述**：使用 Markdown 描述任务并提供可执行示例（如 `curl`、SQL）。可选 YAML 头可写 `name`、`description`、`paths`（适用路径 Glob）、`when_to_use`、`allowed_tools`；按当前激活路径过滤后，仅匹配技能会合并进系统提示。
3.  **发现**：扫描技能目录（可选解析符号链接、按真实路径去重）并注入适用技能。
4.  **执行**：Agent 按 `SKILL.md` 指引完成任务。

### 技能示例 (`skills/weather/SKILL.md`)

````markdown
---
name: weather
description: Get current weather using command line tools.
---

# Weather

To check the weather, use `curl` with wttr.in:

```Bash
curl -s "wttr.in/New+York?format=3"
```
````

这种方式使您可以轻松地将任何 CLI 工具、API 或脚本转化为 Agent 的原生能力。

## 任务调度系统

Cortex 内置了强大的任务调度系统 (`xcron`)，允许 Agent 自主管理定时任务。这使得 Agent 不仅能响应即时请求，还能处理周期性任务或延时任务。

### 核心功能

- **多种调度模式**：
  - `oneshot`: 延时执行一次（例如：“10分钟后提醒我喝水”）。
  - `periodic`: 周期性执行（例如：“每隔 2 小时检查一次服务器状态”）。
  - `cron`: 基于 Cron 表达式的精确定时（例如：“每天早上 8 点发送日报”）。
- **持久化存储**：支持任务持久化，即使服务重启，任务也不会丢失。
- **Agent 自驱动**：Agent 可以通过内置工具 (`schedule_job`, `list_jobs`, `delete_job`) 自主创建、查询和管理任务。

### 示例场景

用户：“每天早上 9 点帮我总结一下昨天的 Hacker News 热点。”

Agent 会自动调用 `schedule_job` 工具：
```json
{
  "name": "hn_daily_summary",
  "type": "cron",
  "schedule": "0 0 9 * * *",
  "payload": "总结昨天的 Hacker News 热点新闻，并发送给我。",
  "task_type": "agent_task"
}
```

## 记忆系统

Cortex 引入了先进的**混合记忆架构 (Hybrid Memory Architecture)**，旨在解决长对话场景下的 Token 消耗与上下文丢失问题。

### 架构特点

1.  **全量记录 (Raw History)**：完整保留交互（读取侧多为窗口化，具体取决于后端）。
2.  **滚动摘要 (Rolling Summary)**：后台异步压缩摘要；可按轮次（`CompactAfterTurns`）与可选消息计数门控触发。
3.  **智能检索**：组合「摘要 + 近期对话」；近期对话可在请求前按粗略 Token 预算裁剪（`MaxBudgetTokens`、`RemainPromptTokens`，估算见 `agent/types`）。
4.  **异步处理**：摘要与压缩后台执行，带 Panic 恢复与锁，避免与用户轮次争抢。

### 存储后端

支持多种持久化存储方案，只需简单配置即可切换：

- **Memory (默认)**: 基于 LangChain 的内存实现，适用于测试。
- **Redis**: 高性能键值存储，推荐生产环境使用。
- **MongoDB**: 灵活的文档存储。
- **MySQL / SQLite**: 传统关系型数据库支持。

```go
// 示例：使用 Redis 作为记忆存储
redisClient := redis.NewClient(&redis.Options{Addr: "localhost:6379"})
import redismemory "github.com/xichan96/cortex/agent/providers/redismemory"

memory := redismemory.NewRedisMemoryProvider(redisClient, "session-id")
agentEngine.SetMemory(context.Background(), memory)
```

## 示例

- [版本摘要（英文）](docs/RELEASE_SUMMARY.md)：近期记忆、技能、工具与 Dino 变更说明。
- [Basic Example](examples/basic): 基础用法演示。
- [Dino Example](examples/dino): Dino 高级编排（会话、预算、工具审批）。
- [Agent Skills](examples/skills): 动态加载和使用 Agent 技能。
- [Task Scheduling](examples/xcron): 使用 xcron 进行任务调度。

## 运行时传输

`agent/runtime` 定义了传输中性的会话协议：命令（`prompt`、`steer`、
`follow_up`、`abort`、`get_state`、`get_entries`、`settled`、`clear_queue`）、
运行时事件与 settled 状态。随它提供两个适配器：

- `agent/runtime.Server`：stdin/stdout 上的 JSONL RPC，供
  `cmd/cortex -mode rpc` 使用。
- `agent/runtime/gateway`：HTTP/SSE + WebSocket（`/rpc`、`/events`、`/ws`、
  `/health`），以及可选的 `/ui/*` 审批转接，可挂载任意 `runtime.Runtime`
  实现（例如 `dino.SessionRuntime`）。

## 贡献

欢迎提交 Issue 和 Pull Request！

## 许可证

MIT License
