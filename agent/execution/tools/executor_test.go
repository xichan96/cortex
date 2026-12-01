package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/execution"
	"github.com/xichan96/cortex/agent/pipeline"
)

func TestIsCommandToolName(t *testing.T) {
	tests := []struct {
		name string
		want bool
	}{
		{"Bash", true},
		{"command", true},
		{"execute_command", true},
		{"", false},
		{"bash", false},
		{"BASH", false},
		{"Bash ", false},
		{" Bash", false},
		{"Read", false},
		{"Shell", false},
		{"execute", false},
	}
	for _, tt := range tests {
		if got := IsCommandToolName(tt.name); got != tt.want {
			t.Errorf("IsCommandToolName(%q) = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestIsFileToolName(t *testing.T) {
	tests := []struct {
		name string
		want bool
	}{
		{"Read", true},
		{"Write", true},
		{"Edit", true},
		{"", false},
		{"read", false},
		{"READ", false},
		{"WriteFile", false},
		{"Bash", false},
		{"Edit ", false},
		{"Glob", false},
	}
	for _, tt := range tests {
		if got := IsFileToolName(tt.name); got != tt.want {
			t.Errorf("IsFileToolName(%q) = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestIsSearchToolName(t *testing.T) {
	tests := []struct {
		name string
		want bool
	}{
		{"Glob", true},
		{"Grep", true},
		{"", false},
		{"glob", false},
		{"GREP", false},
		{"GrepAll", false},
		{"Read", false},
		{"Grep ", false},
	}
	for _, tt := range tests {
		if got := IsSearchToolName(tt.name); got != tt.want {
			t.Errorf("IsSearchToolName(%q) = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestNewExecutor(t *testing.T) {
	if got := NewExecutor(Options{}); got != nil {
		t.Fatalf("NewExecutor without router = %T, want nil", got)
	}
	got := NewExecutor(Options{Router: execution.NewRouter()})
	if got == nil {
		t.Fatal("NewExecutor with router = nil")
	}
	if _, ok := got.(*backendExecutor); !ok {
		t.Fatalf("NewExecutor = %T, want *backendExecutor", got)
	}
}

func TestExecuteWithoutDependencies(t *testing.T) {
	ctx := context.Background()
	ex := NewExecutor(Options{Router: execution.NewRouter()})
	cases := []struct {
		name string
		ex   pipeline.Executor
		call *pipeline.Call
	}{
		{"nil receiver", (*backendExecutor)(nil), &pipeline.Call{Name: "Bash"}},
		{"nil call", ex, nil},
		{"nil tool", ex, &pipeline.Call{Name: "Bash", Args: map[string]any{"command": "x"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := tc.ex.Execute(ctx, tc.call); err == nil {
				t.Fatal("Execute returned nil error, want tool-not-resolved")
			}
		})
	}
}

func TestExecuteDelegatesUnroutedTool(t *testing.T) {
	tool := &fakeTool{name: "WebFetch", out: "ok"}
	ex := NewExecutor(Options{Router: execution.NewRouter()})
	out, err := ex.Execute(context.Background(), &pipeline.Call{
		Name: "WebFetch", Tool: tool, Args: map[string]any{"url": "x"},
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out != "ok" || tool.calls != 1 {
		t.Fatalf("out = %v, tool calls = %d; want ok, 1", out, tool.calls)
	}
}

func TestExecuteCommandOnLocalBackend(t *testing.T) {
	local := &fakeBackend{id: execution.LocalBackendID}
	local.execFn = func(context.Context, execution.ExecRequest) (execution.ExecResult, error) {
		return execution.ExecResult{ExitCode: 3, Stdout: []byte("out"), Stderr: []byte("err")}, nil
	}
	r := newRouter(t, local)
	tool := &fakeTool{name: "Bash"}
	out, err := NewExecutor(Options{Router: r}).Execute(context.Background(), &pipeline.Call{
		ID: "call-1", Name: "Bash", Tool: tool,
		Args: map[string]any{"command": "echo hi"},
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	req := local.lastExec(t)
	if req.Mode != execution.ExecShell || req.Command != "echo hi" {
		t.Fatalf("request = %+v, want shell %q", req, "echo hi")
	}
	if req.Dir != "" || req.Timeout != 0 {
		t.Fatalf("Dir/Timeout = %q/%v, want empty/0", req.Dir, req.Timeout)
	}
	if req.MaxOutputBytes != executionMaxOutputBytes || req.RunID != "call-1" {
		t.Fatalf("MaxOutputBytes/RunID = %d/%q", req.MaxOutputBytes, req.RunID)
	}
	m := mustMap(t, out)
	if m["command"] != "echo hi" || m["exit_code"] != 3 {
		t.Fatalf("result = %+v", m)
	}
	if resultString(t, m, "stdout") != "out" || resultString(t, m, "stderr") != "err" {
		t.Fatalf("result = %+v", m)
	}
	if _, ok := m["duration_ms"]; ok {
		t.Fatalf("zero duration should not be reported: %+v", m)
	}
	if tool.calls != 0 {
		t.Fatalf("tool should not be called, got %d", tool.calls)
	}
}

func TestExecuteCommandOnEdgeBackend(t *testing.T) {
	edge := newEdgeBackend("edge:a")
	edge.execFn = func(context.Context, execution.ExecRequest) (execution.ExecResult, error) {
		return execution.ExecResult{
			ExitCode: 0, Stdout: []byte("hi\n"), Duration: 12 * time.Millisecond, Truncated: true,
		}, nil
	}
	r := newRouter(t, edge)
	if err := r.Bind("s1", "edge:a"); err != nil {
		t.Fatal(err)
	}
	tool := &fakeTool{name: "Bash"}
	out, err := NewExecutor(Options{Router: r}).Execute(context.Background(), &pipeline.Call{
		ID: "call-2", Name: "Bash", SessionID: "s1", Tool: tool,
		Args: map[string]any{"command": "echo hi", "timeout": float64(5), "dir": "sub"},
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	req := edge.lastExec(t)
	if req.Command != "echo hi" || req.Dir != "sub" || req.Timeout != 5*time.Second {
		t.Fatalf("request = %+v", req)
	}
	if req.Mode != execution.ExecShell || req.RunID != "call-2" {
		t.Fatalf("request = %+v", req)
	}
	m := mustMap(t, out)
	if m["duration_ms"] != int64(12) || m["truncated"] != true {
		t.Fatalf("result = %+v", m)
	}
	if tool.calls != 0 {
		t.Fatalf("tool should not be called, got %d", tool.calls)
	}
}

func TestExecuteRoutesAllCommandNames(t *testing.T) {
	for _, name := range []string{"Bash", "command", "execute_command"} {
		t.Run(name, func(t *testing.T) {
			local := &fakeBackend{id: execution.LocalBackendID}
			ex := NewExecutor(Options{Router: newRouter(t, local)})
			tool := &fakeTool{name: name}
			if _, err := ex.Execute(context.Background(), &pipeline.Call{
				Name: name, Tool: tool, Args: map[string]any{"command": "true"},
			}); err != nil {
				t.Fatalf("Execute: %v", err)
			}
			if local.execCount() != 1 || tool.calls != 0 {
				t.Fatalf("exec = %d, tool = %d; want backend exec", local.execCount(), tool.calls)
			}
		})
	}
}

func TestEdgeCommandRejectsUnsupportedArgs(t *testing.T) {
	tests := []struct {
		name string
		args map[string]any
		want string
	}{
		{"background", map[string]any{"command": "x", "run_in_background": true}, "后台任务"},
		{"background alias", map[string]any{"command": "x", "background": true}, "后台任务"},
		{"malformed background", map[string]any{"command": "x", "background": "yes"}, "后台任务"},
		{"argv", map[string]any{"command": "x", "args": []any{"-l"}}, "args"},
		{"env", map[string]any{"command": "x", "env": map[string]any{"A": "1"}}, "env"},
		{"stdin", map[string]any{"command": "x", "stdin": "y"}, "stdin"},
		{"max_output_bytes", map[string]any{"command": "x", "max_output_bytes": 10}, "max_output_bytes"},
		{"bad dir", map[string]any{"command": "x", "dir": 3}, "dir 必须是字符串"},
		{"bad timeout type", map[string]any{"command": "x", "timeout": "5"}, "timeout 参数无效"},
		{"negative timeout", map[string]any{"command": "x", "timeout": -1}, "timeout 参数无效"},
		{"bad json timeout", map[string]any{"command": "x", "timeout": json.Number("nope")}, "timeout 参数无效"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			edge := newEdgeBackend("edge:a")
			r := newRouter(t, edge)
			if err := r.Bind("s1", "edge:a"); err != nil {
				t.Fatal(err)
			}
			tool := &fakeTool{name: "Bash"}
			out, err := NewExecutor(Options{Router: r}).Execute(context.Background(), &pipeline.Call{
				Name: "Bash", SessionID: "s1", Tool: tool, Args: tt.args,
			})
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			m := mustMap(t, out)
			if m["exit_code"] != -1 {
				t.Fatalf("exit_code = %v, want -1", m["exit_code"])
			}
			if !strings.Contains(resultString(t, m, "error"), tt.want) {
				t.Fatalf("error = %q, want %q", m["error"], tt.want)
			}
			if edge.execCount() != 0 || tool.calls != 0 {
				t.Fatalf("must fail closed: exec = %d, tool = %d", edge.execCount(), tool.calls)
			}
		})
	}
}

func TestEdgeCommandAllowsExplicitFalseBackground(t *testing.T) {
	edge := newEdgeBackend("edge:a")
	r := newRouter(t, edge)
	if err := r.Bind("s1", "edge:a"); err != nil {
		t.Fatal(err)
	}
	if _, err := NewExecutor(Options{Router: r}).Execute(context.Background(), &pipeline.Call{
		Name: "Bash", SessionID: "s1", Tool: &fakeTool{name: "Bash"},
		Args: map[string]any{"command": "x", "run_in_background": false, "background": false},
	}); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if edge.execCount() != 1 {
		t.Fatalf("exec = %d, want 1", edge.execCount())
	}
}

func TestLocalCommandDelegatesWhenArgsChangeSemantics(t *testing.T) {
	tests := []struct {
		name string
		args map[string]any
	}{
		{"background", map[string]any{"command": "x", "run_in_background": true}},
		{"argv", map[string]any{"command": "x", "args": []any{"-l"}}},
		{"dir", map[string]any{"command": "x", "dir": "sub"}},
		{"env", map[string]any{"command": "x", "env": map[string]any{"A": "1"}}},
		{"stdin", map[string]any{"command": "x", "stdin": "y"}},
		{"max_output_bytes", map[string]any{"command": "x", "max_output_bytes": 10}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			local := &fakeBackend{id: execution.LocalBackendID}
			ex := NewExecutor(Options{Router: newRouter(t, local)})
			tool := &fakeTool{name: "Bash", out: "delegated"}
			out, err := ex.Execute(context.Background(), &pipeline.Call{
				Name: "Bash", Tool: tool, Args: tt.args,
			})
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			if out != "delegated" || tool.calls != 1 {
				t.Fatalf("out = %v, calls = %d; want delegation", out, tool.calls)
			}
			if local.execCount() != 0 {
				t.Fatalf("backend exec = %d, want 0", local.execCount())
			}
		})
	}
}

func TestCommandWithoutCommandStringDelegates(t *testing.T) {
	tests := []struct {
		name string
		args map[string]any
	}{
		{"nil args", nil},
		{"missing command", map[string]any{"timeout": 5}},
		{"empty command", map[string]any{"command": ""}},
		{"blank command", map[string]any{"command": "  "}},
		{"non-string command", map[string]any{"command": 42}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			local := &fakeBackend{id: execution.LocalBackendID}
			tool := &fakeTool{name: "Bash", out: "delegated"}
			out, err := NewExecutor(Options{Router: newRouter(t, local)}).Execute(
				context.Background(), &pipeline.Call{Name: "Bash", Tool: tool, Args: tt.args},
			)
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			if out != "delegated" || tool.calls != 1 || local.execCount() != 0 {
				t.Fatalf("out = %v, calls = %d, exec = %d; want delegation", out, tool.calls, local.execCount())
			}
		})
	}
}

func TestCommandTimeoutClamped(t *testing.T) {
	local := &fakeBackend{id: execution.LocalBackendID}
	if _, err := NewExecutor(Options{Router: newRouter(t, local)}).Execute(context.Background(), &pipeline.Call{
		Name: "Bash", Tool: &fakeTool{name: "Bash"},
		Args: map[string]any{"command": "x", "timeout": 9999},
	}); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got := local.lastExec(t).Timeout; got != executionMaxTimeout {
		t.Fatalf("Timeout = %v, want %v", got, executionMaxTimeout)
	}
}

func TestSelectionErrorsReturnCommandErrorShape(t *testing.T) {
	sentinel := errors.New("device offline")
	tests := []struct {
		name  string
		setup func(*execution.Router)
		args  map[string]any
		want  string
	}{
		{
			name: "device type",
			args: map[string]any{"command": "x", "device": 7},
			want: "device 必须是字符串",
		},
		{
			name: "unknown device",
			args: map[string]any{"command": "x", "device": "missing"},
			want: "unknown backend",
		},
		{
			name: "device resolver error",
			setup: func(r *execution.Router) {
				r.SetDeviceResolver(func(context.Context, string, string) (execution.Backend, error) {
					return nil, sentinel
				})
			},
			args: map[string]any{"command": "x", "device": "a"},
			want: "device offline",
		},
		{
			name: "session resolver error",
			setup: func(r *execution.Router) {
				r.SetResolver(func(context.Context, string) (execution.Backend, error) {
					return nil, sentinel
				})
			},
			args: map[string]any{"command": "x"},
			want: "device offline",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			local := &fakeBackend{id: execution.LocalBackendID}
			r := newRouter(t, local)
			if tt.setup != nil {
				tt.setup(r)
			}
			out, err := NewExecutor(Options{Router: r}).Execute(context.Background(), &pipeline.Call{
				Name: "Bash", SessionID: "s1", Tool: &fakeTool{name: "Bash"}, Args: tt.args,
			})
			if err != nil {
				t.Fatalf("Execute returned Go error %v; want command-shaped result", err)
			}
			m := mustMap(t, out)
			if m["exit_code"] != -1 || !strings.Contains(resultString(t, m, "error"), tt.want) {
				t.Fatalf("result = %+v, want error %q", m, tt.want)
			}
			if local.execCount() != 0 {
				t.Fatalf("backend must not run: exec = %d", local.execCount())
			}
		})
	}
}

func TestExecErrorPropagation(t *testing.T) {
	tests := []struct {
		name    string
		execErr error
		wantGo  bool
		field   string
	}{
		{"timeout", execution.ErrTimeout, true, "timed_out"},
		{"canceled", execution.ErrCanceled, true, "canceled"},
		{"write conflict", execution.ErrWriteConflict, false, ""},
		{"path escape", execution.ErrPathEscape, false, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			local := &fakeBackend{id: execution.LocalBackendID}
			local.execFn = func(context.Context, execution.ExecRequest) (execution.ExecResult, error) {
				return execution.ExecResult{ExitCode: -1, Stderr: []byte("boom")}, tt.execErr
			}
			out, err := NewExecutor(Options{Router: newRouter(t, local)}).Execute(
				context.Background(), &pipeline.Call{
					Name: "Bash", Tool: &fakeTool{name: "Bash"}, Args: map[string]any{"command": "x"},
				},
			)
			if tt.wantGo {
				if !errors.Is(err, tt.execErr) {
					t.Fatalf("err = %v, want %v", err, tt.execErr)
				}
			} else if err != nil {
				t.Fatalf("err = %v, want nil (reported in result)", err)
			}
			m := mustMap(t, out)
			if !strings.Contains(resultString(t, m, "error"), tt.execErr.Error()) {
				t.Fatalf("result error = %q", m["error"])
			}
			if tt.field != "" && m[tt.field] != true {
				t.Fatalf("result[%q] = %v, want true", tt.field, m[tt.field])
			}
		})
	}
}

func TestExecuteFileToolRouting(t *testing.T) {
	t.Run("local delegates", func(t *testing.T) {
		local := &fakeBackend{id: execution.LocalBackendID}
		tool := &fakeTool{name: "Read", out: "local-read"}
		out, err := NewExecutor(Options{Router: newRouter(t, local)}).Execute(context.Background(), &pipeline.Call{
			Name: "Read", Tool: tool, Args: map[string]any{"file_path": "a"},
		})
		if err != nil || out != "local-read" || tool.calls != 1 {
			t.Fatalf("out = %v, err = %v, calls = %d", out, err, tool.calls)
		}
		if local.readCount() != 0 {
			t.Fatalf("local backend should not be queried")
		}
	})

	t.Run("edge read", func(t *testing.T) {
		edge := newEdgeBackend("edge:a")
		edge.statFn = func(_ context.Context, p string) (execution.FileInfo, error) {
			return execution.FileInfo{Path: p, Size: 12}, nil
		}
		edge.readFn = func(context.Context, string, int64, int) ([]byte, bool, error) {
			return []byte("hello\nworld\n"), false, nil
		}
		r := newRouter(t, edge)
		if err := r.Bind("s1", "edge:a"); err != nil {
			t.Fatal(err)
		}
		out, err := NewExecutor(Options{Router: r}).Execute(context.Background(), &pipeline.Call{
			Name: "Read", SessionID: "s1", Tool: &fakeTool{name: "Read"},
			Args: map[string]any{"file_path": "/remote/a.txt"},
		})
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if got := out.(string); got != "1\thello\n2\tworld" {
			t.Fatalf("Read output = %q", got)
		}
	})

	t.Run("selection error fails closed", func(t *testing.T) {
		r := execution.NewRouter()
		r.SetResolver(func(context.Context, string) (execution.Backend, error) {
			return nil, errors.New("offline")
		})
		tool := &fakeTool{name: "Read", out: "local-read"}
		_, err := NewExecutor(Options{Router: r}).Execute(context.Background(), &pipeline.Call{
			Name: "Read", Tool: tool, Args: map[string]any{"file_path": "a"},
		})
		if err == nil || !strings.Contains(err.Error(), "offline") {
			t.Fatalf("err = %v, want selection error", err)
		}
		if tool.calls != 0 {
			t.Fatalf("file tool must not fall back to local, calls = %d", tool.calls)
		}
	})
}

func TestExecuteSearchToolRouting(t *testing.T) {
	t.Run("local delegates", func(t *testing.T) {
		local := &fakeBackend{id: execution.LocalBackendID}
		tool := &fakeTool{name: "Glob", out: "local-glob"}
		out, err := NewExecutor(Options{Router: newRouter(t, local)}).Execute(context.Background(), &pipeline.Call{
			Name: "Glob", Tool: tool, Args: map[string]any{"pattern": "*.go"},
		})
		if err != nil || out != "local-glob" || tool.calls != 1 {
			t.Fatalf("out = %v, err = %v, calls = %d", out, err, tool.calls)
		}
		if local.execCount() != 0 {
			t.Fatalf("local backend should not be queried")
		}
	})

	edgeWith := func(stdout string) *fakeEdgeBackend {
		edge := newEdgeBackend("edge:a")
		edge.workspace = "/ws"
		edge.execFn = func(context.Context, execution.ExecRequest) (execution.ExecResult, error) {
			return execution.ExecResult{Stdout: []byte(stdout)}, nil
		}
		edge.readFn = func(_ context.Context, _ string, _ int64, _ int) ([]byte, bool, error) {
			return []byte("hello\n"), false, nil
		}
		return edge
	}

	tests := []struct {
		name string
		tool string
		args map[string]any
		want string
	}{
		{"glob", "Glob", map[string]any{"pattern": "**/*.go"}, "sub/a.go"},
		{"grep", "Grep", map[string]any{"pattern": "hello", "output_mode": "count"}, "a.txt:1"},
	}
	for _, tt := range tests {
		t.Run("edge "+tt.name, func(t *testing.T) {
			edge := edgeWith("sub/a.go\x00a.txt\x00")
			r := newRouter(t, edge)
			if err := r.Bind("s1", "edge:a"); err != nil {
				t.Fatal(err)
			}
			tool := &fakeTool{name: tt.tool}
			out, err := NewExecutor(Options{Router: r}).Execute(context.Background(), &pipeline.Call{
				Name: tt.tool, SessionID: "s1", Tool: tool, Args: tt.args,
			})
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			if !strings.Contains(out.(string), tt.want) {
				t.Fatalf("output = %q, want %q", out, tt.want)
			}
			if tool.calls != 0 || edge.execCount() != 1 {
				t.Fatalf("tool = %d, exec = %d; want remote search", tool.calls, edge.execCount())
			}
		})
	}

	t.Run("selection error fails closed", func(t *testing.T) {
		r := execution.NewRouter()
		r.SetResolver(func(context.Context, string) (execution.Backend, error) {
			return nil, errors.New("offline")
		})
		tool := &fakeTool{name: "Grep", out: "local-grep"}
		_, err := NewExecutor(Options{Router: r}).Execute(context.Background(), &pipeline.Call{
			Name: "Grep", Tool: tool, Args: map[string]any{"pattern": "x"},
		})
		if err == nil || !strings.Contains(err.Error(), "offline") {
			t.Fatalf("err = %v, want selection error", err)
		}
		if tool.calls != 0 {
			t.Fatalf("search tool must not fall back to local, calls = %d", tool.calls)
		}
	})
}

func TestCommandArgHelpers(t *testing.T) {
	if _, ok := commandArg(nil); ok {
		t.Fatal("nil args should not yield a command")
	}
	if got, ok := commandArg(map[string]any{"command": "ls"}); !ok || got != "ls" {
		t.Fatalf("commandArg = %q,%v", got, ok)
	}

	cases := []struct {
		name string
		args map[string]any
		want map[string]bool
	}{
		{
			name: "background bool true",
			args: map[string]any{"run_in_background": true},
			want: map[string]bool{"backgroundRequested": true, "backgroundArgPresent": true},
		},
		{
			name: "background bool false",
			args: map[string]any{"run_in_background": false},
			want: map[string]bool{"backgroundRequested": false, "backgroundArgPresent": false},
		},
		{
			name: "background malformed",
			args: map[string]any{"background": "yes"},
			want: map[string]bool{"backgroundRequested": false, "backgroundArgPresent": true},
		},
		{
			name: "background nil",
			args: map[string]any{"background": nil},
			want: map[string]bool{"backgroundRequested": false, "backgroundArgPresent": false},
		},
	}
	for _, tc := range cases {
		if got := backgroundRequested(tc.args); got != tc.want["backgroundRequested"] {
			t.Errorf("%s: backgroundRequested = %v", tc.name, got)
		}
		if got := backgroundArgPresent(tc.args); got != tc.want["backgroundArgPresent"] {
			t.Errorf("%s: backgroundArgPresent = %v", tc.name, got)
		}
	}

	if hasNonRoutedArgs(map[string]any{"command": "x"}) {
		t.Fatal("plain command should be routable")
	}
	if !hasNonRoutedArgs(map[string]any{"dir": "."}) {
		t.Fatal("dir should be non-routed on local")
	}
	if _, ok := unsupportedEdgeArg(map[string]any{"dir": "."}); ok {
		t.Fatal("dir is supported on edge")
	}
	if key, ok := unsupportedEdgeArg(map[string]any{"stdin": "x"}); !ok || key != "stdin" {
		t.Fatalf("unsupportedEdgeArg = %q,%v", key, ok)
	}
}

func TestDeviceArg(t *testing.T) {
	tests := []struct {
		name string
		args map[string]any
		want string
		ok   bool
	}{
		{"nil args", nil, "", true},
		{"missing", map[string]any{}, "", true},
		{"nil value", map[string]any{"device": nil}, "", true},
		{"trimmed", map[string]any{"device": "  a  "}, "a", true},
		{"non-string", map[string]any{"device": 1}, "", false},
	}
	for _, tt := range tests {
		got, ok := deviceArg(tt.args)
		if got != tt.want || ok != tt.ok {
			t.Errorf("%s: deviceArg = %q,%v; want %q,%v", tt.name, got, ok, tt.want, tt.ok)
		}
	}
}

func TestCommandTimeoutArg(t *testing.T) {
	tests := []struct {
		name string
		raw  any
		want time.Duration
		ok   bool
	}{
		{"missing", nil, 0, true},
		{"int", 5, 5 * time.Second, true},
		{"int32", int32(5), 5 * time.Second, true},
		{"int64", int64(5), 5 * time.Second, true},
		{"uint", uint(5), 5 * time.Second, true},
		{"float64", 2.5, 2500 * time.Millisecond, true},
		{"float32", float32(1.5), 1500 * time.Millisecond, true},
		{"json.Number", json.Number("3"), 3 * time.Second, true},
		{"bad json.Number", json.Number("nope"), 0, false},
		{"string", "5", 0, false},
		{"negative", -1, 0, false},
		{"clamped", 601, executionMaxTimeout, true},
		{"at max", 600, executionMaxTimeout, true},
	}
	for _, tt := range tests {
		args := map[string]any{}
		if tt.raw != nil {
			args["timeout"] = tt.raw
		}
		got, ok := commandTimeoutArg(args)
		if got != tt.want || ok != tt.ok {
			t.Errorf("%s: commandTimeoutArg = %v,%v; want %v,%v", tt.name, got, ok, tt.want, tt.ok)
		}
	}
}

func TestDirArg(t *testing.T) {
	if got, ok := dirArg(nil); got != "" || !ok {
		t.Fatalf("nil args = %q,%v", got, ok)
	}
	if got, ok := dirArg(map[string]any{"dir": "sub"}); got != "sub" || !ok {
		t.Fatalf("dir = %q,%v", got, ok)
	}
	if _, ok := dirArg(map[string]any{"dir": 3}); ok {
		t.Fatal("non-string dir should be invalid")
	}
}
