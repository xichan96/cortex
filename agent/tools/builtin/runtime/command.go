package runtime

import (
	"context"
	_ "embed"
	stderrors "errors"
	"fmt"
	"strings"
	"time"

	"github.com/xichan96/cortex/agent/tools/builtin/fs"
	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/pkg/errors"
	"github.com/xichan96/cortex/pkg/shell"
)

type CommandTool struct {
	workspace string
}

func NewCommandTool(workspace string) types.Tool {
	return &CommandTool{
		workspace: workspace,
	}
}

func (t *CommandTool) Name() string {
	return "command"
}

//go:embed command.txt
var commandDescription string

func (t *CommandTool) Description() string {
	return commandDescription
}

func (t *CommandTool) Schema() map[string]interface{} {
	return map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"command": map[string]interface{}{
				"type":        "string",
				"description": "Command to execute",
			},
			"timeout": map[string]interface{}{
				"type":        "integer",
				"description": "Optional cap on command timeout in seconds; if omitted, uses the engine tool deadline when set, otherwise 30s",
			},
			"background": map[string]interface{}{
				"type":        "boolean",
				"description": "If true, run command in background; use job_output to get output, job_kill to terminate",
			},
		},
		"required": []string{"command"},
	}
}

func (t *CommandTool) Execute(ctx context.Context, input map[string]interface{}) (interface{}, error) {
	command, ok := input["command"].(string)
	if !ok {
		return nil, errors.EC_TOOL_PARAMETER_INVALID.Wrap(stderrors.New("invalid 'command' parameter: must be a string"))
	}
	if command == "" {
		return nil, errors.EC_PARAMETER_MISSING.Wrap(stderrors.New("'command' parameter cannot be empty"))
	}

	wd := fs.EffectiveWorkingDir(t.workspace)
	if background, _ := input["background"].(bool); background {
		bs, err := backgroundManager(ctx).Start(ctx, wd, nil, command)
		if err != nil {
			return nil, errors.EC_TOOL_EXECUTION_FAILED.Wrap(err)
		}
		return map[string]interface{}{
			"shell_id": bs.ID,
			"message":  "Started background command. Use job_output to check output, job_kill to terminate.",
		}, nil
	}

	timeout := 30 * time.Second
	if deadline, ok := ctx.Deadline(); ok {
		if rem := time.Until(deadline); rem > 0 {
			timeout = rem
		}
	}
	if timeoutVal, ok := input["timeout"].(float64); ok && timeoutVal > 0 {
		ut := time.Duration(timeoutVal) * time.Second
		if ut < timeout {
			timeout = ut
		}
	} else if timeoutVal, ok := input["timeout"].(int); ok && timeoutVal > 0 {
		ut := time.Duration(timeoutVal) * time.Second
		if ut < timeout {
			timeout = ut
		}
	}

	execCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// Memory hard cap on captured output (P2, tools-codex-eval §8.3): an
	// unbounded command could bloat process memory. The engine's F1 truncation
	// already caps what feeds the model; this caps what's buffered in RAM.
	sh := shell.NewShell(&shell.Options{
		WorkingDir:     wd,
		Env:            shell.EnvironNonInteractive(),
		MaxOutputBytes: 4 << 20, // 4MB per stream
	})
	stdout, stderr, err := sh.Exec(execCtx, command)

	if execCtx.Err() == context.DeadlineExceeded {
		return nil, errors.EC_TOOL_EXECUTION_TIMEOUT.Wrap(fmt.Errorf("command execution timeout after %v", timeout))
	}

	if err != nil {
		return map[string]interface{}{
			"command":   command,
			"exit_code": shell.ExitCode(err),
			"stdout":    stdout,
			"stderr":    stderr,
			"error":     err.Error(),
		}, nil
	}

	return map[string]interface{}{
		"command":   command,
		"exit_code": 0,
		"stdout":    stdout,
		"stderr":    stderr,
	}, nil
}

// IsConcurrencySafe implements types.ConcurrencySafeProvider: a simple
// read-only shell command can run alongside other read-only calls, while a
// command containing redirection/control operators stays a barrier. This
// mirrors Claude Code's read-only Bash classification.
func (t *CommandTool) IsConcurrencySafe(input map[string]interface{}) bool {
	cmd, _ := input["command"].(string)
	return isReadOnlyCommand(cmd)
}

var readOnlyCommandHeads = map[string]struct{}{
	"ls": {}, "cat": {}, "head": {}, "tail": {}, "grep": {}, "egrep": {}, "rg": {},
	"find": {}, "wc": {}, "which": {}, "diff": {}, "stat": {}, "du": {}, "pwd": {},
	"echo": {}, "printf": {}, "cd": {}, "true": {}, "date": {}, "uname": {},
	"id": {}, "file": {}, "tree": {},
}

func isReadOnlyCommand(cmd string) bool {
	cmd = strings.TrimSpace(cmd)
	if cmd == "" || strings.ContainsAny(cmd, ">|<`&;$\n") {
		return false
	}
	fields := strings.Fields(cmd)
	if len(fields) == 0 {
		return false
	}
	if fields[0] == "git" {
		if len(fields) < 2 {
			return false
		}
		switch fields[1] {
		case "status", "diff", "log", "show", "branch", "rev-parse", "ls-files", "grep":
			return true
		}
		return false
	}
	_, ok := readOnlyCommandHeads[fields[0]]
	return ok
}

func (t *CommandTool) Metadata() types.ToolMetadata {
	return types.ToolMetadata{
		SourceNodeName: "command",
		IsFromToolkit:  false,
		ToolType:       "runtime",
		// A shell command can write files, so a successful run must clear any
		// cached tool observations (Bash is exposed under this metadata).
		// Shell commands are barriers: never run alongside sibling calls.
		ConcurrencySafe: false,
		ExecutionMode:   types.ExecutionModeSequential,
		Extra:           map[string]interface{}{"invalidates_cache": true},
	}
}
