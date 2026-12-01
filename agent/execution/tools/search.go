package tools

// 搜索工具（Glob/Grep）的边缘路由。
//
// 语义要与本机完全一致，所以不在远端重写匹配/格式化逻辑：
//   - 先在设备上用 ripgrep 找出候选文件（Glob 用 rg --files，Grep 用 rg -l）；
//   - 再把候选文件镜像到本地临时目录（Glob 只建空文件，Grep 复制内容）；
//   - 最后让 cortex 自己的 search 工具在镜像上做匹配、上下文、计数与格式化。
//
// 这样 pattern 语义、-n/-A/-B/-C/-o、output_mode=count 的摘要、head_limit、
// type/Glob 二次过滤都与本机一致，边缘侧只负责「列出哪些文件」和「搬运字节」。
//
// 远端的 rg 只接收固定 flags 和 shell-quoted 参数：pattern/path 永远作为一个
// 参数传入，不可能被解释成额外的 shell 命令。
//
// 只有 Edge 后端会进入这里；local（以及 legacy）仍然委托给原工具。

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/xichan96/cortex/agent/pipeline"
	"github.com/xichan96/cortex/agent/tools/builtin/search"

	"github.com/xichan96/cortex/agent/execution"
)

const (
	// edgeSearchTimeout 给 rg 留出比普通 Bash（30s）更长的预算：跨文件搜索
	// 大仓库可能偏慢，但也不应无限挂起。
	edgeSearchTimeout = 60 * time.Second

	// maxEdgeGrepMirrorFiles 限制一次 Grep 最多镜像多少候选文件。
	// rg -l 不应用 Glob/type 过滤（交给 cortex 二次过滤），所以 pattern 过宽时
	// 候选集合可能远大于最终结果；超过上限直接给可行动错误。
	maxEdgeGrepMirrorFiles = 5000
	// maxEdgeGrepMirrorBytes 限制一次 Grep 镜像的总字节数。
	maxEdgeGrepMirrorBytes = int64(64 << 20)
	// maxEdgeGlobMirrorFiles 是 Glob 的安全上限：rg --files 在超大仓库里可能
	// 列出几十万文件，逐个建空文件会耗尽 Dojo 服务器的 inode/时间。
	maxEdgeGlobMirrorFiles = 20000
)

// errEdgeSearchTooLarge 是镜像过程中超出总字节预算的内部哨兵；调用方把它
// 翻译成可行动错误，而不是当成「跳过该文件」。
var errEdgeSearchTooLarge = errors.New("edge search mirror exceeds size budget")

// IsSearchToolName 报告该工具是否属于搜索类。与文件工具一样，它们只在
// 边缘后端上被接管；local（以及 legacy）原样委托给 cortex 的实现。
func IsSearchToolName(name string) bool {
	switch name {
	case "Glob", "Grep":
		return true
	default:
		return false
	}
}

// executeSearchTool 是 Glob/Grep 的统一入口。
//
// 与 executeFileTool 相同的失败关闭规则：resolver 报错（设备离线/读取会话
// 失败）必须返回 Go error，绝不能回到本机搜索。只有 KindEdge 才做远端搜索。
func (e *backendExecutor) executeSearchTool(ctx context.Context, c *pipeline.Call) (any, error) {
	backend, err := e.selectBackend(ctx, c)
	if err != nil {
		return nil, err
	}
	if backend.Kind() != execution.KindEdge {
		return c.Tool.Execute(ctx, c.Args)
	}
	switch c.Name {
	case "Glob":
		return executeEdgeGlob(ctx, c.Args, backend, e.isNotFound)
	case "Grep":
		return executeEdgeGrep(ctx, c.Args, backend, e.isNotFound)
	default:
		// IsSearchToolName 已经限定了两个名字，这里只是防御性回退。
		return c.Tool.Execute(ctx, c.Args)
	}
}

// edgeWorkspace 取后端绑定的工作区。EdgeBackend 暴露 Workspace()；其它
// KindEdge 实现没有时返回空串（此时绝对路径无法映射，交由调用方报错）。
func edgeWorkspace(backend execution.Backend) string {
	if provider, ok := backend.(interface{ Workspace() string }); ok {
		return strings.TrimSpace(provider.Workspace())
	}
	return ""
}

// shellQuote 把任意字符串变成一个只含字面量的 POSIX shell 参数：
// 单引号包裹，内部的单引号写成 '\”。命令里绝不允许出现未引用的
// pattern/path，否则模型可控的字符串就能注入额外命令。
func ShellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// searchBoolArg 与 cortex search 的 inputBool 一致：接受 bool 和 "true" 字符串。
func searchBoolArg(args map[string]any, key string) bool {
	switch v := args[key].(type) {
	case bool:
		return v
	case string:
		return strings.EqualFold(v, "true")
	}
	return false
}

// edgeSearchPathArg 把工具的 path 参数转换成「相对工作区」的路径。
//
// 远端 rg 以工作区为 cwd 执行，cortex 工具以临时镜像根为 workspace 执行，
// 两者都使用同一套相对路径。provided 表示调用方是否显式给了 path。
func edgeSearchPathArg(args map[string]any, workspace string) (rel string, provided bool, err error) {
	raw, ok := args["path"].(string)
	if !ok || raw == "" {
		return ".", false, nil
	}
	if strings.IndexByte(raw, 0) >= 0 {
		return "", false, errors.New("path 不能包含 NUL 字符")
	}
	if strings.HasPrefix(raw, "~") {
		return "", false, errors.New("设备搜索不支持 ~ 路径：请使用设备工作区内的相对路径或绝对路径")
	}
	if filepath.IsAbs(raw) {
		if workspace == "" {
			return "", false, fmt.Errorf("会话未绑定设备工作区：绝对路径 %q 无法映射；请改用相对路径", raw)
		}
		rel, relErr := filepath.Rel(filepath.Clean(workspace), filepath.Clean(raw))
		if relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return "", false, fmt.Errorf("path %q 不在设备工作区 %s 内：不会在设备外搜索，也不会回退本机", raw, workspace)
		}
		return filepath.ToSlash(rel), true, nil
	}
	cleaned := filepath.Clean(raw)
	if cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
		return "", false, fmt.Errorf("path %q 越出设备工作区：不会在设备外搜索，也不会回退本机", raw)
	}
	return filepath.ToSlash(cleaned), true, nil
}

// parseRipgrepFiles 解析 rg --null 的输出。NUL 分隔保证含换行的文件名也
// 不会被拆成两个条目；空条目（末尾终止符）与 "." 会被忽略。
func parseRipgrepFiles(out []byte, workspace string) ([]string, error) {
	if len(out) == 0 {
		return nil, nil
	}
	fields := strings.Split(string(out), "\x00")
	files := make([]string, 0, len(fields))
	for _, field := range fields {
		if field == "" {
			continue
		}
		rel, err := edgeMirrorRelPath(field, workspace)
		if err != nil {
			return nil, err
		}
		if rel == "" || rel == "." {
			continue
		}
		files = append(files, rel)
	}
	return files, nil
}

// edgeMirrorRelPath 把 rg 输出的路径归一化为镜像内的相对路径。正常情况下
// rg 已经输出相对路径（cwd 是工作区）；绝对路径只在异常/实现变化时出现，
// 仍然按工作区做一次边界校验，绝不把镜像写到工作区之外。
func edgeMirrorRelPath(p, workspace string) (string, error) {
	if filepath.IsAbs(p) {
		if workspace == "" {
			return "", fmt.Errorf("设备返回了绝对路径 %q，但会话未绑定工作区，无法映射", p)
		}
		rel, err := filepath.Rel(filepath.Clean(workspace), filepath.Clean(p))
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return "", fmt.Errorf("设备返回的路径 %q 不在工作区 %s 内", p, workspace)
		}
		return filepath.ToSlash(rel), nil
	}
	cleaned := filepath.Clean(filepath.FromSlash(p))
	if cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("设备返回的路径 %q 越出工作区", p)
	}
	return filepath.ToSlash(cleaned), nil
}

// edgeRipgrep 执行一条只读的 rg 命令。exit 1（没有文件/没有匹配）是正常
// 空结果；其余非零退出码翻译成可行动错误。
func edgeRipgrep(ctx context.Context, backend execution.Backend, command string) (stdout []byte, empty bool, err error) {
	res, err := backend.Exec(ctx, execution.ExecRequest{
		Mode:    execution.ExecShell,
		Command: command,
		// Dir 留空：EdgeBackend 会使用绑定工作区作为 cwd。
		Timeout:        edgeSearchTimeout,
		MaxOutputBytes: executionMaxOutputBytes,
	})
	if err != nil {
		return nil, false, err
	}
	if res.Truncated {
		return nil, false, fmt.Errorf(
			"设备上的搜索输出被截断（超过 %d MB）：请缩小 path 或 pattern 后重试",
			executionMaxOutputBytes>>20,
		)
	}
	switch res.ExitCode {
	case 0:
		return res.Stdout, false, nil
	case 1:
		return nil, true, nil
	}
	if ripgrepMissing(res) {
		return nil, false, fmt.Errorf(
			"设备上未找到 ripgrep (rg)：边缘 Glob/Grep 需要设备安装 ripgrep；" +
				"请安装后重试，或改用 Bash 的 grep/find",
		)
	}
	stderr := strings.TrimSpace(string(res.Stderr))
	if stderr == "" {
		stderr = "无错误输出"
	}
	return nil, false, fmt.Errorf("设备上的 ripgrep 执行失败（exit %d）：%s", res.ExitCode, stderr)
}

// ripgrepMissing 识别「设备没有 rg」。shell 找不到命令时通常退出 127，
// 不同 shell 的 stderr 文案不同（sh/bash/zsh），所以两者都看。
func ripgrepMissing(res execution.ExecResult) bool {
	if res.ExitCode == 127 {
		return true
	}
	stderr := strings.ToLower(string(res.Stderr))
	return strings.Contains(stderr, "command not found") ||
		(strings.Contains(stderr, "not found") && strings.Contains(stderr, "rg"))
}

// edgeGlobPattern 把工作区内的绝对 Glob pattern 转成相对 pattern。
//
// 本机 cortex Glob 支持绝对 pattern（先用固定前缀确定搜索根，再匹配剩余
// 部分）；镜像的 workspace 是临时目录，绝对 pattern 会被 SafePath 拒绝。
// 这里用 filepath.Rel 做同样的「固定前缀 → 相对」映射，通配符段原样保留，
// 因此 "/work/sub/**/*.go" 会变成 "sub/**/*.go"，匹配结果与输出仍由 cortex
// 决定。工作区外的绝对 pattern 直接给出可行动错误，绝不悄悄扩大搜索范围。
func edgeGlobPattern(pattern, workspace string) (string, error) {
	if !filepath.IsAbs(pattern) {
		return pattern, nil
	}
	if strings.IndexByte(pattern, 0) >= 0 {
		return "", errors.New("pattern 不能包含 NUL 字符")
	}
	if workspace == "" {
		return "", fmt.Errorf(
			"边缘 Glob 无法映射绝对 pattern %q：会话未绑定设备工作区；请改用相对 pattern",
			pattern,
		)
	}
	rel, err := filepath.Rel(filepath.Clean(workspace), filepath.Clean(pattern))
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf(
			"Glob pattern %q 不在设备工作区 %s 内：请改用工作区内的路径或相对 pattern",
			pattern, workspace,
		)
	}
	return filepath.ToSlash(rel), nil
}

// executeEdgeGlob 在设备上列出文件，再在空文件镜像上运行 cortex Glob。
//
// 取舍：rg --files 默认遵守 gitignore、不列隐藏文件，而本机 cortex Glob
// 只跳过 .git/node_modules 等噪声目录、不排除隐藏文件。因此远端 Glob 的
// 结果集合可能比本机略小；pattern 匹配与输出格式仍由 cortex 决定。
func executeEdgeGlob(ctx context.Context, args map[string]any, backend execution.Backend, isNotFound func(error) bool) (any, error) {
	pattern, _ := args["pattern"].(string)
	if pattern == "" {
		return nil, errors.New("pattern is required")
	}
	workspace := edgeWorkspace(backend)
	pattern, err := edgeGlobPattern(pattern, workspace)
	if err != nil {
		return nil, err
	}
	relPath, provided, err := edgeSearchPathArg(args, workspace)
	if err != nil {
		return nil, err
	}

	dir, err := os.MkdirTemp("", "dojo-edge-search-")
	if err != nil {
		return nil, fmt.Errorf("create search mirror: %w", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()

	// 显式 path 子目录/文件在「没有候选文件」时也要存在于镜像里：否则
	// cortex Glob 的 os.Stat 会报路径不存在，而不是返回空结果。先按设备上的
	// 真实类型建好（文件建空文件），后面的候选文件会按内容覆盖。Stat 放在
	// rg 之前：路径不存在时直接失败关闭，而不是先跑一条注定失败的搜索。
	if err := ensureMirrorSearchRoot(ctx, backend, dir, relPath, provided, isNotFound); err != nil {
		return nil, err
	}

	command := "rg --files --null --no-config -- " + ShellQuote(relPath)
	stdout, empty, err := edgeRipgrep(ctx, backend, command)
	if err != nil {
		return nil, err
	}
	var files []string
	if !empty {
		files, err = parseRipgrepFiles(stdout, workspace)
		if err != nil {
			return nil, err
		}
	}
	if len(files) > maxEdgeGlobMirrorFiles {
		return nil, fmt.Errorf(
			"设备文件列表过大（%d 个，上限 %d）：请缩小 path 或 pattern 后重试",
			len(files), maxEdgeGlobMirrorFiles,
		)
	}

	// Glob 只看文件名，空文件足够；保持相对目录结构让 path 语义不变。
	for _, rel := range files {
		if err := writeMirrorFile(dir, rel, nil); err != nil {
			return nil, err
		}
	}

	toolArgs := cloneSearchArgs(args)
	toolArgs["pattern"] = pattern
	if provided {
		toolArgs["path"] = relPath
	} else {
		delete(toolArgs, "path")
	}
	out, err := search.NewGlobTool(dir).Execute(ctx, toolArgs)
	if err != nil {
		return nil, rewriteSearchTempError(err, dir, workspace)
	}
	return rewriteSearchTempValue(out, dir, workspace), nil
}

// executeEdgeGrep 先用 rg -l 找候选文件，再把它们镜像到本地并运行 cortex Grep。
//
// 候选搜索只传 -e/-i/-U 与 path，不传 Glob/type：这两项留给 cortex 在镜像
// 上二次过滤，保证过滤语义（basename 匹配、type 扩展名表等）与本机一致。
func executeEdgeGrep(ctx context.Context, args map[string]any, backend execution.Backend, isNotFound func(error) bool) (any, error) {
	return executeEdgeGrepLimited(ctx, args, backend, maxEdgeGrepMirrorFiles, maxEdgeGrepMirrorBytes, isNotFound)
}

// executeEdgeGrepLimited is executeEdgeGrep with explicit mirror limits. Tests
// use it to exercise the cap without materializing a 64MB candidate set.
func ExecuteEdgeGrepLimited(
	ctx context.Context,
	args map[string]any,
	backend execution.Backend,
	maxFiles int,
	maxBytes int64,
) (any, error) {
	return executeEdgeGrepLimited(ctx, args, backend, maxFiles, maxBytes, nil)
}

func executeEdgeGrepLimited(
	ctx context.Context,
	args map[string]any,
	backend execution.Backend,
	maxFiles int,
	maxBytes int64,
	isNotFound func(error) bool,
) (any, error) {
	pattern, _ := args["pattern"].(string)
	if pattern == "" {
		return nil, errors.New("pattern is required")
	}
	workspace := edgeWorkspace(backend)
	relPath, provided, err := edgeSearchPathArg(args, workspace)
	if err != nil {
		return nil, err
	}

	dir, err := os.MkdirTemp("", "dojo-edge-search-")
	if err != nil {
		return nil, fmt.Errorf("create search mirror: %w", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()

	// Stat 放在 rg 之前：显式 path 不存在时直接失败关闭；path 是文件时先建
	// 空文件，后续读到内容会覆盖。这样有/无匹配都与本机语义一致。
	if err := ensureMirrorSearchRoot(ctx, backend, dir, relPath, provided, isNotFound); err != nil {
		return nil, err
	}

	var b strings.Builder
	b.WriteString("rg -l --null --no-config")
	if searchBoolArg(args, "-i") {
		b.WriteString(" -i")
	}
	if searchBoolArg(args, "multiline") {
		b.WriteString(" -U")
	}
	b.WriteString(" -e ")
	b.WriteString(ShellQuote(pattern))
	b.WriteString(" -- ")
	b.WriteString(ShellQuote(relPath))

	stdout, empty, err := edgeRipgrep(ctx, backend, b.String())
	if err != nil {
		return nil, err
	}
	var files []string
	if !empty {
		files, err = parseRipgrepFiles(stdout, workspace)
		if err != nil {
			return nil, err
		}
	}
	if len(files) > maxFiles {
		return nil, fmt.Errorf(
			"匹配文件过多（%d 个，上限 %d）：请缩小 path、pattern 或 Glob 后重试",
			len(files), maxFiles,
		)
	}

	total := int64(0)
	for _, rel := range files {
		remaining := maxBytes - total
		content, readErr := readEdgeSearchFile(ctx, backend, rel, remaining)
		if readErr != nil {
			if errors.Is(readErr, errEdgeSearchTooLarge) {
				return nil, fmt.Errorf(
					"匹配文件总内容超过 %d MB：请缩小 path、pattern 或 Glob 后重试",
					maxBytes>>20,
				)
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			// 二进制/不可读/权限错误：与 cortex Grep 一致，跳过该文件。
			continue
		}
		total += int64(len(content))
		if err := writeMirrorFile(dir, rel, content); err != nil {
			return nil, err
		}
	}

	toolArgs := cloneSearchArgs(args)
	if provided {
		toolArgs["path"] = relPath
	} else {
		delete(toolArgs, "path")
	}
	out, err := search.NewGrepTool(dir).Execute(ctx, toolArgs)
	if err != nil {
		return nil, rewriteSearchTempError(err, dir, workspace)
	}
	return rewriteSearchTempValue(out, dir, workspace), nil
}

// readEdgeSearchFile 读取一个候选文件的完整内容。EdgeBackend.ReadFile 单次
// 返回上限内的分块，more=true 时继续读；budget 是本次 Grep 剩余的总字节预算，
// 超出返回 errEdgeSearchTooLarge（不静默截断，避免漏掉匹配后误报计数）。
func readEdgeSearchFile(ctx context.Context, backend execution.Backend, path string, budget int64) ([]byte, error) {
	var buf []byte
	var offset int64
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		chunk, more, err := backend.ReadFile(ctx, path, offset, 0)
		if err != nil {
			return nil, err
		}
		buf = append(buf, chunk...)
		if int64(len(buf)) > budget {
			return nil, errEdgeSearchTooLarge
		}
		if !more || len(chunk) == 0 {
			return buf, nil
		}
		offset += int64(len(chunk))
	}
}

// ensureMirrorSearchRoot 按设备上的真实类型准备显式 path 在镜像里的节点。
//
// path 可能是目录，也可能是一个文件（cortex Glob/Grep 都支持）。先 Stat，
// 目录就 MkdirAll；文件就创建父目录并预建一个空文件（后续候选文件有内容时
// 覆盖）。这样 path=文件 在有/无匹配时都与本机一致，也不会把文件误建成
// 目录导致 writeMirrorFile/Stat 失败。path 省略（"."）时镜像根已存在。
//
// Stat 失败（设备上不存在/传输错误）直接失败关闭：不猜测类型，也不回退本机。
func ensureMirrorSearchRoot(
	ctx context.Context,
	backend execution.Backend,
	root, relPath string,
	provided bool,
	isNotFound func(error) bool,
) error {
	if !provided || relPath == "" || relPath == "." {
		return nil
	}
	info, exists, err := EdgeStat(ctx, backend, relPath, isNotFound)
	if err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("path does not exist on the device: %s", relPath)
	}
	dest := filepath.Join(root, filepath.FromSlash(relPath))
	if info.IsDir {
		if err := os.MkdirAll(dest, 0o755); err != nil {
			return fmt.Errorf("create search mirror dir: %w", err)
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return fmt.Errorf("create search mirror parent: %w", err)
	}
	// 候选文件可能已经写入内容；只在缺失时建空文件，绝不截断。
	if _, statErr := os.Stat(dest); statErr == nil {
		return nil
	}
	if err := os.WriteFile(dest, nil, 0o644); err != nil {
		return fmt.Errorf("create search mirror file: %w", err)
	}
	return nil
}

// writeMirrorFile 在镜像里创建（或覆盖）一个文件，并补齐父目录。
func writeMirrorFile(root, rel string, content []byte) error {
	dest := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return fmt.Errorf("create search mirror dir: %w", err)
	}
	if err := os.WriteFile(dest, content, 0o644); err != nil {
		return fmt.Errorf("write search mirror: %w", err)
	}
	return nil
}

// cloneSearchArgs 复制参数表，避免改写调用方（以及同批其它工具）看到的 args。
func cloneSearchArgs(args map[string]any) map[string]any {
	out := make(map[string]any, len(args)+1)
	for k, v := range args {
		out[k] = v
	}
	return out
}

// searchTempDisplay 把镜像根映射回调用方熟悉的路径：绑定工作区，未知时为 "."。
func searchTempDisplay(workspace string) string {
	if workspace = strings.TrimSpace(workspace); workspace != "" {
		return workspace
	}
	return "."
}

func rewriteSearchTempError(err error, tempRoot, workspace string) error {
	return rewriteTempPathError(err, tempRoot, searchTempDisplay(workspace))
}

func rewriteSearchTempValue(v any, tempRoot, workspace string) any {
	return rewriteTempPathValue(v, tempRoot, searchTempDisplay(workspace))
}
