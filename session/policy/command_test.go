package policy

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/xichan96/cortex/agent/pipeline"
	"github.com/xichan96/cortex/agent/types"
)

// fakeTool is a minimal types.Tool that records how often it ran. It keeps the
// policy tests independent of session/factory and the real Bash builtin.
type fakeTool struct {
	name  string
	calls atomic.Int32
	err   error
}

func (f *fakeTool) Name() string                   { return f.name }
func (f *fakeTool) Description() string            { return "fake " + f.name }
func (f *fakeTool) Schema() map[string]interface{} { return map[string]interface{}{"type": "object"} }
func (f *fakeTool) Metadata() types.ToolMetadata   { return types.ToolMetadata{ToolType: "fake"} }
func (f *fakeTool) CallCount() int                 { return int(f.calls.Load()) }

func (f *fakeTool) Execute(_ context.Context, _ map[string]interface{}) (interface{}, error) {
	f.calls.Add(1)
	if f.err != nil {
		return nil, f.err
	}
	return "executed", nil
}

// fakePolicy is a scripted CommandPolicy.
type fakePolicy struct {
	decision CommandDecision
	reason   string
	calls    atomic.Int32
	mu       sync.Mutex
	commands []string
	sessions []string
}

func (p *fakePolicy) Check(_ context.Context, sessionID, command string) (CommandDecision, string) {
	p.calls.Add(1)
	p.mu.Lock()
	p.commands = append(p.commands, command)
	p.sessions = append(p.sessions, sessionID)
	p.mu.Unlock()
	return p.decision, p.reason
}

func (p *fakePolicy) callCount() int { return int(p.calls.Load()) }

func (p *fakePolicy) recorded() (commands, sessions []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.commands...), append([]string(nil), p.sessions...)
}

func TestWrapToolPassthrough(t *testing.T) {
	t.Parallel()

	nonCommand := &fakeTool{name: "Read"}
	commandNoPolicy := &fakeTool{name: "Bash"}
	policy := &fakePolicy{decision: CommandAllow}

	tests := []struct {
		name   string
		inner  types.Tool
		policy CommandPolicy
		want   types.Tool
	}{
		{name: "nil tool", inner: nil, policy: policy, want: nil},
		{name: "nil policy", inner: commandNoPolicy, policy: nil, want: commandNoPolicy},
		{name: "non command tool", inner: nonCommand, policy: policy, want: nonCommand},
		{name: "nil tool and nil policy", inner: nil, policy: nil, want: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := WrapTool(tt.inner, "session-1", tt.policy, true)
			if got != tt.want {
				t.Fatalf("WrapTool() = %v, want identity %v", got, tt.want)
			}
		})
	}
}

func TestWrapToolWrapsOnlyCommandToolNames(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"Bash", "command", "execute_command"} {
		name := name
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inner := &fakeTool{name: name}
			got := WrapTool(inner, "session-1", &fakePolicy{decision: CommandAllow}, true)
			wrapped, ok := got.(*commandPolicyTool)
			if !ok {
				t.Fatalf("WrapTool(%q) = %T, want *commandPolicyTool", name, got)
			}
			if wrapped.Name() != name || wrapped.Description() != inner.Description() {
				t.Fatalf("wrapper did not forward identity: %q %q", wrapped.Name(), wrapped.Description())
			}
			if wrapped.Schema() == nil || wrapped.Metadata().ToolType != "fake" {
				t.Fatal("wrapper did not forward schema/metadata")
			}
		})
	}
}

func TestWrapToolLeavesNonCommandNamesAlone(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"bash", "BASH", "Shell", "Read", ""} {
		name := name
		t.Run("name="+name, func(t *testing.T) {
			t.Parallel()
			inner := &fakeTool{name: name}
			got := WrapTool(inner, "session-1", &fakePolicy{decision: CommandDeny}, false)
			if got != types.Tool(inner) {
				t.Fatalf("WrapTool(%q) wrapped a non-command tool", name)
			}
		})
	}
}

func TestExecuteDecisions(t *testing.T) {
	t.Parallel()

	const (
		session = "session-1"
		command = "rm -rf /tmp/x"
	)

	tests := []struct {
		name          string
		decision      CommandDecision
		reason        string
		approvalGated bool
		wantExecuted  bool
		wantErrSubstr string
	}{
		{
			name:          "allow executes",
			decision:      CommandAllow,
			approvalGated: false,
			wantExecuted:  true,
		},
		{
			name:          "allow is normalized",
			decision:      "  ALLOW  ",
			approvalGated: false,
			wantExecuted:  true,
		},
		{
			name:          "ask with approval gate executes into wrapper",
			decision:      CommandAsk,
			reason:        "needs approval",
			approvalGated: true,
			wantExecuted:  true,
		},
		{
			name:          "ask without approval gate fails closed",
			decision:      CommandAsk,
			reason:        "needs approval",
			approvalGated: false,
			wantExecuted:  false,
			wantErrSubstr: "no approval gate is configured",
		},
		{
			name:          "ask without gate uses generic reason",
			decision:      CommandAsk,
			approvalGated: false,
			wantErrSubstr: "denied by command policy",
		},
		{
			name:          "deny blocks with reason",
			decision:      CommandDeny,
			reason:        "credential path",
			approvalGated: true,
			wantExecuted:  false,
			wantErrSubstr: "credential path",
		},
		{
			name:          "deny with blank reason uses generic message",
			decision:      CommandDeny,
			reason:        "   ",
			approvalGated: true,
			wantExecuted:  false,
			wantErrSubstr: "denied by command policy",
		},
		{
			name:          "empty decision fails closed",
			decision:      "",
			approvalGated: true,
			wantExecuted:  false,
			wantErrSubstr: "unknown decision",
		},
		{
			name:          "unknown decision fails closed",
			decision:      "maybe",
			approvalGated: true,
			wantExecuted:  false,
			wantErrSubstr: "unknown decision",
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			inner := &fakeTool{name: "Bash"}
			policy := &fakePolicy{decision: tt.decision, reason: tt.reason}
			tool := WrapTool(inner, session, policy, tt.approvalGated)

			got, err := tool.Execute(context.Background(), map[string]interface{}{"command": command})
			if tt.wantExecuted {
				if err != nil {
					t.Fatalf("Execute() error = %v, want nil", err)
				}
				if got != "executed" {
					t.Fatalf("Execute() result = %v, want \"executed\"", got)
				}
				if inner.CallCount() != 1 {
					t.Fatalf("inner calls = %d, want 1", inner.CallCount())
				}
			} else {
				if err == nil {
					t.Fatalf("Execute() error = nil, want failure")
				}
				if !strings.Contains(err.Error(), tt.wantErrSubstr) {
					t.Fatalf("Execute() error = %q, want substring %q", err, tt.wantErrSubstr)
				}
				if inner.CallCount() != 0 {
					t.Fatalf("inner calls = %d, want 0", inner.CallCount())
				}
			}

			if policy.callCount() != 1 {
				t.Fatalf("policy calls = %d, want 1", policy.callCount())
			}
			commands, sessions := policy.recorded()
			if len(commands) != 1 || commands[0] != command {
				t.Fatalf("policy commands = %v, want [%q]", commands, command)
			}
			if len(sessions) != 1 || sessions[0] != session {
				t.Fatalf("policy sessions = %v, want [%q]", sessions, session)
			}
		})
	}
}

func TestExecutePassesCommandVerbatim(t *testing.T) {
	t.Parallel()

	inner := &fakeTool{name: "command"}
	policy := &fakePolicy{decision: CommandAllow}
	tool := WrapTool(inner, "s", policy, false)

	const input = "  ls   -la  "
	if _, err := tool.Execute(context.Background(), map[string]interface{}{"command": input}); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	commands, _ := policy.recorded()
	if len(commands) != 1 || commands[0] != input {
		t.Fatalf("policy saw command %q, want verbatim %q", commands, input)
	}
}

func TestExecuteSkipsPolicyWhenCommandMissing(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		input map[string]interface{}
	}{
		{name: "nil input", input: nil},
		{name: "empty input", input: map[string]interface{}{}},
		{name: "missing command", input: map[string]interface{}{"cmd": "ls"}},
		{name: "non-string command", input: map[string]interface{}{"command": 42}},
		{name: "nil command", input: map[string]interface{}{"command": nil}},
		{name: "empty command", input: map[string]interface{}{"command": ""}},
		{name: "blank command", input: map[string]interface{}{"command": " \t\n "}},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			inner := &fakeTool{name: "Bash"}
			policy := &fakePolicy{decision: CommandDeny}
			tool := WrapTool(inner, "s", policy, false)

			if _, err := tool.Execute(context.Background(), tt.input); err != nil {
				t.Fatalf("Execute() error = %v, want passthrough", err)
			}
			if inner.CallCount() != 1 {
				t.Fatalf("inner calls = %d, want 1", inner.CallCount())
			}
			if policy.callCount() != 0 {
				t.Fatalf("policy calls = %d, want 0 for malformed input", policy.callCount())
			}
		})
	}
}

func TestExecutePropagatesInnerError(t *testing.T) {
	t.Parallel()

	sentinel := context.Canceled
	inner := &fakeTool{name: "Bash", err: sentinel}
	tool := WrapTool(inner, "s", &fakePolicy{decision: CommandAllow}, true)

	_, err := tool.Execute(context.Background(), map[string]interface{}{"command": "ls"})
	if err != sentinel {
		t.Fatalf("Execute() error = %v, want inner error %v", err, sentinel)
	}
}

func TestExecuteConcurrent(t *testing.T) {
	t.Parallel()

	inner := &fakeTool{name: "Bash"}
	policy := &fakePolicy{decision: CommandAllow}
	tool := WrapTool(inner, "s", policy, false)

	const goroutines = 20
	const perGoroutine = 25
	var wg sync.WaitGroup
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < perGoroutine; j++ {
				if _, err := tool.Execute(context.Background(), map[string]interface{}{"command": "ls"}); err != nil {
					t.Errorf("Execute() error = %v", err)
					return
				}
			}
		}()
	}
	wg.Wait()

	if want := goroutines * perGoroutine; inner.CallCount() != want {
		t.Fatalf("inner calls = %d, want %d", inner.CallCount(), want)
	}
	if want := goroutines * perGoroutine; policy.callCount() != want {
		t.Fatalf("policy calls = %d, want %d", policy.callCount(), want)
	}
}

func TestCommandFromCall(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		call    *pipeline.Call
		want    string
		wantHas bool
	}{
		{name: "nil call", call: nil, wantHas: false},
		{name: "non command tool", call: &pipeline.Call{Name: "Read", Args: map[string]interface{}{"command": "ls"}}, wantHas: false},
		{name: "Bash command", call: &pipeline.Call{Name: "Bash", Args: map[string]interface{}{"command": "ls -la"}}, want: "ls -la", wantHas: true},
		{name: "command tool", call: &pipeline.Call{Name: "command", Args: map[string]interface{}{"command": "pwd"}}, want: "pwd", wantHas: true},
		{name: "execute_command tool", call: &pipeline.Call{Name: "execute_command", Args: map[string]interface{}{"command": "id"}}, want: "id", wantHas: true},
		{name: "missing args", call: &pipeline.Call{Name: "Bash"}, wantHas: false},
		{name: "missing command", call: &pipeline.Call{Name: "Bash", Args: map[string]interface{}{"cmd": "ls"}}, wantHas: false},
		{name: "non string command", call: &pipeline.Call{Name: "Bash", Args: map[string]interface{}{"command": 1}}, wantHas: false},
		{name: "blank command", call: &pipeline.Call{Name: "Bash", Args: map[string]interface{}{"command": "  "}}, wantHas: false},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, ok := CommandFromCall(tt.call)
			if ok != tt.wantHas || got != tt.want {
				t.Fatalf("CommandFromCall() = (%q, %v), want (%q, %v)", got, ok, tt.want, tt.wantHas)
			}
		})
	}
}

func TestNormalizeDecision(t *testing.T) {
	t.Parallel()

	tests := []struct {
		in   CommandDecision
		want CommandDecision
	}{
		{in: CommandAllow, want: CommandAllow},
		{in: "ALLOW", want: CommandAllow},
		{in: "  Ask ", want: CommandAsk},
		{in: "Deny\n", want: CommandDeny},
		{in: "", want: ""},
		{in: "  ", want: ""},
		{in: "unknown", want: "unknown"},
	}
	for _, tt := range tests {
		t.Run(string(tt.in), func(t *testing.T) {
			t.Parallel()
			if got := NormalizeDecision(tt.in); got != tt.want {
				t.Fatalf("NormalizeDecision(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestReason(t *testing.T) {
	t.Parallel()

	tests := []struct {
		in   string
		want string
	}{
		{in: "", want: "denied by command policy"},
		{in: "   ", want: "denied by command policy"},
		{in: "\t\n", want: "denied by command policy"},
		{in: "needs review", want: "needs review"},
		{in: "  padded  ", want: "  padded  "},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			t.Parallel()
			if got := Reason(tt.in); got != tt.want {
				t.Fatalf("Reason(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestCommandArg(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		input map[string]interface{}
		want  string
		ok    bool
	}{
		{name: "nil", input: nil, ok: false},
		{name: "valid", input: map[string]interface{}{"command": "ls"}, want: "ls", ok: true},
		{name: "whitespace padded", input: map[string]interface{}{"command": " ls "}, want: " ls ", ok: true},
		{name: "blank", input: map[string]interface{}{"command": "  "}, ok: false},
		{name: "wrong type", input: map[string]interface{}{"command": true}, ok: false},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, ok := commandArg(tt.input)
			if got != tt.want || ok != tt.ok {
				t.Fatalf("commandArg() = (%q, %v), want (%q, %v)", got, ok, tt.want, tt.ok)
			}
		})
	}
}
