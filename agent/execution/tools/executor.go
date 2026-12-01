// Package tools adapts cortex's model-visible tool calls to a per-session
// execution.Backend, so command tools (Bash/command/execute_command), file
// tools (Read/Write/Edit) and search tools (Glob/Grep) can run on the local
// host or an edge device without changing the tool set the model sees.
//
// Experimental: this package is a host/edge adapter surface, not part of the
// stable v1 API. Its exported symbols (NewExecutor, Options, EdgeStat,
// ShellQuote, SessionToolSchema, WithDeviceSchema, the Is*ToolName predicates
// and ExecuteEdgeGrepLimited) may evolve in a minor release accompanied by
// migration notes.
//
// It is intentionally not wired into the in-tree agent pipeline. A host that
// wants execution-plane routing:
//
//   - builds an execution.Router, registers its backends and optionally binds
//     sessions/devices;
//   - installs NewExecutor(Options{Router: router}) as its pipeline.Executor;
//   - installs SessionToolSchema as the session tool-schema provider while
//     execution_backend=local, so tools advertise the optional "device"
//     argument.
//
// When every call is meant to run locally, the legacy tools already do that;
// this package is for hosts that need local/edge dispatch per session or
// device.
package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/xichan96/cortex/agent/pipeline"

	"github.com/xichan96/cortex/agent/execution"
)

const (
	// executionDefaultTimeout 本地执行面的默认命令超时；与 Bash 的 30s 一致。
	executionDefaultTimeout = 30 * time.Second
	// executionMaxOutputBytes 每路输出上限；与 cortex Bash 的 4MB 一致。
	executionMaxOutputBytes = 4 << 20
	// executionMaxTimeout 命令超时上限；与 Bash schema 的 "max 600" 一致，
	// 同时防止模型传入超大值导致 time.Duration 溢出。
	executionMaxTimeout = 600 * time.Second
)

// IsCommandToolName 与 cortex session/command_policy.go 的 IsCommandToolName 保持
// 一致：这三个名字都承载一条 shell 命令（Bash 是内置工具，另两个是宿主注入
// 的同语义工具名）。只有它们会被执行面接管。
func IsCommandToolName(name string) bool {
	switch name {
	case "Bash", "command", "execute_command":
		return true
	default:
		return false
	}
}

// IsFileToolName 报告该工具是否属于文件读写类。它们只在边缘后端上被接管；
// local 后端（以及 legacy）仍原样委托给 cortex 的实现，行为完全不变。
func IsFileToolName(name string) bool {
	switch name {
	case "Read", "Write", "Edit":
		return true
	default:
		return false
	}
}

// backendExecutor 是 pipeline.Executor 的 Dojo 实现：把命令工具与文件读写
// 工具路由到会话选中的 execution.Backend，其余工具原样委托给默认执行器。
//
// 命令工具：执行面承载 shell 语义；边缘后端无法表达的参数（后台任务、argv、
// env、stdin）一律失败关闭。
//
// 文件工具：仅当后端是 Edge 时改走远程文件协议（Read/Write/Edit 的语义由
// cortex 工具本身保持，见 execution_files.go）。local 后端直接委托原工具，
// 零行为变化。
//
// 搜索工具：同理，仅 Edge 后端在设备上搜索（Glob/Grep 先在设备上用 rg 找
// 候选文件、镜像到临时目录，再交给 cortex 搜索工具，见 execution_search.go）。
//
// 为什么保留 c.Tool.Execute 回退：参数超出执行面能力时，只有原工具能保持
// 现状。回退不是「再执行一次」，而是把这次调用整条交还给原工具。
type backendExecutor struct {
	router     *execution.Router
	isNotFound func(error) bool
}

var _ pipeline.Executor = (*backendExecutor)(nil)

// Options configures the execution-plane tool adapter.
type Options struct {
	// Router selects the per-session backend. Nil returns a nil executor, so the
	// pipeline keeps its default ToolExecutor.
	Router *execution.Router
	// IsNotFound classifies a backend Stat error as "file not found". Hosts map
	// their transport error sentinels here; nil treats every error as a real
	// failure.
	IsNotFound func(error) bool
}

// NewExecutor builds the pipeline executor. A nil router yields nil.
func NewExecutor(opts Options) pipeline.Executor {
	if opts.Router == nil {
		return nil
	}
	return &backendExecutor{router: opts.Router, isNotFound: opts.IsNotFound}
}

// Execute implements pipeline.Executor.
func (e *backendExecutor) Execute(ctx context.Context, c *pipeline.Call) (any, error) {
	if e == nil || e.router == nil || c == nil || c.Tool == nil {
		return pipeline.ToolExecutor{}.Execute(ctx, c)
	}
	if IsFileToolName(c.Name) {
		return e.executeFileTool(ctx, c)
	}
	if IsSearchToolName(c.Name) {
		return e.executeSearchTool(ctx, c)
	}
	if !IsCommandToolName(c.Name) {
		return c.Tool.Execute(ctx, c.Args)
	}

	command, ok := commandArg(c.Args)
	if !ok {
		return c.Tool.Execute(ctx, c.Args)
	}

	// 先选后端再判断参数形态：一旦解析到 EdgeBackend，所有「执行面不承接」的
	// 参数都必须失败关闭。否则 background/args/env/stdin 会回退到原工具的
	// 本机 Bash，把本该在设备上跑的命令悄悄跑到 Dojo 服务器。
	backend, err := e.selectBackend(ctx, c)
	if err != nil {
		// 选择失败不是命令结果：用与 Bash 相同的 map 形状回给模型，避免整轮
		// 因为环境配置错误而中断。
		return commandErrorResult(command, err), nil
	}
	edge := backend.Kind() == execution.KindEdge

	if edge {
		if backgroundArgPresent(c.Args) {
			// 执行面只有同步 Exec；回退本机等于把远程命令跑在本机。
			return commandErrorResult(command, errors.New("边缘执行后端不支持后台任务：不会回退到本机 Bash；请在命令内自行后台化（如 nohup ... &）或拆成同步命令")), nil
		}
		if key, ok := unsupportedEdgeArg(c.Args); ok {
			return commandErrorResult(command, fmt.Errorf(
				"边缘执行后端不支持 %s 参数：不会回退到本机 Bash", key)), nil
		}
	} else if backgroundRequested(c.Args) || hasNonRoutedArgs(c.Args) {
		// 本机后端保持原行为：后台任务由原工具的 job 管理器承接
		// （shell_id/job_output 语义）；args/dir/env/stdin/max_output_bytes
		// 会改变执行语义，整条交还原工具。
		return c.Tool.Execute(ctx, c.Args)
	}

	dir, dirOK := dirArg(c.Args)
	if !dirOK {
		if edge {
			return commandErrorResult(command, errors.New("dir 必须是字符串")), nil
		}
		return c.Tool.Execute(ctx, c.Args)
	}
	timeout, ok := commandTimeoutArg(c.Args)
	if !ok {
		if edge {
			return commandErrorResult(command, errors.New("timeout 参数无效：不会回退到本机 Bash")), nil
		}
		return c.Tool.Execute(ctx, c.Args)
	}

	result, execErr := backend.Exec(ctx, execution.ExecRequest{
		Mode:    execution.ExecShell,
		Command: command,
		// 边缘：显式 dir 原样下发，设备侧按 allowed_roots 做 jail；本机：
		// 带 dir 的调用已在上面交还原工具，这里恒为空（工作区根）。
		Dir:            dir,
		Timeout:        timeout,
		MaxOutputBytes: executionMaxOutputBytes,
		RunID:          c.ID,
	})

	// 输出形状与 cortex Bash 保持一致：command/exit_code/stdout/stderr，
	// 有值时补 duration_ms/truncated，出错时补 error/timed_out/canceled。
	out := map[string]any{
		"command":   command,
		"exit_code": result.ExitCode,
		"stdout":    string(result.Stdout),
		"stderr":    string(result.Stderr),
	}
	if result.Duration > 0 {
		out["duration_ms"] = result.Duration.Milliseconds()
	}
	if result.Truncated {
		out["truncated"] = true
	}
	if execErr != nil {
		out["error"] = execErr.Error()
		if errors.Is(execErr, execution.ErrTimeout) {
			out["timed_out"] = true
		}
		if errors.Is(execErr, execution.ErrCanceled) {
			out["canceled"] = true
		}
		// 超时/取消与 Bash 一致：作为 Go error 抛出，让引擎按工具失败处理；
		// 其它执行错误（路径越界、参数非法等）留在 map 里让模型自行纠正。
		if errors.Is(execErr, execution.ErrTimeout) || errors.Is(execErr, execution.ErrCanceled) {
			return out, execErr
		}
		return out, nil
	}
	return out, nil
}

// commandErrorResult 用与 Bash 相同的 map 形状报告「没有执行」，避免整轮因为
// 环境/参数错误而中断，同时不给模型「已在本机执行」的误导。
func commandErrorResult(command string, err error) map[string]any {
	return map[string]any{
		"command":   command,
		"exit_code": -1,
		"stdout":    "",
		"stderr":    "",
		"error":     err.Error(),
	}
}

// selectBackend 解析一次工具调用的执行后端。显式 device 参数走设备解析器：
// 解析失败必须失败关闭，绝不能回落到会话默认设备或本机。
func (e *backendExecutor) selectBackend(ctx context.Context, c *pipeline.Call) (execution.Backend, error) {
	if e == nil || e.router == nil {
		return nil, errors.New("执行面未初始化")
	}
	device, ok := deviceArg(c.Args)
	if !ok {
		return nil, errors.New("device 必须是字符串（设备别名或 device_id）")
	}
	return e.router.SelectContextForDevice(ctx, c.SessionID, device)
}

// deviceArg 取可选的 device 参数（设备别名或 device_id）。缺省/空串表示使用
// 会话默认设备；**类型错误返回 ok=false**，不能当成空值静默回落默认设备。
func deviceArg(args map[string]any) (string, bool) {
	if args == nil {
		return "", true
	}
	raw, exists := args["device"]
	if !exists || raw == nil {
		return "", true
	}
	v, ok := raw.(string)
	if !ok {
		return "", false
	}
	return strings.TrimSpace(v), true
}

// commandArg 取非空命令字符串；空/非字符串视为「不接管」。
func commandArg(args map[string]any) (string, bool) {
	if args == nil {
		return "", false
	}
	command, ok := args["command"].(string)
	if !ok || strings.TrimSpace(command) == "" {
		return "", false
	}
	return command, true
}

// backgroundRequested 任一后台开关为 true 时回退（保持后台任务现状）。
func backgroundRequested(args map[string]any) bool {
	for _, key := range []string{"run_in_background", "background"} {
		if v, ok := args[key].(bool); ok && v {
			return true
		}
	}
	return false
}

// hasNonRoutedArgs 判断参数里是否带有执行面当前不承接的执行语义。
// 这些字段在 cortex Bash 里有效，忽略会改变命令行为，所以整条调用回退。
func hasNonRoutedArgs(args map[string]any) bool {
	for _, key := range []string{"args", "dir", "env", "stdin", "max_output_bytes"} {
		if v, ok := args[key]; ok && v != nil {
			return true
		}
	}
	return false
}

// backgroundArgPresent 报告是否出现了非显式 false 的后台开关。边缘后端不能
// 忽略畸形值，所以它比 backgroundRequested 更严格。
func backgroundArgPresent(args map[string]any) bool {
	for _, key := range []string{"run_in_background", "background"} {
		v, ok := args[key]
		if !ok || v == nil {
			continue
		}
		if b, isBool := v.(bool); isBool && !b {
			continue
		}
		return true
	}
	return false
}

// unsupportedEdgeArg 列出边缘协议无法表达的字段。dir 单独处理：设备可以按
// allowed_roots 做路径 jail，所以它被映射到 ExecRequest.Dir。
func unsupportedEdgeArg(args map[string]any) (string, bool) {
	for _, key := range []string{"args", "env", "stdin", "max_output_bytes"} {
		if v, ok := args[key]; ok && v != nil {
			return key, true
		}
	}
	return "", false
}

// dirArg 取显式 dir；缺省/空值表示工作区根，非字符串视为无效。
func dirArg(args map[string]any) (string, bool) {
	raw, ok := args["dir"]
	if !ok || raw == nil {
		return "", true
	}
	dir, ok := raw.(string)
	if !ok {
		return "", false
	}
	return dir, true
}

// commandTimeoutArg 解析 timeout（秒）。缺省/0 表示用执行面默认 30s。
// 类型不对或负数返回 false，调用方回退到原工具。
func commandTimeoutArg(args map[string]any) (time.Duration, bool) {
	raw, ok := args["timeout"]
	if !ok || raw == nil {
		return 0, true
	}
	var seconds float64
	switch v := raw.(type) {
	case int:
		seconds = float64(v)
	case int32:
		seconds = float64(v)
	case int64:
		seconds = float64(v)
	case uint:
		seconds = float64(v)
	case float64:
		seconds = v
	case float32:
		seconds = float64(v)
	case json.Number:
		f, err := v.Float64()
		if err != nil {
			return 0, false
		}
		seconds = f
	default:
		return 0, false
	}
	if seconds < 0 {
		return 0, false
	}
	if seconds > float64(executionMaxTimeout/time.Second) {
		seconds = float64(executionMaxTimeout / time.Second)
	}
	return time.Duration(seconds * float64(time.Second)), true
}
