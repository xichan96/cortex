package tools

import (
	"context"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"strings"

	"github.com/xichan96/cortex/agent/types"
	pkgerrors "github.com/xichan96/cortex/pkg/errors"
)

// Generic tool wrappers shared by L2 subagent composition and L3 hosts.
//
// These wrappers only depend on agent/types, so they belong to the mechanism
// layer. session/tools re-exports them for compatibility with existing callers.

// nonFatalTool prevents tool execution errors from terminating the agent loop.
// Instead, it returns the error as part of the tool result so the LLM can see it and correct.
type nonFatalTool struct {
	inner types.Tool
}

// WrapNonFatalTool converts recoverable tool errors into {ok:false} results
// while passing fatal errors through unchanged.
func WrapNonFatalTool(inner types.Tool) types.Tool {
	if inner == nil {
		return nil
	}
	return &nonFatalTool{inner: inner}
}

func (t *nonFatalTool) Name() string                   { return t.inner.Name() }
func (t *nonFatalTool) Description() string            { return t.inner.Description() }
func (t *nonFatalTool) Schema() map[string]interface{} { return t.inner.Schema() }
func (t *nonFatalTool) Metadata() types.ToolMetadata   { return t.inner.Metadata() }

func (t *nonFatalTool) Execute(ctx context.Context, input map[string]interface{}) (interface{}, error) {
	result, err := t.inner.Execute(ctx, input)
	if err == nil {
		return result, nil
	}
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}

	// E7 (tools-codex-eval §7.3): errors that retrying the same input cannot
	// fix are classified fatal even though they don't implement
	// FatalToolErrorKind yet (MCP connection-state, auth credentials). This
	// must run before the IsFatalToolError check so the classifier's fatal
	// wrap is honored by it.
	err = classifyToolError(err)

	// Fatal errors cannot be fixed by retrying the same input, so pass them
	// through as real errors instead of feeding them back to the model:
	//   - FatalToolError (schema/input failures, F3);
	//   - ApprovalRejectedError (user veto, BLOCKER-2);
	//   - LoopDetectedError (same input already loops, F2/F3).
	// types.IsFatalToolError unwraps %w chains, so wrapped variants are caught
	// too. (P4.2)
	if types.IsFatalToolError(err) {
		return nil, err
	}

	return map[string]interface{}{
		"ok":    false,
		"tool":  t.inner.Name(),
		"error": err.Error(),
		"hint":  nonFatalToolHint(t.inner.Name(), err),
	}, nil
}

// classifyToolError promotes non-retryable state errors to fatal (E7,
// tools-codex-eval §7.3): retrying the same input cannot succeed when the
// tool's connection state or credentials are broken, so feeding the error back
// to the model only wastes tokens in an unwinnable retry loop.
//
// Covers: credential/auth failures (EC_TOOL_AUTH_ERROR) and MCP connection
// state errors (server not connected, client init/start failed). Other MCP
// 11xxx errors (e.g. EC_MCP_TOOL_RETURNED_ERROR) stay recoverable — the server
// may be transiently failing and a retry can succeed.
func classifyToolError(err error) error {
	if err == nil {
		return nil
	}
	var ec *pkgerrors.Error
	if !stderrors.As(err, &ec) {
		return err
	}
	switch ec.Code {
	case pkgerrors.EC_TOOL_AUTH_ERROR.Code,
		pkgerrors.EC_MCP_NOT_CONNECTED.Code,
		pkgerrors.EC_MCP_CLIENT_INIT_FAILED.Code,
		pkgerrors.EC_MCP_CLIENT_START_FAILED.Code,
		pkgerrors.EC_MCP_CLIENT_CREATE_FAILED.Code:
		return &types.FatalToolError{Err: err, Reason: "non-retryable tool state error"}
	}
	return err
}

func nonFatalToolHint(name string, err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	if (name == "Bash" || name == "execute_command") && strings.Contains(msg, "command is not allowed") {
		return "command execution is not allowed. Please use a single safe command, or use Glob/Grep/Read to split the task."
	}
	if name == "Grep" && (strings.Contains(msg, "executable file not found") || strings.Contains(msg, "no such file or directory")) {
		return "ripgrep (rg) is not installed in the current environment. Please install it first, or use Glob/Read to split the task."
	}
	return ""
}

// toolResultLimiter limits the maximum length of a tool's output to prevent token overflow.
type toolResultLimiter struct {
	inner          types.Tool
	maxBytes       int
	maxStringBytes int
}

// WrapToolResultLimiter caps tool output size. Non-positive limits use the
// historical defaults (120 KB / 60 KB strings).
func WrapToolResultLimiter(inner types.Tool, maxBytes, maxStringBytes int) types.Tool {
	if inner == nil {
		return nil
	}
	if maxBytes <= 0 {
		maxBytes = 120_000
	}
	if maxStringBytes <= 0 {
		maxStringBytes = 60_000
	}
	return &toolResultLimiter{inner: inner, maxBytes: maxBytes, maxStringBytes: maxStringBytes}
}

func (t *toolResultLimiter) Name() string                   { return t.inner.Name() }
func (t *toolResultLimiter) Description() string            { return t.inner.Description() }
func (t *toolResultLimiter) Schema() map[string]interface{} { return t.inner.Schema() }
func (t *toolResultLimiter) Metadata() types.ToolMetadata   { return t.inner.Metadata() }

func (t *toolResultLimiter) Execute(ctx context.Context, input map[string]interface{}) (interface{}, error) {
	result, err := t.inner.Execute(ctx, input)
	if err != nil {
		return nil, err
	}

	// For strings, check length directly to avoid JSON marshaling overhead
	if strResult, ok := result.(string); ok {
		if len(strResult) > t.maxStringBytes {
			return map[string]interface{}{
				"ok":    false,
				"error": fmt.Sprintf("Tool result is too large (%d bytes), exceeding maximum allowed size (%d bytes). Please refine your query.", len(strResult), t.maxStringBytes),
			}, nil
		}
		return result, nil
	}

	// For byte slices, check length directly
	if byteResult, ok := result.([]byte); ok {
		if len(byteResult) > t.maxBytes {
			return map[string]interface{}{
				"ok":    false,
				"error": fmt.Sprintf("Tool result is too large (%d bytes), exceeding maximum allowed size (%d bytes). Please refine your query.", len(byteResult), t.maxBytes),
			}, nil
		}
		return result, nil
	}

	// For complex objects, use string representation first if possible
	if stringer, ok := result.(fmt.Stringer); ok {
		str := stringer.String()
		if len(str) > t.maxStringBytes {
			return map[string]interface{}{
				"ok":    false,
				"error": fmt.Sprintf("Tool result is too large (%d bytes), exceeding maximum allowed size (%d bytes).", len(str), t.maxStringBytes),
			}, nil
		}
		// Continue to let JSON marshalling handle it if it passed string length check
	}

	// Simple check: convert to JSON and measure length
	b, err := json.Marshal(result)
	if err != nil {
		// Fallback: try to convert to string representation
		strResult := fmt.Sprintf("%v", result)
		if len(strResult) > t.maxStringBytes {
			return map[string]interface{}{
				"ok":    false,
				"error": fmt.Sprintf("Tool result (stringified) is too large (%d bytes), exceeding maximum allowed size (%d bytes).", len(strResult), t.maxStringBytes),
			}, nil
		}
		// If it's small enough, return the original result (caller handles marshaling/processing)
		// But warn about marshaling issue if possible, or just let it pass as raw object
		return result, nil
	}

	if len(b) > t.maxBytes {
		return map[string]interface{}{
			"ok":    false,
			"error": fmt.Sprintf("Tool result is too large (%d bytes), exceeding maximum allowed size (%d bytes). Please refine your query to return less data.", len(b), t.maxBytes),
		}, nil
	}

	return result, nil
}
