# v1.26 增量接口：Pipeline 宿主钩子与 CommandPolicy

> 状态：已实现（additive，只增不减）
> 范围：`dino.Config.ToolPipeline` 的三个可选钩子，以及 `dino.CommandPolicy`
> 关联：[tool-pipeline.md](tool-pipeline.md)、Dojo `lean-agent-core/cortex.md` §5/§6.3、
> `lean-agent-core/execution-plane.md` §1.3/§6.4

本改动不改变任何默认行为：所有字段默认 nil，nil 时工厂与管线路径和 v1.25 完全一致。

---

## 1. Pipeline 宿主钩子

`agent/pipeline` 早已支持 `Executor` / `EventSink` / `Truncation.Spill`，但 dino 只暴露了
Authorizer/Limits/Truncation。v1.26 把它们接到 `ToolPipelineConfig`：

```go
type ToolPipelineConfig struct {
    // ...现有字段...
    Executor   pipeline.Executor    `yaml:"-" json:"-"`
    SpillWriter pipeline.SpillWriter `yaml:"-" json:"-"`
    EventSink  pipeline.EventSink    `yaml:"-" json:"-"`
}
```

工厂构造时原样传给 `pipeline.New`（`dino/factory.go`）：

```go
pipeline.New(pipeline.Config{
    Authorizer: authorizer,
    Executor:   cfg.ToolPipeline.Executor,
    EventSink:  cfg.ToolPipeline.EventSink,
    Truncation: pipeline.Truncation{
        DefaultMaxBytes: ...,
        Spill:           cfg.ToolPipeline.SpillWriter,
    },
})
```

- `Executor` 替换默认 `ToolExecutor`（直接调 `Tool.Execute`），用于把执行路由到别的后端；
  resolve → validate → authorize → sanitize 仍由 cortex 负责。
- `SpillWriter` 在输出超过 `max(budget*8)` 时落盘，模型只看到路径提示。
- `EventSink` 观察 `tool_execution_start` / `tool_execution_end`。
- 三个字段都带 `json:"-"`：`CloneConfig` 走 JSON 序列化，运行时钩子不可序列化，
  克隆后为空（调用方重新注入即可）。

Dojo 接入：`execution-plane.md` 的 `LocalBackend`/`EdgeBackend` 可作为 `Executor` 注入，
`SpillWriter` 用 `pipeline.DirSpillWriter`，`EventSink` 接边缘 run 的实时面板。无需再在
Dojo 侧重写工具。

## 2. CommandPolicy

```go
type CommandDecision string

const (
    CommandAllow CommandDecision = "allow"
    CommandAsk   CommandDecision = "ask"
    CommandDeny  CommandDecision = "deny"
)

type CommandPolicy interface {
    Check(ctx context.Context, sessionID, command string) (decision CommandDecision, reason string)
}
```

注入方式（二选一，FactoryOption 优先）：

```go
cfg.CommandPolicy = myPolicy
// 或
factory, err := dino.NewDinoFactory(cfg, dino.WithCommandPolicy(myPolicy))
```

### 语义

| 决策 | 行为 |
|---|---|
| `deny` | 执行前阻断；工具不运行，模型收到 `command denied by policy: <reason>`。不会弹审批。 |
| `allow` | 接受命令；**不跳过** permission 规则/审批包装器，它们照常生效。 |
| `ask` | 交给现有审批语义：pipeline approval 模式下走同一个 broker（一次提示）；其他模式流入 legacy ApprovalTool。策略自身从不发提示。legacy 模式下若该工具没有 ApprovalTool（工具规则为 allow、`needApproval=false`），无法呈现审批，调用 **fail closed**（返回「requires approval but no approval gate is configured」而不是静默执行）。 |

关键约束：

- **不绕过**：工具名 `deny` 优先于策略 `allow`；策略 `allow` 不能把既有 `ask` 降级。
  策略只能收紧（deny）或升级（allow → ask）。
- **参数级 ask 不可被工具级预授权覆盖**：skill 的 `allowed-tools`（`PreApproveAllowedTools`）
  只能预批准规则集 `ask` 的桶；策略返回 `ask` 的调用仍必须进入 broker，skill grant 不会把
  它降回 Continue。
- **不重复**：pipeline approval 模式下检查在 `permissionAuthorizer.Authorize` 内完成，
  `wrapSessionTool` 不再加包装器；其他模式由 `commandPolicyTool` 包装 Bash，
  位置在 legacy ApprovalTool 之外（deny 先于提示，allow/ask 仍经过审批）。
- **fail closed**：非 nil 策略返回空值/未知值 → 阻断并报 `unknown decision`。
- **nil 不启用**：字段为空时不包装、不查询，行为与 v1.25 相同。
- 只作用于 `Bash` / `command` / `execute_command` 三个命令工具；无 `command` 参数时
  交给工具自身报参数错误。

### Dojo 接入

Dojo 现有 `policyApprover`/`decideBash`（`backend/internal/app/agent/approval.go`）可以在
升级后改成一个 `CommandPolicy`：只读命令、重定向、凭据路径等通用规则放进 `Check`；
`pdftotext ... -` 这类业务规则也作为策略规则注册。审批 UI 只处理返回 `ask` 的调用。
策略需要在进程内共享，`Check` 必须并发安全。

## 3. 测试

- `dino/tool_pipeline_hooks_test.go`：注入 Executor/SpillWriter/EventSink 生效；nil 保持默认。
- `dino/command_policy_test.go`：deny 不执行、allow 执行、ask 走 legacy 审批 / pipeline broker；
  legacy 无审批包装器时 ask fail closed；pipeline 下策略 ask 不被 skill grant 降级；
  permission deny 优先、allow 不绕过 ask、未知决策 fail closed、nil 行为不变、只包装命令工具。
