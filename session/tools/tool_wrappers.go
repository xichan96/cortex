package tools

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"

	agenttools "github.com/xichan96/cortex/agent/tools"
	"github.com/xichan96/cortex/agent/types"
	agentutils "github.com/xichan96/cortex/agent/utils"
)

// ApprovalRejectedError marks a user denial of a tool approval. It is an
// unrecoverable user veto: feeding it back to the model as a recoverable
// {ok:false} result would make the model retry the very tool the user just
// refused, looping until the doom detector fires. Wrappers (nonFatalTool) must
// pass it through as a real error so the engine surfaces the veto instead of
// resuming the loop. (BLOCKER-2)
//
// Implements FatalToolErrorKind so the engine treats a veto like any other fatal
// error: it surfaces in the observation AND short-circuits the errgroup instead
// of merely being recorded. (P4.2)
type ApprovalRejectedError struct {
	ToolName string
}

func (e *ApprovalRejectedError) Error() string {
	if e.ToolName != "" {
		return fmt.Sprintf("tool '%s' was rejected by user", e.ToolName)
	}
	return "tool approval was rejected by user"
}

// FatalToolErrorKind implements agent/types.FatalToolErrorKind.
func (e *ApprovalRejectedError) FatalToolErrorKind() {}

// Generic tool wrappers live in agent/tools (L2). Keep these aliases so
// existing session callers and tests continue to compile unchanged.

// WrapNonFatalTool converts recoverable tool errors into {ok:false} results
// while passing fatal errors through unchanged.
func WrapNonFatalTool(inner types.Tool) types.Tool {
	return agenttools.WrapNonFatalTool(inner)
}

// WrapToolResultLimiter caps tool output size.
func WrapToolResultLimiter(inner types.Tool, maxBytes, maxStringBytes int) types.Tool {
	return agenttools.WrapToolResultLimiter(inner, maxBytes, maxStringBytes)
}

// LoopDetectedError reports a repeated tool call that the loop detector stopped.
type LoopDetectedError struct {
	ToolName   string
	Suggestion string
}

func (e *LoopDetectedError) Error() string {
	return fmt.Sprintf("Loop detected with tool %s. %s", e.ToolName, e.Suggestion)
}

// FatalToolErrorKind implements agent/types.FatalToolErrorKind: a loop is not
// recoverable by retrying the same call, so it must unwind the iteration rather
// than being fed back to the model. (P4.2)
func (e *LoopDetectedError) FatalToolErrorKind() {}

type loopDetectingTool struct {
	inner     types.Tool
	sessionID string
	detector  agentutils.LoopDetector
	sender    ToolEventSender
}

// WrapLoopDetection wraps a tool with loop detection for one session.
func WrapLoopDetection(inner types.Tool, sessionID string, detector agentutils.LoopDetector, sender ToolEventSender) types.Tool {
	if inner == nil || sessionID == "" || detector == nil {
		return inner
	}
	return &loopDetectingTool{inner: inner, sessionID: sessionID, detector: detector, sender: sender}
}

func (t *loopDetectingTool) Name() string                   { return t.inner.Name() }
func (t *loopDetectingTool) Description() string            { return t.inner.Description() }
func (t *loopDetectingTool) Schema() map[string]interface{} { return t.inner.Schema() }
func (t *loopDetectingTool) Metadata() types.ToolMetadata   { return t.inner.Metadata() }

func loopDetectContent(toolName string, input map[string]interface{}) string {
	switch toolName {
	case "Bash", "execute_command", "command":
		if input != nil {
			if cmd, ok := input["command"].(string); ok && cmd != "" {
				return cmd
			}
		}
	}
	if input == nil {
		return ""
	}
	b, err := json.Marshal(input)
	if err != nil {
		return fmt.Sprintf("%v", input)
	}
	return string(b)
}

func (t *loopDetectingTool) Execute(ctx context.Context, input map[string]interface{}) (interface{}, error) {
	content := loopDetectContent(t.inner.Name(), input)

	action := agentutils.LoopDetectAction{
		Type:    t.inner.Name(),
		Content: content,
	}

	detectResult := t.detector.Detect(ctx, t.sessionID, action)

	if detectResult.IsLoop && detectResult.Level == "critical" {
		t.detector.RecordWithResult(t.sessionID, action, "")
		loopErr := &LoopDetectedError{
			ToolName:   t.inner.Name(),
			Suggestion: detectResult.Suggestion,
		}
		if t.sender != nil {
			t.sender.SendToolError(t.sessionID, "", t.inner.Name(), loopErr.Error())
		}
		return nil, loopErr
	}

	execResult, err := t.inner.Execute(ctx, input)

	var resultHash string
	if execResult != nil && err == nil {
		h := sha256.New()
		if bytes, ok := execResult.(string); ok {
			h.Write([]byte(bytes))
		} else {
			h.Write([]byte(fmt.Sprintf("%v", execResult)))
		}
		resultHash = fmt.Sprintf("%x", h.Sum(nil))[:16]
	}

	t.detector.RecordWithResult(t.sessionID, action, resultHash)

	var warningMsg string
	if detectResult.IsWarning {
		warningMsg = detectResult.Suggestion
	}

	if err != nil {
		return execResult, err
	}

	if warningMsg != "" {
		return map[string]interface{}{
			"ok":      true,
			"warning": warningMsg,
			"result":  execResult,
		}, nil
	}

	return execResult, err
}
