package dino

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/xichan96/cortex/agent/approval"
	"github.com/xichan96/cortex/agent/pipeline"
	"github.com/xichan96/cortex/dino/tools"
)

type policyCheck struct {
	sessionID string
	command   string
}

// fakeCommandPolicy returns a fixed decision and records every check.
type fakeCommandPolicy struct {
	mu       sync.Mutex
	decision CommandDecision
	reason   string
	checks   []policyCheck
}

func (p *fakeCommandPolicy) Check(_ context.Context, sessionID, command string) (CommandDecision, string) {
	p.mu.Lock()
	p.checks = append(p.checks, policyCheck{sessionID: sessionID, command: command})
	p.mu.Unlock()
	return p.decision, p.reason
}

func (p *fakeCommandPolicy) Checks() []policyCheck {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]policyCheck, len(p.checks))
	copy(out, p.checks)
	return out
}

func newCommandPolicyFactory(t *testing.T, mutate func(*Config)) *dinoFactory {
	t.Helper()
	cfg := getTestConfig()
	if mutate != nil {
		mutate(cfg)
	}
	raw, err := NewDinoFactory(cfg)
	if err != nil {
		t.Fatalf("NewDinoFactory: %v", err)
	}
	df := raw.(*dinoFactory)
	t.Cleanup(func() {
		df.CloseAll()
		_ = df.Shutdown(context.Background())
	})
	return df
}

// TestCommandPolicyNilKeepsBehavior pins the nil contract: without a policy a
// command tool executes exactly as before and no check is made.
func TestCommandPolicyNilKeepsBehavior(t *testing.T) {
	df := newCommandPolicyFactory(t, nil)
	if df.commandPolicy != nil {
		t.Fatal("commandPolicy is non-nil without configuration")
	}
	inner := &countingPipeTool{name: "Bash"}
	wrapped := df.wrapSessionTool(inner, "sess-nil", &toolEventSenderAdapter{}, nil)

	out, err := wrapped.Execute(context.Background(), map[string]interface{}{"command": "rm -rf /"})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out != "executed" {
		t.Fatalf("result = %v, want executed", out)
	}
	if inner.CallCount() != 1 {
		t.Fatalf("tool calls = %d, want 1", inner.CallCount())
	}
}

// TestCommandPolicyDenyBlocksBeforeExecution covers the deny verdict on the
// non-approval path: the tool never runs and the reason reaches the model.
func TestCommandPolicyDenyBlocksBeforeExecution(t *testing.T) {
	policy := &fakeCommandPolicy{decision: CommandDeny, reason: "only read-only commands"}
	df := newCommandPolicyFactory(t, func(cfg *Config) { cfg.CommandPolicy = policy })

	inner := &countingPipeTool{name: "Bash"}
	wrapped := df.wrapSessionTool(inner, "sess-deny", &toolEventSenderAdapter{}, nil)

	out, err := wrapped.Execute(context.Background(), map[string]interface{}{"command": "rm -rf /"})
	if err != nil {
		t.Fatalf("Execute returned a hard error; nonFatal should feed it back: %v", err)
	}
	m, ok := out.(map[string]interface{})
	if !ok {
		t.Fatalf("result = %#v, want the non-fatal {ok:false} envelope", out)
	}
	if okVal, _ := m["ok"].(bool); okVal {
		t.Fatalf("result = %#v, want ok=false", m)
	}
	if msg, _ := m["error"].(string); !strings.Contains(msg, "only read-only commands") {
		t.Fatalf("error = %q, want the policy reason", msg)
	}
	if inner.CallCount() != 0 {
		t.Fatalf("denied command executed %d times, want 0", inner.CallCount())
	}
	if checks := policy.Checks(); len(checks) != 1 || checks[0].sessionID != "sess-deny" || checks[0].command != "rm -rf /" {
		t.Fatalf("policy checks = %+v, want one check for sess-deny / rm -rf /", checks)
	}
}

// TestCommandPolicyAllowExecutes covers the allow verdict: it accepts the
// command and leaves execution to the normal path.
func TestCommandPolicyAllowExecutes(t *testing.T) {
	policy := &fakeCommandPolicy{decision: CommandAllow}
	df := newCommandPolicyFactory(t, func(cfg *Config) { cfg.CommandPolicy = policy })

	inner := &countingPipeTool{name: "Bash"}
	wrapped := df.wrapSessionTool(inner, "sess-allow", &toolEventSenderAdapter{}, nil)

	out, err := wrapped.Execute(context.Background(), map[string]interface{}{"command": "ls"})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out != "executed" {
		t.Fatalf("result = %v, want executed", out)
	}
	if inner.CallCount() != 1 {
		t.Fatalf("tool calls = %d, want 1", inner.CallCount())
	}
}

// TestCommandPolicyAskDefersToLegacyApproval proves "ask" is not decided by the
// policy: the legacy approval wrapper still prompts exactly once and its answer
// decides execution.
func TestCommandPolicyAskDefersToLegacyApproval(t *testing.T) {
	policy := &fakeCommandPolicy{decision: CommandAsk, reason: "needs review"}
	df := newCommandPolicyFactory(t, func(cfg *Config) { cfg.CommandPolicy = policy })

	sender := &capturingApprovalSender{store: df.approvalStore, approve: true}
	df.approvalStore.SetSender(sender)

	inner := &countingPipeTool{name: "Bash"}
	wrapped := df.wrapSessionTool(inner, "sess-ask", &toolEventSenderAdapter{}, map[string]bool{"Bash": true})

	out, err := wrapped.Execute(context.Background(), map[string]interface{}{"command": "npm install"})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out != "executed" {
		t.Fatalf("result = %v, want executed after approval", out)
	}
	if inner.CallCount() != 1 {
		t.Fatalf("tool calls = %d, want 1", inner.CallCount())
	}
	if n, _, _, toolName, _ := sender.Snapshot(); n != 1 || toolName != "Bash" {
		t.Fatalf("approval requests = %d (tool %q), want exactly 1 for Bash", n, toolName)
	}
}

// TestCommandPolicyAskWithoutApprovalGateFailsClosed proves ask cannot fall
// through to execution when the legacy path has no approval wrapper (the tool
// rule is allow, so needApproval is false and no ApprovalTool is installed).
func TestCommandPolicyAskWithoutApprovalGateFailsClosed(t *testing.T) {
	policy := &fakeCommandPolicy{decision: CommandAsk, reason: "needs review"}
	df := newCommandPolicyFactory(t, func(cfg *Config) { cfg.CommandPolicy = policy })

	inner := &countingPipeTool{name: "Bash"}
	// needApproval is empty: no legacy ApprovalTool wraps the tool.
	wrapped := df.wrapSessionTool(inner, "sess-ask-ungated", &toolEventSenderAdapter{}, nil)

	out, err := wrapped.Execute(context.Background(), map[string]interface{}{"command": "npm install"})
	if err != nil {
		t.Fatalf("Execute returned a hard error; nonFatal should feed it back: %v", err)
	}
	m, ok := out.(map[string]interface{})
	if !ok {
		t.Fatalf("result = %#v, want the non-fatal {ok:false} envelope", out)
	}
	if okVal, _ := m["ok"].(bool); okVal {
		t.Fatalf("result = %#v, want ok=false for an unanswerable ask", m)
	}
	msg, _ := m["error"].(string)
	if !strings.Contains(msg, "no approval gate") || !strings.Contains(msg, "needs review") {
		t.Fatalf("error = %q, want a fail-closed message carrying the policy reason", msg)
	}
	if inner.CallCount() != 0 {
		t.Fatalf("unanswerable ask executed the command %d times, want 0", inner.CallCount())
	}
}

// TestCommandPolicyAskLegacyDenialDoesNotExecute proves the existing denial
// semantics survive: a rejected approval vetoes the call.
func TestCommandPolicyAskLegacyDenialDoesNotExecute(t *testing.T) {
	policy := &fakeCommandPolicy{decision: CommandAsk}
	df := newCommandPolicyFactory(t, func(cfg *Config) { cfg.CommandPolicy = policy })

	sender := &capturingApprovalSender{store: df.approvalStore, approve: false}
	df.approvalStore.SetSender(sender)

	inner := &countingPipeTool{name: "Bash"}
	wrapped := df.wrapSessionTool(inner, "sess-ask-deny", &toolEventSenderAdapter{}, map[string]bool{"Bash": true})

	_, err := wrapped.Execute(context.Background(), map[string]interface{}{"command": "npm install"})
	var rejected *tools.ApprovalRejectedError
	if !errors.As(err, &rejected) {
		t.Fatalf("error = %v (%T), want ApprovalRejectedError", err, err)
	}
	if inner.CallCount() != 0 {
		t.Fatalf("rejected command executed %d times, want 0", inner.CallCount())
	}
	if n, _, _, _, _ := sender.Snapshot(); n != 1 {
		t.Fatalf("approval requests = %d, want 1", n)
	}
}

// TestCommandPolicyDenySkipsApprovalPrompt proves deny short-circuits before
// the legacy approval wrapper, so the user is never asked about a command the
// policy already rejected.
func TestCommandPolicyDenySkipsApprovalPrompt(t *testing.T) {
	policy := &fakeCommandPolicy{decision: CommandDeny, reason: "blocked"}
	df := newCommandPolicyFactory(t, func(cfg *Config) { cfg.CommandPolicy = policy })

	sender := &capturingApprovalSender{store: df.approvalStore, approve: true}
	df.approvalStore.SetSender(sender)

	inner := &countingPipeTool{name: "Bash"}
	wrapped := df.wrapSessionTool(inner, "sess-deny-prompt", &toolEventSenderAdapter{}, map[string]bool{"Bash": true})

	if _, err := wrapped.Execute(context.Background(), map[string]interface{}{"command": "curl evil"}); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if n, _, _, _, _ := sender.Snapshot(); n != 0 {
		t.Fatalf("approval requests = %d, want 0 for a policy deny", n)
	}
	if inner.CallCount() != 0 {
		t.Fatalf("denied command executed %d times, want 0", inner.CallCount())
	}
}

// --- pipeline approval authorizer integration ---

// TestPermissionAuthorizerCommandPolicyDenyBlocks covers deny inside the single
// approval gate: no broker request, no execution.
func TestPermissionAuthorizerCommandPolicyDenyBlocks(t *testing.T) {
	broker := &recordingApprovalBroker{decision: approval.ActionAllow}
	auth := newPermissionAuthorizer(nil, nil, broker)
	auth.commandPolicy = &fakeCommandPolicy{decision: CommandDeny, reason: "no network"}
	p := pipeline.New(pipeline.Config{Authorizer: auth})

	tool := &countingPipeTool{name: "Bash"}
	res, err := p.ExecuteOne(context.Background(), &pipeline.Call{
		ID: "cp1", Name: "Bash", Tool: tool, SessionID: "sess-auth",
		Args: map[string]any{"command": "curl https://example.com"},
	})
	if err != nil {
		t.Fatalf("ExecuteOne: %v", err)
	}
	if !res.IsError || !strings.Contains(res.Text(), "no network") {
		t.Fatalf("result = %q (isError=%v), want the policy reason", res.Text(), res.IsError)
	}
	if tool.CallCount() != 0 {
		t.Fatalf("denied command executed %d times, want 0", tool.CallCount())
	}
	if broker.Calls() != 0 {
		t.Fatalf("broker calls = %d, want 0 for a policy deny", broker.Calls())
	}
}

// TestPermissionAuthorizerCommandPolicyAskRoutesToBroker covers ask: it reuses
// the existing approval broker (one request) instead of deciding itself.
func TestPermissionAuthorizerCommandPolicyAskRoutesToBroker(t *testing.T) {
	broker := &recordingApprovalBroker{decision: approval.ActionAllow}
	auth := newPermissionAuthorizer(nil, nil, broker)
	policy := &fakeCommandPolicy{decision: CommandAsk, reason: "review"}
	auth.commandPolicy = policy
	p := pipeline.New(pipeline.Config{Authorizer: auth})

	tool := &countingPipeTool{name: "Bash"}
	res, err := p.ExecuteOne(context.Background(), &pipeline.Call{
		ID: "cp2", Name: "Bash", Tool: tool, SessionID: "sess-auth",
		Args: map[string]any{"command": "npm install"},
	})
	if err != nil {
		t.Fatalf("ExecuteOne: %v", err)
	}
	if res.IsError {
		t.Fatalf("approved command returned an error: %s", res.Text())
	}
	if tool.CallCount() != 1 {
		t.Fatalf("tool calls = %d, want 1", tool.CallCount())
	}
	if broker.Calls() != 1 {
		t.Fatalf("broker calls = %d, want 1", broker.Calls())
	}
	if req := broker.LastRequest(); req.SessionID != "sess-auth" || req.ToolName != "Bash" {
		t.Fatalf("broker request = %+v, want session sess-auth tool Bash", req)
	}
	if checks := policy.Checks(); len(checks) != 1 || checks[0].command != "npm install" {
		t.Fatalf("policy checks = %+v, want npm install", checks)
	}
}

// TestPermissionAuthorizerCommandPolicyAllowDoesNotBypassAsk proves allow is
// not an override: a ruleset ask still goes to the broker.
func TestPermissionAuthorizerCommandPolicyAllowDoesNotBypassAsk(t *testing.T) {
	broker := &recordingApprovalBroker{decision: approval.ActionAllow}
	auth := newPermissionAuthorizer(nil, []string{"Bash"}, broker)
	auth.commandPolicy = &fakeCommandPolicy{decision: CommandAllow}
	p := pipeline.New(pipeline.Config{Authorizer: auth})

	tool := &countingPipeTool{name: "Bash"}
	res, err := p.ExecuteOne(context.Background(), &pipeline.Call{
		ID: "cp3", Name: "Bash", Tool: tool, Args: map[string]any{"command": "ls"},
	})
	if err != nil {
		t.Fatalf("ExecuteOne: %v", err)
	}
	if res.IsError {
		t.Fatalf("approved command returned an error: %s", res.Text())
	}
	if broker.Calls() != 1 {
		t.Fatalf("broker calls = %d, want the existing ask to still prompt", broker.Calls())
	}
	if tool.CallCount() != 1 {
		t.Fatalf("tool calls = %d, want 1", tool.CallCount())
	}
}

// TestPermissionAuthorizerCommandPolicyAskNotDowngradedBySkillGrant proves a
// tool-level skill pre-approval cannot silently satisfy a parameter-level ask.
func TestPermissionAuthorizerCommandPolicyAskNotDowngradedBySkillGrant(t *testing.T) {
	broker := &recordingApprovalBroker{decision: approval.ActionAllow}
	auth := newPermissionAuthorizer(nil, nil, broker) // tool rule: allow
	auth.commandPolicy = &fakeCommandPolicy{decision: CommandAsk, reason: "review"}
	auth.grants = newSkillGrantStore()
	auth.grants.Grant("sess-grant", []string{"Bash"})
	p := pipeline.New(pipeline.Config{Authorizer: auth})

	tool := &countingPipeTool{name: "Bash"}
	res, err := p.ExecuteOne(context.Background(), &pipeline.Call{
		ID: "cp7", Name: "Bash", Tool: tool, SessionID: "sess-grant",
		Args: map[string]any{"command": "npm install"},
	})
	if err != nil {
		t.Fatalf("ExecuteOne: %v", err)
	}
	if res.IsError {
		t.Fatalf("approved command returned an error: %s", res.Text())
	}
	if broker.Calls() != 1 {
		t.Fatalf("broker calls = %d, want 1: a skill grant must not cover a policy ask", broker.Calls())
	}
	if tool.CallCount() != 1 {
		t.Fatalf("tool calls = %d, want 1", tool.CallCount())
	}
}

// TestPermissionAuthorizerSkillGrantStillCoversToolAsk pins the contrast: a
// grant may pre-approve a tool-name ask when the command policy did not ask.
func TestPermissionAuthorizerSkillGrantStillCoversToolAsk(t *testing.T) {
	broker := &recordingApprovalBroker{decision: approval.ActionDeny}
	auth := newPermissionAuthorizer(nil, []string{"Bash"}, broker) // tool rule: ask
	auth.commandPolicy = &fakeCommandPolicy{decision: CommandAllow}
	auth.grants = newSkillGrantStore()
	auth.grants.Grant("sess-grant", []string{"Bash"})
	p := pipeline.New(pipeline.Config{Authorizer: auth})

	tool := &countingPipeTool{name: "Bash"}
	res, err := p.ExecuteOne(context.Background(), &pipeline.Call{
		ID: "cp8", Name: "Bash", Tool: tool, SessionID: "sess-grant",
		Args: map[string]any{"command": "ls"},
	})
	if err != nil {
		t.Fatalf("ExecuteOne: %v", err)
	}
	if res.IsError {
		t.Fatalf("grant-covered call returned an error: %s", res.Text())
	}
	if broker.Calls() != 0 {
		t.Fatalf("broker calls = %d, want 0: the grant covers the tool-name ask", broker.Calls())
	}
	if tool.CallCount() != 1 {
		t.Fatalf("tool calls = %d, want 1", tool.CallCount())
	}
}

// TestPermissionAuthorizerPermissionDenyWinsOverCommandPolicyAllow proves the
// tool-name ruleset is not relaxable by a command policy.
func TestPermissionAuthorizerPermissionDenyWinsOverCommandPolicyAllow(t *testing.T) {
	broker := &recordingApprovalBroker{decision: approval.ActionAllow}
	auth := newPermissionAuthorizer([]string{"Bash"}, nil, broker)
	auth.commandPolicy = &fakeCommandPolicy{decision: CommandAllow}
	p := pipeline.New(pipeline.Config{Authorizer: auth})

	tool := &countingPipeTool{name: "Bash"}
	res, err := p.ExecuteOne(context.Background(), &pipeline.Call{
		ID: "cp4", Name: "Bash", Tool: tool, Args: map[string]any{"command": "ls"},
	})
	if err != nil {
		t.Fatalf("ExecuteOne: %v", err)
	}
	if !res.IsError || !strings.Contains(res.Text(), "denied by permission: Bash") {
		t.Fatalf("result = %q, want denied by permission: Bash", res.Text())
	}
	if tool.CallCount() != 0 || broker.Calls() != 0 {
		t.Fatalf("tool calls = %d broker calls = %d, want 0/0", tool.CallCount(), broker.Calls())
	}
}

// TestPermissionAuthorizerUnknownCommandPolicyDecisionFailsClosed covers a
// non-nil policy returning a value outside allow/ask/deny.
func TestPermissionAuthorizerUnknownCommandPolicyDecisionFailsClosed(t *testing.T) {
	broker := &recordingApprovalBroker{decision: approval.ActionAllow}
	auth := newPermissionAuthorizer(nil, nil, broker)
	auth.commandPolicy = &fakeCommandPolicy{decision: CommandDecision("maybe")}
	p := pipeline.New(pipeline.Config{Authorizer: auth})

	tool := &countingPipeTool{name: "Bash"}
	res, err := p.ExecuteOne(context.Background(), &pipeline.Call{
		ID: "cp5", Name: "Bash", Tool: tool, Args: map[string]any{"command": "ls"},
	})
	if err != nil {
		t.Fatalf("ExecuteOne: %v", err)
	}
	if !res.IsError || !strings.Contains(res.Text(), "unknown decision") {
		t.Fatalf("result = %q, want an unknown-decision block", res.Text())
	}
	if tool.CallCount() != 0 || broker.Calls() != 0 {
		t.Fatalf("tool calls = %d broker calls = %d, want 0/0", tool.CallCount(), broker.Calls())
	}
}

// TestPermissionAuthorizerNilCommandPolicyUnchanged pins behavior without a
// policy: the existing ruleset decides and the broker is untouched.
func TestPermissionAuthorizerNilCommandPolicyUnchanged(t *testing.T) {
	broker := &recordingApprovalBroker{decision: approval.ActionDeny}
	auth := newPermissionAuthorizer(nil, nil, broker)
	p := pipeline.New(pipeline.Config{Authorizer: auth})

	tool := &countingPipeTool{name: "Bash"}
	res, err := p.ExecuteOne(context.Background(), &pipeline.Call{
		ID: "cp6", Name: "Bash", Tool: tool, Args: map[string]any{"command": "ls"},
	})
	if err != nil {
		t.Fatalf("ExecuteOne: %v", err)
	}
	if res.IsError {
		t.Fatalf("allowed command returned an error: %s", res.Text())
	}
	if tool.CallCount() != 1 || broker.Calls() != 0 {
		t.Fatalf("tool calls = %d broker calls = %d, want 1/0", tool.CallCount(), broker.Calls())
	}
}

// --- configuration wiring ---

// TestCommandPolicyFromConfig verifies Config.CommandPolicy reaches both the
// wrapper path and the pipeline approval authorizer.
func TestCommandPolicyFromConfig(t *testing.T) {
	policy := &fakeCommandPolicy{decision: CommandAllow}
	cfg := getTestConfig()
	cfg.CommandPolicy = policy
	cfg.ToolPipeline.Enabled = true
	cfg.ToolPipeline.Authorizer = ToolPipelineAuthorizerApproval

	raw, err := NewDinoFactory(cfg)
	if err != nil {
		t.Fatalf("NewDinoFactory: %v", err)
	}
	df := raw.(*dinoFactory)
	t.Cleanup(func() {
		df.CloseAll()
		_ = df.Shutdown(context.Background())
	})

	if df.commandPolicy != policy {
		t.Fatal("factory commandPolicy not set from Config")
	}
	if df.approvalAuthorizer == nil || df.approvalAuthorizer.commandPolicy != policy {
		t.Fatal("pipeline approval authorizer does not see Config.CommandPolicy")
	}
}

// TestCommandPolicyFromFactoryOption verifies WithCommandPolicy installs and
// overrides Config.CommandPolicy, including on the already-built authorizer.
func TestCommandPolicyFromFactoryOption(t *testing.T) {
	fromConfig := &fakeCommandPolicy{decision: CommandDeny}
	fromOption := &fakeCommandPolicy{decision: CommandAllow}

	cfg := getTestConfig()
	cfg.CommandPolicy = fromConfig
	cfg.ToolPipeline.Enabled = true
	cfg.ToolPipeline.Authorizer = ToolPipelineAuthorizerApproval

	raw, err := NewDinoFactory(cfg, WithCommandPolicy(fromOption))
	if err != nil {
		t.Fatalf("NewDinoFactory: %v", err)
	}
	df := raw.(*dinoFactory)
	t.Cleanup(func() {
		df.CloseAll()
		_ = df.Shutdown(context.Background())
	})

	if df.commandPolicy != fromOption {
		t.Fatal("WithCommandPolicy did not override the factory policy")
	}
	if df.approvalAuthorizer == nil || df.approvalAuthorizer.commandPolicy != fromOption {
		t.Fatal("WithCommandPolicy did not update the pipeline approval authorizer")
	}
}

// TestCommandPolicyOnlyWrapsCommandTools makes sure the policy is not applied
// to unrelated tools.
func TestCommandPolicyOnlyWrapsCommandTools(t *testing.T) {
	policy := &fakeCommandPolicy{decision: CommandDeny}
	df := newCommandPolicyFactory(t, func(cfg *Config) { cfg.CommandPolicy = policy })

	inner := &countingPipeTool{name: "Read"}
	wrapped := df.wrapSessionTool(inner, "sess-read", &toolEventSenderAdapter{}, nil)
	out, err := wrapped.Execute(context.Background(), map[string]interface{}{"command": "rm -rf /"})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out != "executed" {
		t.Fatalf("result = %v, want executed for a non-command tool", out)
	}
	if len(policy.Checks()) != 0 {
		t.Fatalf("policy checked a non-command tool: %+v", policy.Checks())
	}
	if inner.CallCount() != 1 {
		t.Fatalf("tool calls = %d, want 1", inner.CallCount())
	}
}
