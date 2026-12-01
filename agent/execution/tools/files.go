package tools

// 文件工具（Read/Write/Edit）的边缘路由。
//
// 语义要与本机完全一致，所以不在远端重写格式化/容错逻辑：
//   - Read/Edit 先把远端文件镜像到临时文件，再用 cortex 自己的 fs 工具处理。
//     行号窗口、binary 检查、BOM/CRLF、hunks、空白容错与唯一性错误都原样复用。
//   - 返回值和错误里的临时路径会被替换回原始远端路径，临时目录在调用结束时删除。
//   - Write 直接走 EdgeBackend.WriteFile，但文案与 cortex Write 保持一致。
//
// 只有 Edge 后端会进入这里；local（以及 legacy）仍然委托给原工具。

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/xichan96/cortex/agent/pipeline"
	"github.com/xichan96/cortex/agent/tools/builtin/fs"

	"github.com/xichan96/cortex/agent/execution"
)

// executeFileTool 是 Read/Write/Edit 的统一入口。
//
// 先选择后端：resolver 报错（多设备/离线）必须返回 Go error 失败关闭，
// 绝不能回到本机执行。只有 KindEdge 才走远程文件协议；local 原样委托。
func (e *backendExecutor) executeFileTool(ctx context.Context, c *pipeline.Call) (any, error) {
	backend, err := e.selectBackend(ctx, c)
	if err != nil {
		return nil, err
	}
	if backend.Kind() != execution.KindEdge {
		return c.Tool.Execute(ctx, c.Args)
	}
	switch c.Name {
	case "Read":
		return executeEdgeRead(ctx, c.Args, backend, e.isNotFound)
	case "Write":
		return executeEdgeWrite(ctx, c.Args, backend, e.isNotFound)
	case "Edit":
		return executeEdgeEdit(ctx, c.Args, backend, e.isNotFound)
	default:
		// IsFileToolName 已经限定了三个名字，这里只是防御性回退。
		return c.Tool.Execute(ctx, c.Args)
	}
}

// edgeMaxReadBytes 返回后端允许的单次读取上限。EdgeBackend 暴露
// MaxReadBytes；其它 KindEdge 实现回落到公开默认值。
func edgeMaxReadBytes(backend execution.Backend) int64 {
	if limiter, ok := backend.(interface{ MaxReadBytes() int64 }); ok {
		if n := limiter.MaxReadBytes(); n > 0 {
			return n
		}
	}
	return execution.DefaultEdgeMaxReadBytes
}

// fileToolPath 与 cortex fs.pathArg 的取值规则一致：优先 file_path，
// 兼容进程内调用方使用的 path。空值交给工具报错。
func fileToolPath(args map[string]any) string {
	if p, ok := args["file_path"].(string); ok && p != "" {
		return p
	}
	if p, ok := args["path"].(string); ok && p != "" {
		return p
	}
	return ""
}

// edgeStat 读取远端元数据，并把 fs_not_found 翻译成 exists=false。
// 其它错误原样返回（传输/鉴权错误不能当成「文件不存在」继续写）。
func EdgeStat(ctx context.Context, backend execution.Backend, path string, isNotFound func(error) bool) (execution.FileInfo, bool, error) {
	info, err := backend.Stat(ctx, path)
	if err == nil {
		return info, true, nil
	}
	if isNotFound != nil && isNotFound(err) {
		return execution.FileInfo{Path: path}, false, nil
	}
	return execution.FileInfo{}, false, err
}

// executeEdgeRead 在设备上实现 cortex Read 的语义。
func executeEdgeRead(ctx context.Context, args map[string]any, backend execution.Backend, isNotFound func(error) bool) (any, error) {
	path := fileToolPath(args)
	if path == "" {
		return nil, errors.New("file_path is required")
	}
	info, exists, err := EdgeStat(ctx, backend, path, isNotFound)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, fmt.Errorf("File does not exist: %s", path)
	}
	if info.IsDir {
		// 与 cortex Read 相同的提示：不要把 Read 当目录列表工具。
		return nil, fmt.Errorf("Read only reads files: %s is a directory. Use Glob to list directory entries.", path)
	}
	maxRead := edgeMaxReadBytes(backend)
	if info.Size > maxRead {
		return nil, fileTooLargeError(path, info.Size, maxRead)
	}
	content, more, err := backend.ReadFile(ctx, path, 0, int(maxRead))
	if err != nil {
		return nil, err
	}
	if more {
		// 远端只返回了上限内的字节；绝不能把截断内容当成全文交给 Read。
		// 这里不引用 Stat 大小：更常见的原因是设备侧 read_max_bytes 比
		// Dojo 申请的上限更低，报实际大小会误导。
		return nil, fileExceedsReadLimitError(path)
	}

	dir, tempPath, err := mirrorToTempFile(content)
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()

	toolArgs := map[string]any{"file_path": tempPath}
	// offset/limit 是行号，不是字节；原样交给 cortex Read 做窗口计算。
	for _, key := range []string{"offset", "limit"} {
		if v, ok := args[key]; ok {
			toolArgs[key] = v
		}
	}
	out, err := fs.NewReadTool(dir).Execute(ctx, toolArgs)
	if err != nil {
		return nil, rewriteTempPathError(err, tempPath, path)
	}
	return rewriteTempPathValue(out, tempPath, path), nil
}

// executeEdgeWrite 实现 cortex Write 的文案与目录检查。
func executeEdgeWrite(ctx context.Context, args map[string]any, backend execution.Backend, isNotFound func(error) bool) (any, error) {
	path := fileToolPath(args)
	if path == "" {
		return nil, errors.New("file_path is required")
	}
	content, ok := args["content"].(string)
	if !ok {
		return nil, errors.New("content is required")
	}
	info, exists, err := EdgeStat(ctx, backend, path, isNotFound)
	if err != nil {
		return nil, err
	}
	if exists && info.IsDir {
		return nil, fmt.Errorf("path is a directory, not a file: %s", path)
	}
	// Write 保持 cortex 的覆盖写语义，不做 base_mtime 乐观锁。
	if err := backend.WriteFile(ctx, path, []byte(content), 0); err != nil {
		return nil, err
	}
	if exists {
		return fmt.Sprintf("The file %s has been updated successfully.", path), nil
	}
	return fmt.Sprintf("File created successfully at: %s", path), nil
}

// executeEdgeEdit 在临时镜像上运行 cortex Edit，再把结果写回设备。
//
// 这样 BOM/EOL/hunks/空白容错/唯一性判断全部复用 cortex 的实现，边缘侧只需要
// 负责搬运字节。写回时带 base_mtime：远端文件在读取后被改动会返回冲突，
// 避免静默覆盖别人的修改。
func executeEdgeEdit(ctx context.Context, args map[string]any, backend execution.Backend, isNotFound func(error) bool) (any, error) {
	path := fileToolPath(args)
	if path == "" {
		return nil, errors.New("file_path is required")
	}
	info, exists, err := EdgeStat(ctx, backend, path, isNotFound)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, fmt.Errorf("File does not exist: %s", path)
	}
	if info.IsDir {
		return nil, fmt.Errorf("cannot edit directory: %s", path)
	}
	maxRead := edgeMaxReadBytes(backend)
	if info.Size > maxRead {
		return nil, fileTooLargeError(path, info.Size, maxRead)
	}
	content, more, err := backend.ReadFile(ctx, path, 0, int(maxRead))
	if err != nil {
		return nil, err
	}
	if more {
		return nil, fileExceedsReadLimitError(path)
	}

	dir, tempPath, err := mirrorToTempFile(content)
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()

	// 只改写 file_path，其余参数（old_string/new_string/replace_all/hunks…）
	// 原样交给 cortex Edit。
	toolArgs := make(map[string]any, len(args)+1)
	for k, v := range args {
		toolArgs[k] = v
	}
	toolArgs["file_path"] = tempPath
	out, err := fs.NewEditTool(dir).Execute(ctx, toolArgs)
	if err != nil {
		return nil, rewriteTempPathError(err, tempPath, path)
	}
	edited, err := os.ReadFile(tempPath)
	if err != nil {
		return nil, fmt.Errorf("read edited mirror: %w", err)
	}
	if err := backend.WriteFile(ctx, path, edited, info.MTime); err != nil {
		return nil, err
	}
	return rewriteTempPathValue(out, tempPath, path), nil
}

// mirrorToTempFile 把远端内容写进一个全新的临时目录。每次调用独立目录，
// 避免 cortex Edit 的按路径内容快照在多次调用之间互相干扰。
func mirrorToTempFile(content []byte) (dir, path string, err error) {
	dir, err = os.MkdirTemp("", "dojo-edge-file-")
	if err != nil {
		return "", "", fmt.Errorf("create temp mirror: %w", err)
	}
	path = filepath.Join(dir, "content")
	if werr := os.WriteFile(path, content, 0o644); werr != nil {
		_ = os.RemoveAll(dir)
		return "", "", fmt.Errorf("write temp mirror: %w", werr)
	}
	return dir, path, nil
}

func fileTooLargeError(path string, size, limit int64) error {
	return fmt.Errorf(
		"File is too large to read in one call: %s (%d bytes, limit %d). Read a smaller file or use Bash.",
		path, size, limit,
	)
}

// fileExceedsReadLimitError is used when the device returned a capped chunk
// (EOF=false). The device may enforce its own read_max_bytes below the Dojo
// request, so no specific number is quoted: a larger number would be wrong
// for exactly the deployments where this error matters most.
func fileExceedsReadLimitError(path string) error {
	return fmt.Errorf(
		"File is too large to read in one call: %s (the device returned a truncated chunk). Read a smaller file or use Bash.",
		path,
	)
}

// rewriteTempPathValue 把工具返回值里的临时路径换回远端路径。
func rewriteTempPathValue(v any, tempPath, original string) any {
	s, ok := v.(string)
	if !ok {
		return v
	}
	return strings.ReplaceAll(s, tempPath, original)
}

// rewriteTempPathErrorErrorMessage 把错误文本里的临时路径换回远端路径，同时保留
// 原始错误的 Unwrap 链（context.Canceled 等仍可被 errors.Is 识别）。
func rewriteTempPathError(err error, tempPath, original string) error {
	if err == nil {
		return nil
	}
	msg := strings.ReplaceAll(err.Error(), tempPath, original)
	if msg == err.Error() {
		return err
	}
	return &rewrittenError{msg: msg, cause: err}
}

type rewrittenError struct {
	msg   string
	cause error
}

func (e *rewrittenError) Error() string { return e.msg }
func (e *rewrittenError) Unwrap() error { return e.cause }
