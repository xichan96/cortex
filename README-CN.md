# CORTEX

<p align="center"><img src="docs/images/cortex-overview.png" alt="CORTEX 概览"></p>
<p align="center">CORTEX 是一个 Go 原生的 AI Agent 框架：一套引擎覆盖单次调用，会话栈承载生产环境的多步智能体。</p>

<p align="center">
  <img alt="GitHub commit activity" src="https://img.shields.io/github/commit-activity/m/xichan96/cortex"/>
  <img alt="Github Last Commit" src="https://img.shields.io/github/last-commit/xichan96/cortex"/>
</p>

<p align="center">
  <a href="#概述">概述</a>
  · <a href="#特性">特性</a>
  · <a href="#架构">架构</a>
  · <a href="#快速开始">快速开始</a>
  · <a href="#session-会话栈">Session 会话栈</a>
  · <a href="#工具生态">工具生态</a>
  · <a href="#技能系统-agent-skills">技能系统</a>
  · <a href="#任务调度-xcron">任务调度</a>
  · <a href="#记忆系统">记忆系统</a>
  · <a href="#示例">示例</a>
  · <a href="#运行时传输">运行时传输</a>
  · <a href="#许可证">许可证</a>
</p>

<p align="center">
  <a href="README.md">English</a> | 简体中文
</p>

## 概述

CORTEX 在同一套引擎上提供两种入口，可以从小处开始，只在任务需要时引入编排能力。

**`agent` 与 `session`**：

- **`agent`**（`github.com/xichan96/cortex/agent`）是基础用法。不需要「模型自动决策并连续调用工具」的多轮对话时，直接集成进业务项目即可：单次生成报告、摘要、抽取、分类、结构化输出等，用 `engine` + `model` + 可选工具，不必引入会话栈。
- **`session`**（`github.com/xichan96/cortex/session`）是高级用法，面向需要跑循环的智能体：多轮对话、自动决策并多步工具调用，并叠加上下文隔离、预算、审批、事件观测等治理能力。

**设计理念**：CORTEX 是库优先的框架。它不内置 CLI 或独立 HTTP 服务；宿主 import 框架，注入持久层与 provider，鉴权、产品路由和 UI 留在宿主自己的代码里。核心包保持轻依赖，存储、数据库与 MCP 集成放在可选子包中。

## 特性

- **智能代理引擎**：核心引擎支持复杂的工具调用与逻辑推理。
- **两种线路协议**：OpenAI-compatible chat completions（OpenAI、DeepSeek、火山引擎、本地网关等通过 `BaseURL` + `Model` 配置）与原生 Anthropic Messages。
- **多模态交互**：通过同一套模型抽象处理文本与图像。
- **动态技能 (Skills)**：基于文件系统的技能与懒加载；YAML 头可配置 `paths`、`when_to_use`、`allowed_tools`，支持路径 Glob（`doublestar`）过滤，加载器可选解析符号链接与按真实路径去重。
- **开放工具生态**：`agent/tools/builtin` 覆盖文件、搜索、Shell/后台任务、网络、任务、提问与 `mcp_client`；可自注册 `types.Tool` 扩展。
- **实时流式响应**：全链路支持流式 (Streaming) 传输。
- **混合记忆架构**：全量记录 + 滚动摘要，异步压缩经互斥与按轮计数（`CompactAfterTurns`）避免重叠；组装 prompt 时可按粗略 Token 预算裁剪近期对话（`MaxBudgetTokens`、`RemainPromptTokens`）；Provider 可实现廉价 `StoredMessageCount` 辅助门控。支持 MongoDB、Redis、MySQL 及 SQLite。
- **灵活配置**：提供细粒度的配置选项，精准控制 Agent 行为。
- **高并发工具调用**：多个工具调用可并行执行。
- **企业级错误处理**：内置完善的错误重试与降级机制。
- **会话栈生产编排**：多会话隔离、实时事件订阅、Token/工具/时间预算、循环检测、危险工具审批、优先任务队列、计划模式与子代理；会话快照保存/恢复（消息窗口、用量、记忆压缩轮次计数）；YAML 记忆调优（`max_budget_tokens`、`compact_after_turns`）及可选子代理结果回灌父会话记忆；内置工具与 MCP、Skills 集成。

## 架构

<p align="center"><img src="docs/images/cortex-architecture.png" alt="CORTEX 架构"></p>

CORTEX 分为四层，依赖方向向上：宿主向下 import，**L2 不依赖 L3/L4**。

- **L1 `pkg`** —— 基础库：`errors`、`eventbus`、`logger`、`shell`、`sandbox`、`tokencount`、`xcron`、`memkit`、`file`、`csync`、`sets`、`middle`、`telemetry`。
- **L2 `agent`** —— 核心 agent 框架：引擎循环、模型 provider、工具、流水线与策略、记忆、技能、工作区与执行面。可独立使用。
- **L3 `session`** —— 会话栈：生命周期、runtime 契约、状态与 I/O、治理能力（预算、审批、循环检测、队列、子代理、planner、sandbox）。
- **L4 `agentapi`** —— 会话协议服务：Manager、HTTP/WebSocket、事件 broker、watchdog 与自动压缩；存储由宿主注入。

该分层边界由 CI 的 `Check layer boundaries` 步骤强制检查。

## 快速开始

### 安装

```bash
go get github.com/xichan96/cortex
```

### 极简示例

以下代码构建一个具备天气查询能力的 AI Agent：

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

单个 `AgentEngine` 同一时刻只执行一个 turn（`Execute`/`ExecuteStream` 使用
`isRunning` CAS）。并发会话请每个会话创建一个引擎；会话栈已按 session 这么做。

### 运行示例

Cortex 是库优先项目，不内置运行时 CLI 或独立 HTTP 服务
（`cmd/trace-replay` 是排查 trace 的诊断工具，不是产品运行时）。示例展示了推荐的嵌入方式：

```bash
go run ./examples/basic        # 最小 agent 循环
go run ./examples/quickstart   # 上面的极简示例，由 CI 编译
go run ./examples/session      # 会话、预算、审批
go run ./examples/skills       # 动态技能
go run ./examples/scheduler    # 定时智能体任务
go run ./examples/agentapi     # 内存存储的 HTTP/WS 服务
go run ./examples/minimal-host # 通过 sessionruntime 接线的生产型宿主
```

需要 HTTP/WS 产品时，import `github.com/xichan96/cortex/agentapi`，注入持久层、
LLM runtime factory 与宿主系统提示词；鉴权、provider 配置和产品路由由宿主负责。

## Session 会话栈

[`session` 会话栈](session/README-CN.md) 用于构建**智能体产品**：多轮对话中，
模型根据上下文自动决定是否调用工具、调用哪几个、如何衔接多步，而会话栈提供
产品上线所需的治理能力。

### 定位

- **`agent`**：基础集成；单请求/批处理、单次生成报告类任务、简单 API；组件含
  LLM Provider、Engine、Skills、记忆 Provider、hooks、内置工具。
- **`session`**：智能体形态；多轮 + 自动工具决策与执行闭环；含 `factory.New` /
  `client.NewClient` / `Session`、事件总线、`DefinedTool` 与工具回调、按工具超时
  与全局预算、循环检测、白名单/黑名单与审批、SQLite 记忆、子代理与 Manager，
  可选 `queue` 批处理与 Planner。

### 会话与可观测性

- 每会话独立上下文；`Send` / `SendAndWait` 驱动一轮或多轮工具循环。
- `Subscribe` / `SubscribeFunc` 订阅执行过程：`Message`、`Thinking`、`ToolCall`、
  `Done` 等事件，便于终端 UI、日志与埋点。
- 支持通过工厂 Option 注入流式事件发送方，对接自有 SSE/WebSocket 管道。

### 工具与安全

- `Config.Tools`：`Allowed` / `Denied` / `ApprovalRequired` 控制面；
  `ToolTimeouts` 与 `ToolTimeoutCalculator` 按工具与入参细化超时。
- `defined_tool`：`DefinedTool`、`ToolContext`、审批存储（危险操作可阻塞至人工确认）。
- 内置工具覆盖读写编辑文件、`Grep`/`Glob`、`command`、`WebFetch`/`WebSearch` 等；
  可接 MCP 与基于目录的 Skills（`cfg.Skills`）。

### 资源与稳定性

- **预算**：`Budget` 限制 Token、工具调用次数与 wall-clock，防止失控消耗。
- **记忆调优（YAML / 工厂）**：`memory.max_budget_tokens`、
  `memory.compact_after_turns`；子代理历史条数上限（默认 48）；可选
  `replay_to_parent_memory`，将子任务与输出（截断）写入父会话记忆。
- **会话快照**：保存/恢复窗口内消息、累计用量及引擎记忆压缩轮次计数。
- **循环检测**：`LoopDetection` 基于语义相似度与重复次数中断死循环。
- **计划模式**：`PlannerMode` 可先产出步骤计划再执行，可选自动批准。

### 最小用法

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
	ev, err := sess.SendAndWait(context.Background(), types.NewAgentInput("列出当前目录"))
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(ev.Content)
}
```

完整配置项、队列、子代理与事件类型见 [session/README-CN.md](session/README-CN.md)；
可运行示例：[examples/session](examples/session)。

## 工具生态

内置工具源码在 `agent/tools/builtin/`，按子包划分；实现 `types.Tool` 注册进引擎即可启用
（具体默认集取决于你的 Agent 配置）。

| 目录 | 工具名 |
|------|--------|
| `fs/` | `Read`、`Write`、`Edit`、`file` |
| `search/` | `Glob`、`Grep` |
| `runtime/` | `command`（本地 Shell）、`question`（向用户澄清）、`job_kill`、`job_output`（后台命令任务）、`tool_search` |
| `task/` | `todo`（进程内任务：ID、pending / in_progress / completed / cancelled，支持列出与更新） |
| `web/` | `WebSearch`、`WebFetch` |
| `system/` | `get_time` |
| `mcp/` | `mcp_client`（连接外部 MCP Server） |

### 自定义工具

实现 `types.Tool` 接口即可扩展：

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

Cortex 实现了一套基于文件系统的技能系统，允许在不重新编译代码的情况下扩展 Agent 的能力。

### 工作原理

1. **定义**：在技能目录中创建 `SKILL.md` 文件（例如 `./skills/my-skill/SKILL.md`）。
2. **描述**：使用 Markdown 描述任务并提供可执行示例（如 `curl`、SQL）。可选 YAML 头可写
   `name`、`description`、`paths`（适用路径 Glob）、`when_to_use`、`allowed_tools`；
   按当前激活路径过滤后，仅匹配技能会合并进系统提示。
3. **发现**：扫描技能目录（可选解析符号链接、按真实路径去重）并注入适用技能。
4. **执行**：Agent 按 `SKILL.md` 指引完成任务。

### 技能示例 (`skills/weather/SKILL.md`)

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

这种方式可以把任何 CLI 工具、API 或脚本转化为 Agent 的原生能力。

## 任务调度 (xcron)

Cortex 内置任务调度能力（`pkg/xcron`，通过 `agent/extensions/scheduler` 接线），
允许 Agent 自主管理定时任务：既能响应即时请求，也能处理周期性或延时任务。

- **多种调度模式**：
  - `oneshot`：延时执行一次（例如「10 分钟后提醒我喝水」）。
  - `periodic`：周期性执行（例如「每隔 2 小时检查一次服务器状态」）。
  - `cron`：基于 Cron 表达式的精确定时（例如「每天早上 8 点发送日报」）。
- **持久化存储**：任务持久化，服务重启后不会丢失。
- **Agent 自驱动**：内置工具 `schedule_job`、`list_jobs`、`delete_job`、`stop_job`
  可供 Agent 创建、查询、取消和停止任务。

### 示例场景

用户：「每天早上 9 点帮我总结一下昨天的 Hacker News 热点。」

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

可运行示例见 [examples/scheduler](examples/scheduler)。

## 记忆系统

Cortex 使用**混合记忆架构 (Hybrid Memory Architecture)**，在长对话场景下平衡
Token 消耗与上下文丢失。

### 架构特点

1. **全量记录 (Raw History)**：完整保留交互（读取侧多为窗口化，取决于后端）。
2. **滚动摘要 (Rolling Summary)**：后台异步压缩摘要；可按轮次（`CompactAfterTurns`）
   与可选消息计数门控触发。
3. **智能检索**：组合「摘要 + 近期对话」；近期对话可在请求前按粗略 Token 预算裁剪
   （`MaxBudgetTokens`、`RemainPromptTokens`，估算见 `agent/types`）。
4. **异步处理**：摘要与压缩后台执行，带 Panic 恢复与锁，避免与用户轮次争抢。

### 存储后端

支持多种持久化方案，只需配置即可切换：

- **Memory (默认)**：进程内实现，适用于测试。
- **Redis**：高性能键值存储，推荐生产环境使用。
- **MongoDB**：灵活的文档存储。
- **MySQL / SQLite**：传统关系型数据库支持。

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

## 示例

- [Basic](examples/basic)：最小 agent 循环。
- [Quickstart](examples/quickstart)：README 极简示例，由 CI 编译。
- [Session](examples/session)：会话栈（会话、预算、工具审批）。
- [Agent Skills](examples/skills)：动态加载和使用 Agent 技能。
- [Scheduler](examples/scheduler)：使用 xcron 进行任务调度。
- [AgentAPI](examples/agentapi)：内存存储的 HTTP/WS 服务。
- [Minimal host](examples/minimal-host)：通过 `sessionruntime` 接线的生产型宿主。
- [CHANGELOG.md](CHANGELOG.md)：版本说明与迁移细节。

## 运行时传输

`session/runtime` 定义了传输中性的会话契约：命令（`prompt`、`steer`、
`follow_up`、`abort`）、只追加的 entry 日志、全序事件流与 settled 状态。
传输层只是该接口上的薄 I/O 适配器，不重复实现 agent 逻辑：

- **`agentapi`**：HTTP JSON 接口（`/conversations`、消息、read、stop、问题回答）
  与 WebSocket 接口（`/ws`）。
- **`session/transport`**：宿主使用的 WebSocket 传输实现。
- **进程内**：`session/client` 直接驱动会话，不经过传输层。
- **`agentapi/sessionruntime`**：把 session 适配到 runtime 契约，供需要 HTTP/WS
  表面的宿主使用。

`cmd/trace-replay` 是查看 `session/trace` JSONL 文件的诊断 CLI，不是产品运行时。

## 贡献

欢迎提交 Issue 和 Pull Request！

## 许可证

MIT License
