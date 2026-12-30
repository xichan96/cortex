package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/xichan96/cortex/agent/types"
	agentutils "github.com/xichan96/cortex/agent/utils"
)

// ProgressJudgeEvent is what a ProgressJudge wrapper reports when the judge
// decided the turn should be warned or stopped.
type ProgressJudgeEvent struct {
	Action string // "warn" or "stop"
	Reason string
	// Message is the ready-to-show text (the stop message already carries the
	// "Progress monitor stopped the turn:" prefix).
	Message string
}

// ProgressJudgeHook receives the judge outcome. It is called synchronously from
// the tool goroutine; implementations must be non-blocking.
type ProgressJudgeHook func(sessionID string, ev ProgressJudgeEvent)

// progressJudgingTool records each tool call/result into a per-session progress
// monitor and periodically asks the judge whether the turn is still making
// progress. It never blocks the tool result: warn/stop are reported through
// the hook, and a failing judge is always ignored (fail-open).
type progressJudgingTool struct {
	inner     types.Tool
	sessionID string
	monitor   *agentutils.ProgressMonitor
	judge     agentutils.ProgressJudge
	hook      ProgressJudgeHook
}

// WrapProgressJudge wraps a tool with semantic progress monitoring for one
// session. A nil monitor, judge or hook returns inner unchanged, so hosts that
// do not opt in pay nothing.
func WrapProgressJudge(inner types.Tool, sessionID string, monitor *agentutils.ProgressMonitor, judge agentutils.ProgressJudge, hook ProgressJudgeHook) types.Tool {
	if inner == nil || sessionID == "" || monitor == nil || judge == nil || hook == nil {
		return inner
	}
	return &progressJudgingTool{
		inner:     inner,
		sessionID: sessionID,
		monitor:   monitor,
		judge:     judge,
		hook:      hook,
	}
}

func (t *progressJudgingTool) Name() string                   { return t.inner.Name() }
func (t *progressJudgingTool) Description() string            { return t.inner.Description() }
func (t *progressJudgingTool) Schema() map[string]interface{} { return t.inner.Schema() }
func (t *progressJudgingTool) Metadata() types.ToolMetadata   { return t.inner.Metadata() }

func (t *progressJudgingTool) Execute(ctx context.Context, input map[string]interface{}) (interface{}, error) {
	out, err := t.inner.Execute(ctx, input)
	t.monitor.Record(t.inner.Name(), input, progressResultText(out, err), err != nil || progressResultIsError(out))
	t.check(ctx)
	return out, err
}

// check runs one judge round when the monitor says it is due. Errors are
// swallowed: a broken judge must never block real work.
func (t *progressJudgingTool) check(ctx context.Context) {
	if ctx != nil && ctx.Err() != nil {
		return
	}
	snap, ok := t.monitor.Begin()
	if !ok {
		return
	}
	verdict, reason, err := t.judge.Judge(ctx, snap)
	if err != nil {
		t.monitor.Abort()
		return
	}
	action, msg := t.monitor.Finish(verdict, reason)
	switch action {
	case agentutils.ProgressActionWarn:
		t.hook(t.sessionID, ProgressJudgeEvent{Action: "warn", Reason: msg, Message: agentutils.ProgressWarningMessage(msg)})
	case agentutils.ProgressActionStop:
		t.hook(t.sessionID, ProgressJudgeEvent{Action: "stop", Reason: msg, Message: msg})
	}
}

// progressResultText renders a tool result for the judge window, truncated to
// a readable size. Structured results are JSON-encoded so the judge sees the
// same shape the model does.
func progressResultText(out interface{}, err error) string {
	text := ""
	switch v := out.(type) {
	case nil:
	case string:
		text = v
	default:
		if b, merr := json.Marshal(v); merr == nil {
			text = string(b)
		} else {
			text = fmt.Sprintf("%v", v)
		}
	}
	if strings.TrimSpace(text) == "" && err != nil {
		text = err.Error()
	}
	return text
}

// progressResultIsError reports whether a structured tool result carries a
// failure marker ({"ok":false} or a non-zero exit_code).
func progressResultIsError(out interface{}) bool {
	m, ok := out.(map[string]interface{})
	if !ok {
		return false
	}
	if v, ok := m["ok"].(bool); ok && !v {
		return true
	}
	if v, ok := m["exit_code"]; ok {
		switch code := v.(type) {
		case int:
			return code != 0
		case int64:
			return code != 0
		case float64:
			return code != 0
		}
	}
	return false
}
