package dino

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/xichan96/cortex/agent/approval"
	"github.com/xichan96/cortex/agent/pipeline"
	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/dino/permission"
	"github.com/xichan96/cortex/dino/session"
)

// registerSessionPolicyLLM registers the tool-calling provider per test: some
// tests in this package call ClearLLMProviders, which would drop an init-time
// registration before the tests here run.
func registerSessionPolicyLLM() {
	RegisterLLMProvider("session-policy-toolcall", func(cfg *Config) (types.LLMProvider, error) {
		return &policyToolCallLLM{}, nil
	})
}

// policyToolCallLLM asks for policy_probe once per turn, then finishes once it
// sees the tool result. It lets tests drive the real engine tool path without a
// network provider.
type policyToolCallLLM struct{}

func (p *policyToolCallLLM) reply(messages []types.Message) types.Message {
	usage := types.Usage{PromptTokens: 1, CompletionTokens: 1, TotalTokens: 2}
	for _, m := range messages {
		if m.Role == "tool" {
			return types.Message{Content: "done", Usage: usage}
		}
	}
	return types.Message{
		Content: "calling policy_probe",
		Usage:   usage,
		ToolCalls: []types.ToolCall{{
			ID:   "call_policy_probe",
			Type: "function",
			Function: types.ToolFunction{
				Name:      "policy_probe",
				Arguments: map[string]interface{}{},
			},
		}},
	}
}

func (p *policyToolCallLLM) Chat(_ context.Context, messages []types.Message) (types.Message, error) {
	return p.reply(messages), nil
}

func (p *policyToolCallLLM) ChatStream(_ context.Context, messages []types.Message) (<-chan types.StreamMessage, error) {
	ch := make(chan types.StreamMessage, 1)
	msg := p.reply(messages)
	ch <- types.StreamMessage{Type: "end", Content: msg.Content, ToolCalls: msg.ToolCalls, Usage: &msg.Usage}
	close(ch)
	return ch, nil
}

func (p *policyToolCallLLM) ChatWithTools(_ context.Context, messages []types.Message, _ []types.Tool) (types.Message, error) {
	return p.reply(messages), nil
}

func (p *policyToolCallLLM) ChatWithToolsStream(_ context.Context, messages []types.Message, _ []types.Tool) (<-chan types.StreamMessage, error) {
	ch := make(chan types.StreamMessage, 1)
	msg := p.reply(messages)
	ch <- types.StreamMessage{Type: "end", Content: msg.Content, ToolCalls: msg.ToolCalls, Usage: &msg.Usage}
	close(ch)
	return ch, nil
}

func (p *policyToolCallLLM) GetModelName() string { return "session-policy-toolcall" }

func (p *policyToolCallLLM) GetModelMetadata() types.ModelMetadata {
	return types.ModelMetadata{Name: "session-policy-toolcall", MaxTokens: 4096}
}

// newSessionPolicyFactory builds a factory whose LLM performs a single
// policy_probe tool call, so tests can observe whether the tool was exposed.
func newSessionPolicyFactory(t *testing.T, mutate func(*Config), opts ...FactoryOption) *dinoFactory {
	t.Helper()
	registerSessionPolicyLLM()
	cfg := getTestConfig()
	cfg.Provider.Type = "session-policy-toolcall"
	cfg.MaxIterations = 3
	if mutate != nil {
		mutate(cfg)
	}
	raw, err := NewDinoFactory(cfg, opts...)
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

// runPolicyTurn drives the session's engine with the tool-calling provider.
func runPolicyTurn(t *testing.T, sess *session.Session, who string) {
	t.Helper()
	if _, err := sess.GetAgent().Execute(context.Background(), types.NewAgentInput("go "+who), nil); err != nil {
		t.Fatalf("Execute(%s): %v", who, err)
	}
}

func TestSessionToolPolicyTwoSessionsSplitVisibilityAndExecution(t *testing.T) {
	var mu sync.Mutex
	injected := map[string]*countingPipeTool{}

	provider := func(sessionID string) *SessionToolPolicy {
		switch sessionID {
		case "sess-allow":
			// Whitelist the probe; this must override Config.Tools.Denied.
			return &SessionToolPolicy{Allowed: []string{"policy_probe"}}
		case "sess-deny":
			return &SessionToolPolicy{Denied: []string{"policy_probe"}}
		default:
			return nil
		}
	}
	sessionTools := func(sessionID string) []types.Tool {
		tool := &countingPipeTool{name: "policy_probe"}
		mu.Lock()
		injected[sessionID] = tool
		mu.Unlock()
		return []types.Tool{tool}
	}

	df := newSessionPolicyFactory(t,
		func(cfg *Config) {
			// A session policy replaces Config.Tools rather than intersecting it:
			// sess-allow must still see the probe even though the factory denies it.
			cfg.Tools.Denied = []string{"policy_probe"}
		},
		WithSessionTools(sessionTools),
		WithSessionToolPolicy(provider),
	)

	allowSess, err := df.CreateSession(context.Background(), "sess-allow")
	if err != nil {
		t.Fatalf("CreateSession(allow): %v", err)
	}
	denySess, err := df.CreateSession(context.Background(), "sess-deny")
	if err != nil {
		t.Fatalf("CreateSession(deny): %v", err)
	}

	runPolicyTurn(t, allowSess, "allow")
	runPolicyTurn(t, denySess, "deny")

	mu.Lock()
	allowTool, denyTool := injected["sess-allow"], injected["sess-deny"]
	mu.Unlock()
	if allowTool == nil || denyTool == nil {
		t.Fatal("session tools provider was not called for both sessions")
	}
	if allowTool.CallCount() != 1 {
		t.Fatalf("allowed session probe calls = %d, want 1", allowTool.CallCount())
	}
	if denyTool.CallCount() != 0 {
		t.Fatalf("denied session probe calls = %d, want 0", denyTool.CallCount())
	}
}

func TestSessionToolPolicyProviderRunsOutsideFactoryLock(t *testing.T) {
	var df *dinoFactory
	provider := func(string) *SessionToolPolicy {
		if df == nil {
			t.Fatal("factory not assigned before provider call")
		}
		// A write lock would be held for the whole of CreateSession if the
		// provider were invoked under f.mu. TryLock only succeeds when the
		// provider runs lock-free.
		if !df.mu.TryLock() {
			t.Error("SessionToolPolicyProvider was called while the factory lock was held")
			return nil
		}
		df.mu.Unlock()
		return nil
	}
	df = newSessionPolicyFactory(t, nil, WithSessionToolPolicy(provider))
	if _, err := df.CreateSession(context.Background(), "sess-lock"); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
}

// TestSessionToolPolicyNilMatchesConfig pins the backward-compatible contract:
// no provider, or a provider returning nil, keeps Config.Tools behavior.
func TestSessionToolPolicyNilMatchesConfig(t *testing.T) {
	run := func(t *testing.T, opts ...FactoryOption) *countingPipeTool {
		t.Helper()
		var probe *countingPipeTool
		df := newSessionPolicyFactory(t,
			func(cfg *Config) { cfg.Tools.Denied = []string{"policy_probe"} },
			append(opts, WithSessionTools(func(string) []types.Tool {
				probe = &countingPipeTool{name: "policy_probe"}
				return []types.Tool{probe}
			}))...,
		)
		sess, err := df.CreateSession(context.Background(), "sess-nil")
		if err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		runPolicyTurn(t, sess, "nil")
		return probe
	}

	t.Run("no provider", func(t *testing.T) {
		if got := run(t).CallCount(); got != 0 {
			t.Fatalf("Config.Tools.Denied probe calls = %d, want 0", got)
		}
	})
	t.Run("provider returns nil", func(t *testing.T) {
		provider := func(string) *SessionToolPolicy { return nil }
		if got := run(t, WithSessionToolPolicy(provider)).CallCount(); got != 0 {
			t.Fatalf("nil policy must fall back to Config.Tools.Denied, calls = %d", got)
		}
	})
}

// TestSessionToolPolicyApprovalPerSession verifies the pipeline approval
// authorizer resolves its evaluator by Call.SessionID: ApprovalRequired asks
// only for its own session, Denied wins over Allowed, and a nil policy falls
// back to Config.Tools.
func TestSessionToolPolicyApprovalPerSession(t *testing.T) {
	provider := func(sessionID string) *SessionToolPolicy {
		switch sessionID {
		case "sess-ask":
			return &SessionToolPolicy{ApprovalRequired: []string{"Bash"}}
		case "sess-allow":
			return &SessionToolPolicy{Allowed: []string{"Bash"}}
		case "sess-deny-wins":
			return &SessionToolPolicy{Allowed: []string{"Bash"}, Denied: []string{"Bash"}}
		default:
			return nil
		}
	}
	df := newSessionPolicyFactory(t,
		func(cfg *Config) {
			cfg.Tools.Denied = []string{"Bash"} // fallback for unknown sessions
			cfg.ToolPipeline.Enabled = true
			cfg.ToolPipeline.Authorizer = ToolPipelineAuthorizerApproval
		},
		WithSessionToolPolicy(provider),
	)
	if df.approvalAuthorizer == nil {
		t.Fatal("approval authorizer not installed")
	}
	df.approvalAuthorizer.broker = &recordingApprovalBroker{decision: approval.ActionAllow}
	broker := df.approvalAuthorizer.broker.(*recordingApprovalBroker)
	p := df.GetToolPipeline()

	exec := func(sessionID string) (*countingPipeTool, *pipeline.Result, error) {
		tool := &countingPipeTool{name: "Bash"}
		res, err := p.ExecuteOne(context.Background(), &pipeline.Call{
			ID: "call-" + sessionID, Name: "Bash", Tool: tool, SessionID: sessionID,
		})
		return tool, res, err
	}

	// ApprovalRequired: ask -> broker allow -> executes.
	tool, res, err := exec("sess-ask")
	if err != nil || tool.CallCount() != 1 || res.IsError {
		t.Fatalf("ask session: calls=%d isError=%v err=%v", tool.CallCount(), res.IsError, err)
	}
	if broker.Calls() != 1 {
		t.Fatalf("ask session broker calls = %d, want 1", broker.Calls())
	}

	// Allowed: no prompt, executes.
	tool, res, err = exec("sess-allow")
	if err != nil || tool.CallCount() != 1 || res.IsError {
		t.Fatalf("allow session: calls=%d isError=%v err=%v", tool.CallCount(), res.IsError, err)
	}
	if broker.Calls() != 1 {
		t.Fatalf("allow session must not prompt, broker calls = %d", broker.Calls())
	}

	// Denied wins over Allowed for the same tool.
	tool, res, err = exec("sess-deny-wins")
	if err != nil || tool.CallCount() != 0 || !res.IsError {
		t.Fatalf("deny-wins session: calls=%d isError=%v err=%v", tool.CallCount(), res.IsError, err)
	}
	if !strings.Contains(res.Text(), "denied by permission: Bash") {
		t.Fatalf("deny-wins result = %q, want denied by permission", res.Text())
	}
	if broker.Calls() != 1 {
		t.Fatalf("deny must not prompt, broker calls = %d", broker.Calls())
	}

	// Unknown session + nil policy: Config.Tools.Denied applies.
	tool, res, err = exec("sess-fallback")
	if err != nil || tool.CallCount() != 0 || !res.IsError {
		t.Fatalf("fallback deny session: calls=%d isError=%v err=%v", tool.CallCount(), res.IsError, err)
	}

	// Unknown session + nil policy: a Config-allowed tool still executes. This
	// distinguishes "fall back to Config" from "deny everything".
	readTool := &countingPipeTool{name: "Read"}
	readRes, err := p.ExecuteOne(context.Background(), &pipeline.Call{
		ID: "call-fallback-allow", Name: "Read", Tool: readTool, SessionID: "sess-fallback-allow",
	})
	if err != nil || readTool.CallCount() != 1 || readRes.IsError {
		t.Fatalf("fallback allow session: calls=%d isError=%v err=%v", readTool.CallCount(), readRes.IsError, err)
	}

	// The evaluator is cached per session: one provider call each, not one per
	// tool call.
	tool, _, _ = exec("sess-allow")
	if tool.CallCount() != 1 {
		t.Fatalf("cached allow session calls = %d, want 1", tool.CallCount())
	}
}

func TestSessionToolPolicyGatesDeferredTools(t *testing.T) {
	provider := func(sessionID string) *SessionToolPolicy {
		if sessionID == "sess-deferred-deny" {
			return &SessionToolPolicy{Denied: []string{"secret_deferred"}}
		}
		// Non-nil empty policy: no tool-name restriction, same as an empty
		// Config.Tools (Allowed empty = unrestricted).
		return &SessionToolPolicy{}
	}
	df := newSessionPolicyFactory(t, func(cfg *Config) {
		cfg.Tools.ToolSearchEnabled = true
	}, WithSessionToolPolicy(provider))

	if err := df.tools.Register(&deferredMockTool{name: "secret_deferred"}); err != nil {
		t.Fatalf("register deferred tool: %v", err)
	}
	for _, sid := range []string{"sess-deferred-deny", "sess-deferred-allow"} {
		if _, err := df.CreateSession(context.Background(), sid); err != nil {
			t.Fatalf("CreateSession(%s): %v", sid, err)
		}
	}

	df.discoverMu.Lock()
	_, denied := df.sessionDeferredTools["sess-deferred-deny"]["secret_deferred"]
	_, allowed := df.sessionDeferredTools["sess-deferred-allow"]["secret_deferred"]
	df.discoverMu.Unlock()

	if denied {
		t.Fatal("denied session must not pre-wrap the Deferred tool")
	}
	if !allowed {
		t.Fatal("allowed session must pre-wrap the Deferred tool")
	}
}

func TestSessionToolPolicyRulesetSemantics(t *testing.T) {
	tests := []struct {
		name   string
		policy *SessionToolPolicy
		tool   string
		want   permission.Action
	}{
		{"empty is unrestricted", &SessionToolPolicy{}, "Bash", permission.ActionAllow},
		{"empty allows any tool", &SessionToolPolicy{}, "question", permission.ActionAllow},
		{"denied", &SessionToolPolicy{Denied: []string{"Bash"}}, "Bash", permission.ActionDeny},
		{"approval required", &SessionToolPolicy{ApprovalRequired: []string{"Bash"}}, "Bash", permission.ActionAsk},
		{"allowed whitelists", &SessionToolPolicy{Allowed: []string{"Bash"}}, "Read", permission.ActionDeny},
		{"allow listed", &SessionToolPolicy{Allowed: []string{"Bash"}}, "Bash", permission.ActionAllow},
		{"deny wins over allow", &SessionToolPolicy{Allowed: []string{"Bash"}, Denied: []string{"Bash"}}, "Bash", permission.ActionDeny},
		{"ask wins over allow", &SessionToolPolicy{Allowed: []string{"Bash"}, ApprovalRequired: []string{"Bash"}}, "Bash", permission.ActionAsk},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := permission.NewEvaluator(tt.policy.ruleset()).Evaluate(tt.tool, nil)
			if got != tt.want {
				t.Fatalf("Evaluate(%q) = %q, want %q", tt.tool, got, tt.want)
			}
		})
	}
}

// TestSessionToolPolicyForgetSessionCache keeps close/reopen behavior honest:
// a reused session id must resolve the provider again instead of inheriting a
// stale evaluator.
func TestSessionToolPolicyForgetSessionCache(t *testing.T) {
	var mu sync.Mutex
	version := 0
	provider := func(string) *SessionToolPolicy {
		mu.Lock()
		defer mu.Unlock()
		if version == 0 {
			return &SessionToolPolicy{Denied: []string{"Bash"}}
		}
		return &SessionToolPolicy{Allowed: []string{"Bash"}}
	}
	df := newSessionPolicyFactory(t, func(cfg *Config) {
		cfg.ToolPipeline.Enabled = true
		cfg.ToolPipeline.Authorizer = ToolPipelineAuthorizerApproval
	}, WithSessionToolPolicy(provider))
	auth := df.approvalAuthorizer
	if auth == nil {
		t.Fatal("approval authorizer not installed")
	}

	if got := auth.evaluatorFor("sess-reuse").Evaluate("Bash", nil); got != permission.ActionDeny {
		t.Fatalf("initial evaluator = %q, want deny", got)
	}
	mu.Lock()
	version = 1
	mu.Unlock()
	auth.forgetSessionToolPolicy("sess-reuse")
	if got := auth.evaluatorFor("sess-reuse").Evaluate("Bash", nil); got != permission.ActionAllow {
		t.Fatalf("after forget evaluator = %q, want allow", got)
	}
}
