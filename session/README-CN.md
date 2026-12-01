# Session - Cortex 高级编排

<p align="center">
  <a href="README.md">English</a> | <strong>简体中文</strong>
</p>

会话栈（`session`）是 [Cortex](https://github.com/xichan96/cortex) 框架的高级编排层。它提供了企业级的会话管理、资源预算、循环检测和工具编排能力，用于构建生产级别的 AI 代理。**Dino** 是构建在该会话栈之上的助手产品。

---

## 概述

会话栈在核心 Cortex 代理能力的基础上，添加了专为生产环境设计的高级功能：

- **多会话管理**：处理多个并发用户会话，每个会话上下文隔离
- **资源预算**：通过 token、工具调用次数和时间限制防止成本失控
- **循环检测**：自动检测并防止重复动作循环
- **工具审批工作流**：危险操作需要人工审批
- **任务队列**：内置优先队列支持批处理
- **计划模式**：将复杂任务分解为可执行的计划

---

## 功能特性

### 会话管理
- 基于 Channel 的输入/输出，实现非阻塞通信
- 观察者模式实现实时事件订阅
- 自动会话清理和资源管理

### 预算控制
- 每个会话可配置的 token 限制
- 工具调用次数限制
- 基于时间的预算执行

### 循环检测
- 动作模式的语义相似度检测
- 可配置的阈值和最大重复次数
- 自动阻止循环并通知用户

### 工具系统
- 内置工具：`Read`、`Write`、`Edit`、`Bash`、`Glob`、`Grep`、`WebFetch`、`WebSearch`
- 可扩展的工具注册表
- 危险工具审批工作流
- MCP (Model Context Protocol) 支持

### 计划模式
- 执行前生成分步骤计划
- 信任工作流可选择自动审批
- 通过事件可视化计划

### 长任务（`session/task`）
- **`session/task`**：`Task` / `TaskConfig` / `StopReason`、检查点会话 `TaskSession`、`SessionSwapper` 等中性类型

### 聊天记录与结构化记忆（命名区分）
- **`session/chatstore`**：会话工厂使用的**会话聊天记录** `Provider`（`OpenSharedChatStore`、按会话 SQLite / InMemory）
- **`pkg/memkit`**（模块 `github.com/xichan96/cortex/pkg/memkit`）：**偏好 / 知识 / 索引 / PageIndex** 等结构化记忆，与 `chatstore` 并列使用、职责不同

### 宿主嵌入会话栈（`mem`）
- **`session/mem`**：基于 `memkit` 的 **memory ingest 循环** 与 **memory 工具** 装配。会话数据默认读 cortex 自己的 chat SQLite，也可由宿主注入 **`mem.IngestSource`**（如 Dojo 的 MySQL）；**`DisableIngest`** 用于多工厂部署时只让一个工厂跑 Phase 1。LLM、路径、日志等由宿主注入。

### 磁盘状态
状态默认落在工作目录的 `.cortex/` 下：`sessions/`（chatstore 与记忆）、`sessions/transcripts/`（JSONL 记录）、`traces/`（上下文 trace）。`factory.New` 启动时会一次性迁移旧版 `./dino_sessions`（见 `session/statedir`）。

---

## 安装

```Bash
go get github.com/xichan96/cortex/session
```

---

## 快速开始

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
    // 1. 创建配置
    cfg := config.DefaultConfig()
    cfg.Provider.APIKey = "your-api-key"
    cfg.WorkspaceRoot = "/path/to/workspace"

    // 2. 创建工厂
    f, err := factory.New(cfg)
    if err != nil {
        log.Fatal(err)
    }
    defer f.Shutdown(context.Background())

    // 3. 创建客户端
    c := client.NewClient(f)

    // 4. 创建会话
    sess, err := c.CreateSession(context.Background(), "session-1")
    if err != nil {
        log.Fatal(err)
    }

    // 5. 发送消息并获取响应
    ctx := context.Background()
    event, err := sess.SendAndWait(ctx, "列出当前目录的文件")
    if err != nil {
        log.Fatal(err)
    }

    fmt.Println("响应:", event.Content)
}
```

---

## 配置

```yaml
# session.yaml
default_model: gpt-4o-mini
default_provider: openai
temperature: 0.7
max_tokens: 4096
timeout: 30s
max_iterations: 10

workspace_root: "."

# 工具配置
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

# 循环检测
loop_detection:
  enabled: true
  max_repeats: 3
  similarity_threshold: 0.8

# 预算控制
budget:
  enabled: true
  max_tokens: 100000
  max_tool_calls: 50
  max_time_ms: 300000

# 计划模式
planner_mode:
  enabled: false
  prompt_plan: "首先分析任务并创建分步骤计划。"
  auto_approve: false
```

---

## 高级用法

### 流式事件

```go
type StreamHandler struct{}

func (h *StreamHandler) SendStreamEvent(sessionID string, event interface{}) {
    // 处理流式事件
}

f, _ := factory.New(cfg, factory.WithStreamEventSender(handler))
```

### 任务队列

```go
import "github.com/xichan96/cortex/session/queue"

sess, _ := c.CreateSession(ctx, "queue-session", client.WithQueueEnabled(100, 10))
resultChan, _ := sess.Enqueue("任务 1", queue.PriorityNormal)
result := <-resultChan
```

### 事件观察者

```go
sess.SubscribeFunc(func(event *session.Event) {
    switch event.Type {
    case session.EventTypeMessage:
        fmt.Println("消息:", event.Content)
    case session.EventTypeThinking:
        fmt.Println("思考:", event.Thinking)
    case session.EventTypeToolCall:
        fmt.Println("工具:", event.ToolName)
    case session.EventTypeDone:
        fmt.Println("完成")
    }
})
```

---

## 核心类型

| 类型 | 描述 |
|------|------|
| `client.Client` | 会话管理的主要入口点 |
| `session.Session` | 代表单个用户对话 |
| `config.Config` | 会话工厂的配置 |
| `session.Event` | 执行过程中的实时事件 |
| `client.Skill` | 特定任务的自定义提示模板 |
| `client.Budget` | 资源使用追踪和限制 |

---

## 架构

```
session/
├── session.go       # 核心会话逻辑
├── event.go         # 事件定义
├── info.go          # 会话信息
├── planner.go       # 计划助手
├── client/          # 宿主客户端和会话管理
├── factory/         # 会话工厂、工具注册表、预算
├── config/          # 配置类型
├── queue/           # 任务队列
├── task/            # 长任务类型（Task、StopReason、SessionStore 接口）
├── chatstore/       # 会话聊天记录 Provider（SQLite / 内存）
├── mem/             # memory ingest 与 memory 工具（宿主注入依赖）
├── permission/      # 工具权限
├── policy/          # 命令策略
├── sandbox/         # 沙箱化工具包装
├── agent/           # 子代理与提示词
├── tools/           # 注册表、内置工具、技能、MCP
├── trace/  verify/  # 上下文 trace、结果校验
├── statedir/        # 磁盘布局与旧版迁移
└── proto/ store/ transport/ runtime/  # 协议、持久化、传输
```

---

## 许可证

MIT 许可证 - 详见 [LICENSE](../LICENSE)
