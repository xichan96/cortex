# Cortex 目录结构与分层

> 目的：给 cortex 一个稳定的“机制层”目录边界，避免 agent / session / agentapi
> 三套概念继续交叉，也为 Dojo 这类产品提供清晰的注入点。
>
> 状态：2026-12-01。§2 是当前实际结构，§3 是目标结构，§4–§6 是整理规则
> 和迁移顺序。
>
> 2026-12-01 整改完成：`agent → session/agentapi` 与 `pkg → agent` 反向依赖已清零，
> CI 新增 `Check layer boundaries` 强制门禁；`pkg/mcp` 已下沉为 `agent/mcp`，
> sandbox 核心已下沉到 `pkg/sandbox`；`agent/task`、`agent/conversation`、
> `agent/subagent` 已通过窄接口/适配器完成依赖倒置；队列优先级、eventbus
> panic、后台 shell/异步压缩生命周期、errors/token/logger/sql 加固均已完成。
> 仍未完成：`agent/engine` 等热点拆分；`agent/runtime` 已删除，
> `agent/providers` 已并入 `agent/memory/providers`。
>
> 2026-12-02 P2 完成：`session/proto` 拆出 `session/store` 与
> `session/transport`（proto 非测试文件 12 → 10）；`agent/engine` 拆出
> `internal/stream`、`internal/compact`（5016 → 4284 行）；`session/factory` 拆出
> `internal/homecfg`、`internal/transcript`、`internal/memadapter`（6280 → 4755
> 行），`CloseSession`/`Shutdown` 改为锁内摘除、锁外 teardown。全量 race 通过，
> 总覆盖率 66.5%，`govulncheck` 0 可达漏洞；构建工具链提升到 Go 1.26+。
>
> 2026-12-02 P8 完成：删除 `agent/runtime`（含 `MemoryRuntime`、JSONL RPC、
> `gateway`）；传输中性的 `Runtime` 契约与事件/条目模型移入 `session/runtime`，
> `session/client.SessionRuntime` 适配目标改为 `sessionruntime.Runtime`。
> 单一 owner 与边界见 `docs/design/runtime-ownership.md`。

---

## 1. 四个分层

cortex 按“离产品多远”分四层：

| 层 | 目录 | 职责 | 是否依赖宿主 |
|---|---|---|---|
| L1 基础库 | `pkg/` | shell、fs、http、trace、schema 等无业务工具 | 否 |
| L2 通用 agent 框架 | `agent/` | 单/多轮 agent loop、LLM provider、工具、策略、技能、记忆、工作区、执行面 | 否 |
| L3 会话栈 | `session/` | 在 L2 之上增加 session、持久化、预算、审批、子代理、观察 | 否 |
| L4 会话协议服务 | `agentapi/` | 会话 CRUD、消息协议、WS、EventMapper、broker、看门狗 | 通过接口注入宿主 |

关键边界：

- **L2 不依赖 L3/L4**：`agent/` 不能 import `session/` 或 `agentapi/`。
- **L3 可以依赖 L2**：`session/session` 使用 `agent/engine`、`agent/types`。
- **L4 只依赖 L2/L3 和接口**：不出现 Dojo/GORM/业务 DTO。
- **产品只实现 L4 的 Host/Profile 和 L2/L3 的 provider 接口**。

---

## 2. 当前结构

```text
cortex/
  agent/                    通用 agent 框架（L2）
    engine/                 agent loop、消息、工具调度、压缩、重试、review
    model/                  LLM provider/model registry
    memory/                 记忆契约、provider 注册与 store
      providers/            记忆 provider（sqlite/mysql/redis/mongo）
    tools/                  内置工具 + schema/parser/param/prompt
    pipeline/               工具调用流水线 + spill
    policy/                 命令/路径/权限策略
    approval/               审批 store/sender/registry
    skills/                 技能索引、加载、prompt
    question/               结构化提问契约
    hooks/                  tracer/hook 接口
    extensions/             扩展面（host/scheduler）
    home/                   agent home 目录/配置/信任
    transcript/             会话记录/导出
    utils/                  budget、loopdetect、permission 等
    workspace/              工作区文件/目录/上传（已下沉）
    execution/              本机/边缘执行面、router、manifest（已下沉）
    conversation/           会话级纯逻辑：export/snapshot（已下沉）
  agentapi/                 会话协议服务（L4）
    manager.go              Manager：send/cancel/regenerate/recall/compact
    http.go                 CRUD/messages/read/stop/question/ws
    autocompact.go          阈值自动压缩
    store.go                ConversationStore 接口
  session/                   会话栈（L3）
    session.go event.go ...  Session、事件模型与 per-session 配置
    config/                 Config、provider 注册与内置 provider
    client/                 Client/ClientSession、Bus、runtime 适配、Factory 契约
    factory/                Factory 实现与 home/skills/transcript/approval 等接线
    policy/                 CommandPolicy（Bash 命令分类）
    proto/                  协议 DTO、帧、EventMapper、broker
    store/                  协议消息持久化
    transport/              协议传输（WS）
    runtime/                传输中性 Runtime 契约/事件模型 + 轮次状态机/pump/watchdog
    statedir/               磁盘布局与旧版 dino_sessions 迁移
    agent/                  SubagentManager/定义
    tools/                  session 相关工具包装
    permission/             规则集
    chatstore/              历史存储接口与实现
    mem/                    长期记忆
    task/                   轻量任务抽象
    trace/                  trace
    sandbox/                sandbox（含 sandbox 工具包装）
    queue/                  队列
    verify/                 验证器
  examples/
    agentapi/               可运行的 Host 示例
  docs/
    design/                 设计文档（本文件）
  pkg/                      L1 基础库
```

---

## 3. 目标结构

### 3.1 `agent/`（机制层）

```text
agent/
  types/                    # 共享类型（LLM/Message/Tool/Result）
  engine/                   # agent loop、tool dispatch、compaction
  model/                    # LLM provider/model registry（建议后续改名 llm/）
  memory/
    providers/              # 记忆 provider（sqlite/mysql/redis/mongo）
    recall/                 # 召回算法（从 Dojo 下沉）
  tools/
    builtin/                # Read/Write/Bash/Glob/Grep/skill/question...
    schema/ parser/ param/
  pipeline/                 # 工具流水线 + spill
  policy/                   # 命令/路径/权限策略
  approval/                 # 审批机制
  skills/                   # 技能索引/加载
  question/                 # 结构化提问
  workspace/                # 文件、目录、上传、回收站
  execution/                # 执行面共享类型
    local/                  # 本机 backend
    edge/                   # 边缘 backend
    router/                 # 路由与 device 解析
    manifest/               # 能力探测
    tools/                  # Bash/Read/Write/Edit/Glob/Grep 的执行适配
  conversation/             # 会话级纯逻辑
    export/                 # Markdown/JSON 导出
    snapshot/               # 上下文快照
    fork/                   # 分支复制
  context/                  # 上下文拼装
    attachment/             # 附件、引用、图片预算
    preamble/               # 引用文件/技能/执行面说明
  memory/                   # 记忆召回
    recall/                 # 拆词、合并、重排、预算
    providers/              # 可选存储实现
  subagent/                 # 只读子代理
    manager/                # 规则收窄/SubagentManager
    tasks/                  # spawn/wait/list/cancel
    tool/                   # delegate_to_agent
  task/                     # agent.task 的单轮执行/结果收集
  prompt/                   # 提示词模板/拼装（不含产品文案）
  transcript/               # 记录/导出
  home/ hooks/ utils/       # 支撑能力
  extensions/               # 扩展面
```

说明：

- `agent/runtime` 已删除（2026-12-02）。它曾经是“独立 session runtime +
  JSONL RPC”的实验实现，与 `session/session`、`agentapi` 职责重叠。
  - 传输中性 `Runtime` 契约与事件/条目模型 → `session/runtime`；
  - `SessionRuntime` 适配器 → `session/client`；
  - HTTP/WS 传输由 `agentapi` 独占，JSONL RPC 与 `MemoryRuntime` 无人使用，删除；
  - 详见 `docs/design/runtime-ownership.md`。
- `agent/providers` 已并入 `agent/memory/providers`（v1.75 一次性 import
  替换），避免和 `agent/model/providers` 混淆（一个是记忆，一个是 LLM）。
- `agent/extensions/scheduler` 是轻量调度适配，保留在 extensions；不要和
  `session/task` 混用。

### 3.2 `session/`（会话栈）

```text
session/
  session.go event.go info.go planner.go snapshot.go wake.go
                            # Session、事件模型与 per-session 配置
  config/                   # Config、provider registry、内置 provider、CloneConfig
  client/                   # Client/ClientSession、Bus、SessionRuntime、Factory 契约
  factory/                  # factory.New 与 home/skills/transcript/approval/session 选项
  policy/                   # CommandPolicy 与命令工具包装
  proto/                    # 协议 DTO/帧/EventMapper/broker
  store/                    # 协议消息持久化
  transport/                # 协议传输（WS）
  runtime/                  # Runtime 契约/事件模型 + 轮次状态机/pump/watchdog
  statedir/                 # .cortex 磁盘布局 + 旧版 dino_sessions 迁移
  agent/                    # 子代理定义/调度
  tools/                    # session 工具包装
  permission/
  chatstore/
  mem/
  task/
  trace/
  sandbox/                  # sandbox 实现 + Bash/Read/Write 工具包装
  queue/
  verify/
```

规则：

- `session` 根只放 Session、事件模型及其直接方法；不反向 import host 适配包
  （`client`、`factory`）；
- `session/proto` 只放协议 DTO/帧/EventMapper/broker/store 抽象；
- `session/runtime` 只放传输中性 Runtime 契约/事件模型与轮次状态机/pump/watchdog；
  `agent/`、`agentapi/` 不得定义第二套 runtime 契约；
- 业务协议（HTTP/WS 路由、conversation CRUD）不放在 session，放 `agentapi`；
- 依赖方向是 `factory/client → session 根 → agent/ + pkg/`；子包不得反向被根包 import；
- v1.75.0 起不保留 dino 兼容 facade：历史调用点必须改用 `session/...` 子包。

### 3.3 `agentapi/`（协议服务）

```text
agentapi/
  types.go        Conversation/Message 视图
  store.go        ConversationStore 接口
  options.go      Options / Extensions / ApprovalSettings / Broker
  manager.go      Manager
  autocompact.go  自动压缩
  http.go         HTTP + WS
  errors.go       错误映射
```

原则：

- 只做协议与会话生命周期；
- 不出现产品 DTO、GORM、用户/配额/网关概念；
- 产品通过 `Host/Profile` 注入 provider、工具、提示词、存储、执行面。

### 3.4 产品层（Dojo）

```text
internal/app/agent/
  profile.go       AgentProfile 组装
  provider.go      LLM 网关/模型路由
  prompt.go        Dojo 提示词
  tools_dojo.go    dojo_api / edge_*
  memory.go        LTM/团队记忆 provider
  workspace.go     工作区根/生成文件/AGENTS.md
  quota.go         并发/每日 token
  attribution.go   归因/成本
  edge.go          edgeagent 传输
  task.go          scheduler 注册
  settings.go      审批/压缩设置
```

详细设计见 Dojo `docs/design/agent-thin-layer.md`。

---

## 4. 依赖规则

1. `agent/*` 不 import `session/*`、`agentapi/*`、`pkg/*` 之外的产品代码。
2. `session/*` 可以 import `agent/*`；反向禁止。
3. `agentapi/*` 可以 import `agent` 的窄接口/类型与 `session/session`
   （含 proto/runtime），但不得 import 产品包。适配器必须同时依赖 L2 接口与
   L4 协议类型时，放在 `agentapi` 是最小且不产生反向依赖的位置
   （例如 `agentapi/task.go`）。
4. 任何包都不 import 产品包（Dojo/GORM/业务 DTO）。
5. 机制包通过小接口接收宿主能力，不通过包级全局变量取产品状态。
6. 协议 DTO 只允许在 `session/proto` 或 `agentapi/types.go` 定义；
   产品 DTO 用 alias 或转换，不反向定义到 cortex。

CI 已强制以下检查（`.github/workflows/ci.yml` 的 `Check layer boundaries`）：

```bash
go list -deps ./agent/... | grep 'cortex/session'        # 必须为空
go list -deps ./agent/... | grep 'cortex/agentapi'    # 必须为空
go list -deps ./pkg/...   | grep 'cortex/agent/'      # 必须为空
```

---

## 5. 当前需要整理的边界

| 现状 | 问题 | 目标 |
|---|---|---|
| `agent/runtime` | 与 `session/session`、`agentapi` 重叠，Dojo 未使用 | ✅ 已删除；契约移入 `session/runtime`，见 `runtime-ownership.md` |
| `agent/providers` | 名字像 LLM provider，实际是记忆 | ✅ 已并入 `agent/memory/providers` |
| `agent/tools` vs `session/tools` | 内置工具与会话包装混看 | 文档标注：L2 工具进 agent/tools，session 包装进 session/tools |
| `agent/extensions/scheduler` | 与 `session/task` 概念接近 | 只保留调度适配，不承载任务执行 |
| `agent/transcript` | 与 `agent/conversation/export` 有重叠 | transcript 管记录，conversation 管产品导出 |
| `agent/utils` | budget/loopdetect/permission 混放 | 长期拆到 engine/policy，短期保持 |
| `pkg/` | 只放无 agent 语义的基础库；`pkg/mcp` 已上移为 `agent/mcp`，sandbox 核心已下沉为 `pkg/sandbox` | 维持 L1 无 agent 依赖（CI 门禁） |
| `agent/task` / `agent/conversation` / `agent/subagent` | 已通过窄接口/适配器消除 session/agentapi 依赖 | 保持 L2 边界；外部调用方按迁移说明更新 |
| `session/proto` | DTO/broker 与 sqlite/ws 实现混放 | 已拆出 `session/store`、`session/transport`（v1.75.0） |

---

## 5.1 目录平铺上限与热点拆分

规则：**一个目录的非测试 `.go` 文件不超过 10 个**；超过就按职责拆子包，
原目录保留一个 facade（类型别名/转发），避免一次性改所有 import。

当前超标/接近上限的目录：

| 目录 | 根目录文件数 | 拆分建议 |
|---|---:|---|
| `agent/engine` | 13 | `engine/loop`、`engine/compact`、`engine/history`、`engine/retry`、`engine/trace`，`engine` 保留 facade |
| `agent/model` | 10 | `model/auth`、`model/normalize`、`model/providers`，根只留 ModelSpec/registry |
| `agent/transcript` | 9 | `transcript/record`、`transcript/export` |
| `session`（根） | 7 | 已把 proto/store/transport/runtime 提到 `session/` 下；后续可拆 core/compaction/question |
| `agent/extensions` | 5 | `extensions/registry`、`extensions/dispatch`、`extensions/events` |
| `agent/utils` | 4 | `utils/budget`、`utils/loopdetect`、`utils/permission`，或并入 engine/policy |

历史沿革：2026-12-01 曾把 `dino/` 根拆成 `config`/`client`/`factory`/`policy`
并保留 `facade.go`。v1.75.0 删除该 facade，`dino/session` 提为 `session` 根，
`proto`/`store`/`transport`/`runtime` 上提一级；历史调用点必须改用
`session/...` 子包。`session/factory` 内部测试按职责合并，避免把平铺问题
从根目录搬到子目录。

拆分原则：

1. 先建子包 + facade，再逐个改 import；不在一夜之间重命名所有调用点。
2. 子包只依赖更底层包，禁止循环：facade 可以 import 子包，子包不 import facade。
3. 每次只拆一个热点，用 `go test ./...` + `go list -deps` 做门禁。
4. 新建包从第一天起按子目录组织，避免形成新的平铺目录。
5. 可在 CI 加脚本：统计目录下非测试 `.go` 数，>10 打印 warning。

拆分顺序（低风险优先）：

1. `agent/utils` → 子包或并入 `agent/policy`；
2. `agent/transcript` → `record/export`；
3. `agent/extensions` → `registry/dispatch/events`；
4. `agent/model` → `auth/normalize/providers`；
5. `agent/engine` → `loop/compact/history/retry/trace`（最后做，耦合最高）。

## 6. 迁移顺序

1. ✅ **文档与依赖规则先落地**（本文件）。
2. ✅ **把 Dojo 仍在用的机制包补齐**：`subagent/`、`task/`、`context/`、`memory/`。
3. ✅ **删/移 `agent/runtime`**：确认无 standalone 使用方后删除，契约移入 `session/runtime`（见 `runtime-ownership.md`）。
4. ✅ **重命名 `agent/providers` → `agent/memory/providers`**（一次性 import 替换，旧路径已删除）。
5. ⏳ **`agent/transcript` 与 `agent/conversation` 划界**：记录 vs 产品导出。
6. ✅ **加 CI 依赖检查**：禁止 agent → session、agentapi → 产品（已加入 ci.yml）。
7. ⏳ **Dojo 薄层验收**：非测试 ≤ 3k 行，详见 Dojo 设计文档 §9。

---

## 7. 与 Dojo 的注入关系

```text
Dojo AgentProfile
  ├─ ProviderFactory      → agent/model
  ├─ PromptBuilder        → agent/prompt + Dojo prompt
  ├─ ToolRegistry         → agent/tools + dojo tools
  ├─ MemoryProvider       → agent/memory + Dojo LTM
  ├─ WorkspaceProvider    → agent/workspace + Dojo root/policy
  ├─ ExecutionProvider    → agent/execution + Dojo edge
  ├─ SubagentProvider     → agent/subagent
  ├─ Policy               → agent/policy/approval + Dojo rules
  ├─ ConversationStore    → Dojo GORM adapter
  └─ Hooks                → Dojo quota/attribution/task
```

cortex 负责把这些能力组装成 Manager、工具集、上下文、子代理、任务执行；
Dojo 只提供实现与配置。
