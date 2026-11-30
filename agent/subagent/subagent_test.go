package subagent

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/xichan96/cortex/agent/subagent/manager"
	"github.com/xichan96/cortex/agent/types"
	agentutils "github.com/xichan96/cortex/agent/utils"
	dinoagent "github.com/xichan96/cortex/dino/agent"
)

type factoryOnly struct{}

func (factoryOnly) GetLLMProvider() types.LLMProvider { return nil }

func (factoryOnly) GetTools() []types.Tool { return nil }

type capFactory struct {
	factoryOnly
	parent agentutils.PermRuleset
}

func (f capFactory) GetAgent(name string) (*dinoagent.Info, bool) {
	if name != "general" {
		return nil, false
	}
	return &dinoagent.Info{Name: "general", Mode: dinoagent.ModeSubagent}, true
}

func (f capFactory) GetParentRuleset() agentutils.PermRuleset { return f.parent }

func TestNewRequiresFactoryCapabilities(t *testing.T) {
	if _, err := New(Config{}); !errors.Is(err, manager.ErrNilFactory) {
		t.Fatalf("nil factory error = %v", err)
	}
	if _, err := New(Config{Factory: factoryOnly{}}); !errors.Is(err, manager.ErrMissingCapabilities) {
		t.Fatalf("factory-only error = %v", err)
	}
}

func TestToolAndLifecycle(t *testing.T) {
	parent := agentutils.PermFromAllowDenyAsk(nil, nil, []string{
		"Read", "Glob", "Grep", "WebFetch", "WebSearch",
	})
	sa, err := New(Config{
		Factory:       capFactory{parent: parent},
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
}

func TestSessionContextIsWired(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sa, err := New(Config{
		Factory: capFactory{},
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
