package factory

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/xichan96/cortex/agent/approval"
	"github.com/xichan96/cortex/agent/pipeline"
	agentskills "github.com/xichan96/cortex/agent/skills"
	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/session"
	"github.com/xichan96/cortex/session/factory/internal/homecfg"
	"github.com/xichan96/cortex/session/permission"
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
func newSessionPolicyFactory(t *testing.T, mutate func(*Config), opts ...Option) *sessionFactory {
	t.Helper()
	registerSessionPolicyLLM()
	cfg := getTestConfig()
	cfg.Provider.Type = "session-policy-toolcall"
	cfg.MaxIterations = 3
	if mutate != nil {
		mutate(cfg)
	}
	raw, err := New(cfg, opts...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	df := raw.(*sessionFactory)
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
	var df *sessionFactory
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
	run := func(t *testing.T, opts ...Option) *countingPipeTool {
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
		{"allowed whitelists edit", &SessionToolPolicy{Allowed: []string{"Bash"}}, "Edit", permission.ActionDeny},
		{"empty keeps session edit default", &SessionToolPolicy{}, "Edit", permission.ActionAllow},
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

// newSessionFeatureFactory builds a factory for the B2a options and tears it
// down together with any sessions it created.
func newSessionFeatureFactory(t *testing.T, cfg *Config, opts ...Option) *sessionFactory {
	t.Helper()
	raw, err := New(cfg, opts...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	df := raw.(*sessionFactory)
	t.Cleanup(func() {
		df.CloseAll()
		_ = df.Shutdown(context.Background())
	})
	return df
}

func executeSkillToolWithContext(t *testing.T, tool types.Tool, ctx context.Context, input map[string]interface{}) (string, error) {
	t.Helper()
	out, err := tool.Execute(ctx, input)
	if err != nil {
		return "", err
	}
	s, ok := out.(string)
	if !ok {
		t.Fatalf("skill tool returned %T, want string", out)
	}
	return s, nil
}

// TestSessionSystemPromptTwoSessions pins the replacement/fallback contract:
// a session with ok=true replaces the base prompt, an uncovered session keeps
// the factory base, an empty override still replaces it, and ExtraSystemPrompt
// keeps appending in every case.
func TestSessionSystemPromptTwoSessions(t *testing.T) {
	cfg := getTestConfig()
	cfg.SystemPrompt = "FACTORY-BASE"

	provider := func(sessionID string) (string, bool) {
		switch sessionID {
		case "sess-user":
			return "USER-BASE", true
		case "sess-task":
			return "TASK-BASE", true
		case "sess-empty":
			// ok=true with an empty string is a real replacement, not a fallback.
			return "", true
		default:
			return "", false
		}
	}
	df := newSessionFeatureFactory(t, cfg, WithSessionSystemPrompt(provider))

	cases := []struct {
		sid     string
		extra   string
		want    []string
		notWant []string
	}{
		{
			sid:     "sess-user",
			extra:   "SESSION-EXTRA",
			want:    []string{"USER-BASE", "SESSION-EXTRA"},
			notWant: []string{"FACTORY-BASE", "TASK-BASE"},
		},
		{
			sid:     "sess-task",
			want:    []string{"TASK-BASE"},
			notWant: []string{"FACTORY-BASE", "USER-BASE"},
		},
		{
			// No entry: the factory-wide base is the fallback.
			sid:     "sess-plain",
			extra:   "PLAIN-EXTRA",
			want:    []string{"FACTORY-BASE", "PLAIN-EXTRA"},
			notWant: []string{"USER-BASE", "TASK-BASE"},
		},
		{
			sid:     "sess-empty",
			want:    nil,
			notWant: []string{"FACTORY-BASE", "USER-BASE"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.sid, func(t *testing.T) {
			var opts []session.Option
			if tc.extra != "" {
				opts = append(opts, session.WithExtraSystemPrompt(tc.extra))
			}
			sess, err := df.CreateSession(context.Background(), tc.sid, opts...)
			if err != nil {
				t.Fatalf("CreateSession: %v", err)
			}
			got := sess.GetAgent().SystemMessage()
			for _, want := range tc.want {
				if !strings.Contains(got, want) {
					t.Errorf("system prompt missing %q:\n%s", want, got)
				}
			}
			for _, notWant := range tc.notWant {
				if strings.Contains(got, notWant) {
					t.Errorf("system prompt must not contain %q:\n%s", notWant, got)
				}
			}
		})
	}
}

// TestSessionSystemPromptProviderRunsOutsideFactoryLock mirrors the tool-policy
// guarantee: the host provider may re-enter the factory, so CreateSession must
// resolve it before taking f.mu.
func TestSessionSystemPromptProviderRunsOutsideFactoryLock(t *testing.T) {
	var df *sessionFactory
	provider := func(string) (string, bool) {
		if df == nil {
			t.Fatal("factory not assigned before provider call")
		}
		if !df.mu.TryLock() {
			t.Error("SessionSystemPromptProvider was called while the factory lock was held")
			return "", false
		}
		df.mu.Unlock()
		return "", false
	}
	df = newSessionFeatureFactory(t, getTestConfig(), WithSessionSystemPrompt(provider))
	if _, err := df.CreateSession(context.Background(), "sess-lock"); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
}

// TestComposeSystemPromptWithBaseOverride pins the composition order with an
// override: APPEND_SYSTEM.md, context files and the session extra still apply,
// while both the config base and the home SYSTEM.md base are replaced.
func TestComposeSystemPromptWithBaseOverride(t *testing.T) {
	root, cwd := t.TempDir(), t.TempDir()
	writeFactoryTestFile(t, filepath.Join(root, "SYSTEM.md"), "HOME-BASE")
	writeFactoryTestFile(t, filepath.Join(root, "APPEND_SYSTEM.md"), "APPEND-PART")
	writeFactoryTestFile(t, filepath.Join(cwd, "AGENTS.md"), "CONTEXT-PART")
	env, err := homecfg.Load(HomeConfig{Enabled: true, Root: root, CWD: cwd, ProjectTrust: "never"})
	if err != nil {
		t.Fatalf("homecfg.Load: %v", err)
	}
	f := &sessionFactory{
		config: &Config{SystemPrompt: "CONFIG-BASE"},
		home:   env,
	}

	override := f.composeSystemPromptWithBase("EXTRA-PART", "SESSION-BASE", true)
	for _, want := range []string{"SESSION-BASE", "APPEND-PART", "CONTEXT-PART", "EXTRA-PART"} {
		if !strings.Contains(override, want) {
			t.Errorf("override composition missing %q:\n%s", want, override)
		}
	}
	for _, notWant := range []string{"CONFIG-BASE", "HOME-BASE"} {
		if strings.Contains(override, notWant) {
			t.Errorf("override must replace %q:\n%s", notWant, override)
		}
	}

	// hasBase=false is the original path: the home SYSTEM.md still wins over
	// Config.SystemPrompt.
	fallback := f.composeSystemPromptWithBase("EXTRA-PART", "IGNORED-BASE", false)
	if !strings.Contains(fallback, "HOME-BASE") || strings.Contains(fallback, "IGNORED-BASE") {
		t.Errorf("fallback composition should keep HOME-BASE and ignore the override:\n%s", fallback)
	}
}

// TestSessionSkillFilterPerSession pins the filtering contract: two sessions
// see different catalogs, the skill tool treats a hidden skill exactly like an
// unknown one, the layer never re-adds an entry removed by Config.Skills.Filter,
// and a missing session id keeps the unfiltered behavior.
func TestSessionSkillFilterPerSession(t *testing.T) {
	root := t.TempDir()
	writeLazySkill(t, root, "alpha", "alpha", "Alpha skill.", "", "ALPHA-BODY")
	writeLazySkill(t, root, "beta", "beta", "Beta skill.", "", "BETA-BODY")
	writeLazySkill(t, root, "globalhidden", "globalhidden", "Factory-hidden skill.", "", "GH-BODY")

	cfg := getTestConfig()
	cfg.Skills = SkillsConfig{
		Paths:    []string{root},
		AutoLoad: true,
		// The factory-level filter removes the entry before it reaches any
		// session; the session filter must not be able to bring it back.
		Filter: func(entry *agentskills.Entry) bool { return entry.Name != "globalhidden" },
	}
	filter := func(sessionID string, entry *agentskills.Entry) bool {
		switch sessionID {
		case "sess-alpha":
			return entry.Name == "alpha" || entry.Name == "gamma"
		case "sess-beta":
			return entry.Name == "beta"
		default:
			return true
		}
	}
	df := newSessionFeatureFactory(t, cfg, WithSessionSkillFilter(filter))
	ctx := context.Background()

	alphaSess, err := df.CreateSession(ctx, "sess-alpha")
	if err != nil {
		t.Fatalf("CreateSession(alpha): %v", err)
	}
	betaSess, err := df.CreateSession(ctx, "sess-beta")
	if err != nil {
		t.Fatalf("CreateSession(beta): %v", err)
	}
	allSess, err := df.CreateSession(ctx, "sess-all")
	if err != nil {
		t.Fatalf("CreateSession(all): %v", err)
	}

	assertPrompt := func(name, got string, want, notWant []string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(got, "<name>"+w+"</name>") {
				t.Errorf("%s catalog missing %q:\n%s", name, w, got)
			}
		}
		for _, w := range notWant {
			if strings.Contains(got, "<name>"+w+"</name>") {
				t.Errorf("%s catalog must not contain %q:\n%s", name, w, got)
			}
		}
	}
	assertPrompt("sess-alpha", alphaSess.GetAgent().SystemMessage(), []string{"alpha"}, []string{"beta", "globalhidden"})
	assertPrompt("sess-beta", betaSess.GetAgent().SystemMessage(), []string{"beta"}, []string{"alpha", "globalhidden"})
	assertPrompt("sess-all", allSess.GetAgent().SystemMessage(), []string{"alpha", "beta"}, []string{"globalhidden"})

	tool := findSkillTool(t, df, "skill")
	alphaCtx := types.WithSessionID(ctx, "sess-alpha")
	betaCtx := types.WithSessionID(ctx, "sess-beta")

	// Hidden by the session filter: the error is the same as for an unknown
	// name, so the model cannot distinguish "hidden" from "does not exist".
	if _, err := executeSkillToolWithContext(t, tool, alphaCtx, map[string]interface{}{"skill_name": "beta"}); err == nil {
		t.Fatal("sess-alpha must not load beta")
	} else if !strings.Contains(err.Error(), "skill not found: beta") {
		t.Errorf("hidden skill error = %q, want the unknown-skill error", err)
	}
	if _, err := executeSkillToolWithContext(t, tool, betaCtx, map[string]interface{}{"skill_name": "alpha"}); err == nil {
		t.Fatal("sess-beta must not load alpha")
	}
	if out, err := executeSkillToolWithContext(t, tool, alphaCtx, map[string]interface{}{"skill_name": "alpha"}); err != nil {
		t.Fatalf("sess-alpha load alpha: %v", err)
	} else if !strings.Contains(out, "ALPHA-BODY") {
		t.Errorf("alpha body missing:\n%s", out)
	}
	if out, err := executeSkillToolWithContext(t, tool, betaCtx, map[string]interface{}{"skill_name": "beta"}); err != nil {
		t.Fatalf("sess-beta load beta: %v", err)
	} else if !strings.Contains(out, "BETA-BODY") {
		t.Errorf("beta body missing:\n%s", out)
	}

	// No session id in the context: documented as "no filtering" (v1.27
	// behavior for host-side and non-session callers).
	for _, name := range []string{"alpha", "beta"} {
		if _, err := executeSkillToolWithContext(t, tool, ctx, map[string]interface{}{"skill_name": name}); err != nil {
			t.Errorf("context without session id should not filter %s: %v", name, err)
		}
	}
	if _, err := executeSkillToolWithContext(t, tool, types.WithSessionID(ctx, ""), map[string]interface{}{"skill_name": "beta"}); err != nil {
		t.Errorf("empty session id should not filter: %v", err)
	}
	// The factory filter still wins even though sess-all's filter says yes.
	if _, err := executeSkillToolWithContext(t, tool, types.WithSessionID(ctx, "sess-all"), map[string]interface{}{"skill_name": "globalhidden"}); err == nil {
		t.Fatal("session filter must not re-add a factory-filtered skill")
	}

	// ReloadSkills replaces the index; the same filter applies to the new
	// entries on the next render and lookup without any explicit invalidation.
	writeLazySkill(t, root, "gamma", "gamma", "Gamma skill.", "", "GAMMA-BODY")
	if err := df.ReloadSkills(ctx); err != nil {
		t.Fatalf("ReloadSkills: %v", err)
	}
	assertPrompt("sess-alpha after reload", alphaSess.GetAgent().SystemMessage(), []string{"alpha", "gamma"}, []string{"beta", "globalhidden"})
	assertPrompt("sess-beta after reload", betaSess.GetAgent().SystemMessage(), []string{"beta"}, []string{"alpha", "gamma"})
	if out, err := executeSkillToolWithContext(t, tool, alphaCtx, map[string]interface{}{"skill_name": "gamma"}); err != nil {
		t.Fatalf("sess-alpha load gamma after reload: %v", err)
	} else if !strings.Contains(out, "GAMMA-BODY") {
		t.Errorf("gamma body missing:\n%s", out)
	}
	if _, err := executeSkillToolWithContext(t, tool, betaCtx, map[string]interface{}{"skill_name": "gamma"}); err == nil {
		t.Fatal("sess-beta must still hide gamma after reload")
	}
	if _, err := executeSkillToolWithContext(t, tool, alphaCtx, map[string]interface{}{"skill_name": "globalhidden"}); err == nil {
		t.Fatal("factory-filtered skill must stay hidden after reload")
	}

	// SkillIndex/GetSkills stay factory-wide (documented host-facing view).
	if _, ok := df.SkillIndex().Get("beta"); !ok {
		t.Error("SkillIndex must stay factory-wide and include beta")
	}
}

// TestSessionPromptSkillNilProviderMatchesBaseline is the regression guard: no
// options and explicitly nil options must all keep the v1.27 behavior.
func TestSessionPromptSkillNilProviderMatchesBaseline(t *testing.T) {
	root := t.TempDir()
	writeLazySkill(t, root, "alpha", "alpha", "Alpha skill.", "", "ALPHA-BODY")
	writeLazySkill(t, root, "beta", "beta", "Beta skill.", "", "BETA-BODY")

	cases := map[string][]Option{
		"no options":                 nil,
		"nil system prompt provider": {WithSessionSystemPrompt(nil)},
		"nil skill filter":           {WithSessionSkillFilter(nil)},
		"both nil":                   {WithSessionSystemPrompt(nil), WithSessionSkillFilter(nil)},
	}
	for name, opts := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := getTestConfig()
			cfg.SystemPrompt = "BASE-PROMPT"
			cfg.Skills = SkillsConfig{Paths: []string{root}, AutoLoad: true}
			df := newSessionFeatureFactory(t, cfg, opts...)

			for _, sid := range []string{"s1", "s2"} {
				sess, err := df.CreateSession(context.Background(), sid)
				if err != nil {
					t.Fatalf("CreateSession(%s): %v", sid, err)
				}
				got := sess.GetAgent().SystemMessage()
				for _, want := range []string{"BASE-PROMPT", "<name>alpha</name>", "<name>beta</name>"} {
					if !strings.Contains(got, want) {
						t.Errorf("session %s prompt missing %q:\n%s", sid, want, got)
					}
				}
			}

			tool := findSkillTool(t, df, "skill")
			for _, name := range []string{"alpha", "beta"} {
				if _, err := executeSkillToolWithContext(t, tool, context.Background(), map[string]interface{}{"skill_name": name}); err != nil {
					t.Errorf("nil provider must leave %s loadable: %v", name, err)
				}
			}
		})
	}
}

// TestSessionToolSchemaAugmentsOnlySchema pins the contract hosts rely on:
// the model-visible schema gains a property, while name/description/execution
// still belong to the original tool.
func TestSessionToolSchemaAugmentsOnlySchema(t *testing.T) {
	df := newSessionPolicyFactory(t, nil,
		WithSessionToolSchema(func(sessionID, toolName string, schema map[string]any) map[string]any {
			if sessionID != "sess-schema" || toolName != "Bash" {
				return nil
			}
			return map[string]any{
				"type": "object",
				"properties": map[string]any{
					"command": map[string]any{"type": "string"},
					"device":  map[string]any{"type": "string"},
				},
			}
		}),
	)

	inner := &countingPipeTool{name: "Bash"}
	wrapped := df.wrapSessionTool(inner, "sess-schema", nil, map[string]bool{})

	if wrapped.Name() != inner.Name() {
		t.Fatalf("name = %q, want %q", wrapped.Name(), inner.Name())
	}
	props, ok := wrapped.Schema()["properties"].(map[string]any)
	if !ok {
		t.Fatalf("schema properties = %#v", wrapped.Schema()["properties"])
	}
	if _, ok := props["device"]; !ok {
		t.Fatalf("schema missing device property: %#v", props)
	}
	if _, err := wrapped.Execute(context.Background(), map[string]any{"command": "echo"}); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if inner.CallCount() != 1 {
		t.Fatalf("inner calls = %d, want 1", inner.CallCount())
	}

	// A different session (provider returns nil) keeps the original schema.
	plain := df.wrapSessionTool(&countingPipeTool{name: "Bash"}, "sess-plain", nil, map[string]bool{})
	if _, ok := plain.Schema()["properties"]; ok {
		t.Fatalf("unexpected augmentation for sess-plain: %#v", plain.Schema())
	}
}
