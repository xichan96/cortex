package subagent

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/xichan96/cortex/agent/subagent/manager"
	"github.com/xichan96/cortex/agent/types"
)

type stubTool struct {
	name   string
	result interface{}
	err    error
}

func (t stubTool) Name() string                   { return t.name }
func (t stubTool) Description() string            { return "delegate" }
func (t stubTool) Schema() map[string]interface{} { return nil }
func (t stubTool) Metadata() types.ToolMetadata   { return types.ToolMetadata{} }

func (t stubTool) Execute(context.Context, map[string]interface{}) (interface{}, error) {
	return t.result, t.err
}

type fakeBackend struct {
	tool       types.Tool
	closed     int
	sessClosed []string
}

func (b *fakeBackend) ExecuteWithSession(
	context.Context, string, string, string,
) (*manager.Result, error) {
	return &manager.Result{Output: "ok", Status: manager.StatusCompleted}, nil
}

func (b *fakeBackend) SyncTool(string) types.Tool { return b.tool }
func (b *fakeBackend) Close()                     { b.closed++ }
func (b *fakeBackend) CloseSession(sessionID string) {
	b.sessClosed = append(b.sessClosed, sessionID)
}

func TestNewRequiresBackend(t *testing.T) {
	if _, err := New(Config{}); !errors.Is(err, manager.ErrNilBackend) {
		t.Fatalf("nil backend error = %v", err)
	}
}

func TestToolAndLifecycle(t *testing.T) {
	backend := &fakeBackend{tool: stubTool{name: "delegate_to_agent", result: "ok"}}
	sa, err := New(Config{
		Backend:       backend,
		ReadonlyTools: []string{"Read", "Grep"},
		ToolName:      "delegate_readonly",
		ExtraHint:     "宿主提示。",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(sa.Close)

	tool := sa.Tool("session-1")
	if tool == nil {
		t.Fatal("Tool returned nil")
	}
	if got := tool.Name(); got != "delegate_readonly" {
		t.Fatalf("tool name = %q", got)
	}
	desc := tool.Description()
	for _, want := range []string{"Read、Grep", "宿主提示。"} {
		if !strings.Contains(desc, want) {
			t.Fatalf("description missing %q:\n%s", want, desc)
		}
	}

	if tasks := sa.Tasks(); tasks == nil || tasks.MaxPerSession() != 3 {
		t.Fatalf("tasks = %+v", tasks)
	}
	if list := sa.ListTasks("session-1"); len(list) != 0 {
		t.Fatalf("empty ListTasks = %+v", list)
	}
	sa.CancelSession("session-1")
	sa.CloseSession("session-1")
	if len(backend.sessClosed) != 1 || backend.sessClosed[0] != "session-1" {
		t.Fatalf("CloseSession forwarding = %v", backend.sessClosed)
	}
}

func TestToolWrapsDelegateResult(t *testing.T) {
	const (
		wantPassthrough = iota
		wantOKFalse
		wantFatal
	)
	tests := []struct {
		name     string
		delegate stubTool
		want     int
	}{
		{
			name:     "recoverable error becomes a model-visible result",
			delegate: stubTool{name: "delegate_to_agent", err: errors.New("child failed")},
			want:     wantOKFalse,
		},
		{
			name: "fatal error passes through",
			delegate: stubTool{
				name: "delegate_to_agent",
				err:  &types.FatalToolError{Err: errors.New("bad"), Reason: "validation"},
			},
			want: wantFatal,
		},
		{
			name:     "oversized output is limited",
			delegate: stubTool{name: "delegate_to_agent", result: strings.Repeat("x", 70_000)},
			want:     wantOKFalse,
		},
		{
			name:     "small output passes through",
			delegate: stubTool{name: "delegate_to_agent", result: "done"},
			want:     wantPassthrough,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			sa, err := New(Config{
				Backend:       &fakeBackend{tool: tc.delegate},
				ReadonlyTools: []string{"Read"},
			})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			t.Cleanup(sa.Close)
			res, err := sa.Tool("s").Execute(context.Background(), map[string]interface{}{"task": "look"})
			switch tc.want {
			case wantFatal:
				if err == nil || !types.IsFatalToolError(err) {
					t.Fatalf("err = %v, want fatal passthrough", err)
				}
			case wantOKFalse:
				if err != nil {
					t.Fatalf("Execute: %v", err)
				}
				m, ok := res.(map[string]interface{})
				if !ok || m["ok"] != false {
					t.Fatalf("result = %#v, want {ok:false}", res)
				}
			default:
				if err != nil || res != "done" {
					t.Fatalf("result = %#v, err = %v, want passthrough", res, err)
				}
			}
		})
	}
}

func TestSessionContextIsWired(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sa, err := New(Config{
		Backend: &fakeBackend{tool: stubTool{name: "delegate_to_agent"}},
		SessionContext: func(string) context.Context {
			return ctx
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(sa.Close)
	if sa.Manager() == nil {
		t.Fatal("Manager returned nil")
	}
}

func TestNilSubagentIsSafe(t *testing.T) {
	var sa *Subagent
	if sa.Manager() != nil || sa.Tasks() != nil || sa.Tool("s") != nil {
		t.Fatal("nil Subagent accessors must return nil")
	}
	sa.CancelSession("s")
	sa.CloseSession("s")
	sa.Close()
	if sa.ListTasks("s") != nil {
		t.Fatal("nil Subagent ListTasks must be nil")
	}
}
