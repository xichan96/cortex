package dino

import (
	"context"
	"fmt"
	"strings"

	"github.com/xichan96/cortex/agent/pipeline"
	"github.com/xichan96/cortex/agent/types"
)

// CommandDecision is a CommandPolicy's verdict for one shell command.
type CommandDecision string

const (
	// CommandAllow lets the call proceed. It never bypasses the existing
	// permission ruleset or approval wrappers: they are evaluated first (or
	// wrap the call) and keep their say. "allow" only means "the command
	// itself is acceptable".
	CommandAllow CommandDecision = "allow"
	// CommandAsk escalates the call to the existing approval flow. When the
	// pipeline runs its "approval" authorizer it routes to the same broker a
	// permission "ask" would use (one prompt, not a second channel); outside
	// that mode the call simply flows into the legacy approval wrapper.
	CommandAsk CommandDecision = "ask"
	// CommandDeny blocks the call before execution. The tool does not run and
	// the model receives an error carrying the reason.
	CommandDeny CommandDecision = "deny"
)

// CommandPolicy classifies a shell command before the Bash tool executes it.
// It is the parameter-level complement to Config.Permission (which matches
// tool names only): hosts express rules such as "only read-only commands",
// "only `pdftotext ... -`", or "never touch credential paths" here instead of
// re-implementing Bash approval.
//
// The check runs before execution but never replaces the existing gates:
//
//   - permission deny still wins, even if the policy would allow;
//   - allow does not skip permission/approval, it only accepts the command;
//   - ask is handed to the normal approval semantics (pipeline broker in
//     approval mode, legacy approval wrapper otherwise); when the legacy path
//     has no approval wrapper for the tool, the call fails closed instead of
//     executing silently;
//   - deny stops the call before anything runs (and before a prompt).
//
// A nil policy disables the hook entirely. An empty or unknown decision from a
// non-nil policy fails closed (treated as deny) because this is a security
// gate. reason is user/model facing; return "" to use a generic message.
//
// Check may be called concurrently for different sessions; implementations
// must be safe for concurrent use.
type CommandPolicy interface {
	Check(ctx context.Context, sessionID, command string) (decision CommandDecision, reason string)
}

// isCommandToolName reports the tool names that carry a shell command. "Bash"
// is the dino builtin; the other two are the runtime tool names hosts may
// inject under the same semantics.
func isCommandToolName(name string) bool {
	switch name {
	case "Bash", "command", "execute_command":
		return true
	default:
		return false
	}
}

// commandArg extracts a non-empty command from a tool input.
func commandArg(input map[string]interface{}) (string, bool) {
	if input == nil {
		return "", false
	}
	command, ok := input["command"].(string)
	if !ok || strings.TrimSpace(command) == "" {
		return "", false
	}
	return command, true
}

// commandFromCall extracts a non-empty command from a pipeline call.
func commandFromCall(c *pipeline.Call) (string, bool) {
	if c == nil || !isCommandToolName(c.Name) {
		return "", false
	}
	command, ok := c.Args["command"].(string)
	if !ok || strings.TrimSpace(command) == "" {
		return "", false
	}
	return command, true
}

// normalizeCommandDecision lowercases/trims a decision so small spelling
// differences from host implementations do not turn into accidental denials.
func normalizeCommandDecision(d CommandDecision) CommandDecision {
	return CommandDecision(strings.ToLower(strings.TrimSpace(string(d))))
}

// commandPolicyReason keeps deny/ask messages non-empty.
func commandPolicyReason(reason string) string {
	if strings.TrimSpace(reason) == "" {
		return "denied by command policy"
	}
	return reason
}

// commandPolicyTool applies a CommandPolicy around a command tool. It is the
// gate used when the pipeline does not own approval (pipeline disabled or
// allow_all): the legacy approval wrapper stays inside this one, so allow/ask
// still pass through it and deny short-circuits before it. In pipeline
// approval mode the authorizer performs the same check instead, so the tool is
// not wrapped twice.
type commandPolicyTool struct {
	inner     types.Tool
	sessionID string
	policy    CommandPolicy
	// approvalGated reports whether the legacy ApprovalTool wraps this call
	// (i.e. needApproval[tool] is true and the pipeline does not own
	// approval). When false, an "ask" decision has no way to reach a user, so
	// the call fails closed instead of executing silently.
	approvalGated bool
}

// wrapCommandPolicyTool wraps only command tools; nil policy (or a non-command
// tool) returns inner unchanged.
func wrapCommandPolicyTool(inner types.Tool, sessionID string, policy CommandPolicy, approvalGated bool) types.Tool {
	if inner == nil || policy == nil || !isCommandToolName(inner.Name()) {
		return inner
	}
	return &commandPolicyTool{
		inner:         inner,
		sessionID:     sessionID,
		policy:        policy,
		approvalGated: approvalGated,
	}
}

func (t *commandPolicyTool) Name() string                   { return t.inner.Name() }
func (t *commandPolicyTool) Description() string            { return t.inner.Description() }
func (t *commandPolicyTool) Schema() map[string]interface{} { return t.inner.Schema() }
func (t *commandPolicyTool) Metadata() types.ToolMetadata   { return t.inner.Metadata() }

func (t *commandPolicyTool) Execute(ctx context.Context, input map[string]interface{}) (interface{}, error) {
	command, ok := commandArg(input)
	if !ok {
		// Malformed arguments are the tool's own error to report; do not let
		// the policy pretend to have judged a command it never saw.
		return t.inner.Execute(ctx, input)
	}
	decision, reason := t.policy.Check(ctx, t.sessionID, command)
	switch normalizeCommandDecision(decision) {
	case CommandAllow:
		// The legacy permission/approval wrappers still run.
		return t.inner.Execute(ctx, input)
	case CommandAsk:
		// "ask" is only meaningful when an approval gate exists. With the
		// legacy ApprovalTool wrapping this call, failing through to the
		// inner tool lets that wrapper prompt. Without it (a tool-level
		// allow rule and no approval wrapper), there is nobody to ask, so
		// fail closed rather than execute silently.
		if !t.approvalGated {
			return nil, fmt.Errorf("command requires approval (%s) but no approval gate is configured", commandPolicyReason(reason))
		}
		return t.inner.Execute(ctx, input)
	case CommandDeny:
		return nil, fmt.Errorf("command denied by policy: %s", commandPolicyReason(reason))
	default:
		return nil, fmt.Errorf("command policy returned unknown decision %q", decision)
	}
}
