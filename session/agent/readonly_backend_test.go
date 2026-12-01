package agent

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/subagent/manager"
	"github.com/xichan96/cortex/agent/types"
	agentutils "github.com/xichan96/cortex/agent/utils"
	"github.com/xichan96/cortex/session/permission"
)

type rulesFactory struct {
	*mockFactory
	parent permission.Ruleset
}

func (f *rulesFactory) GetParentRuleset() permission.Ruleset { return f.parent }

func TestNewReadonlyBackendRequiresFactory(t *testing.T) {
	if _, err := NewReadonlyBackend(nil, nil, 0); !errors.Is(err, manager.ErrNilBackend) {
		t.Fatalf("err = %v, want ErrNilBackend", err)
	}
}

func TestReadonlyFactoryNarrowsParentRuleset(t *testing.T) {
	parent := agentutils.PermFromAllowDenyAsk(nil, nil, []string{
		"Read", "Glob", "Grep", "WebFetch", "WebSearch", "skill",
	})
	factory := &readonlyFactory{
		factory:       &rulesFactory{parent: parent},
		readonlyTools: []string{"Read"},
	}
	eval := agentutils.NewPermEvaluator(factory.GetParentRuleset())
	if got := eval.Evaluate("Read", nil); got != agentutils.PermActionAllow {
		t.Fatalf("Read = %q, want allow", got)
	}
	for _, name := range []string{"Grep", "skill", "Write"} {
		if got := eval.Evaluate(name, nil); got != agentutils.PermActionDeny {
			t.Fatalf("%s = %q, want deny", name, got)
		}
	}
}

func TestNewReadonlyBackendBuildsSyncTool(t *testing.T) {
	backend, err := NewReadonlyBackend(&rulesFactory{
		mockFactory: &mockFactory{
			agents: map[string]*Info{
				"general": {Name: "general", Mode: ModeSubagent},
			},
		},
	}, []string{"Read"}, 0)
	if err != nil {
		t.Fatalf("NewReadonlyBackend: %v", err)
	}
	tool := backend.SyncTool("session-1")
	if tool == nil || tool.Name() != "delegate_to_agent" {
		t.Fatalf("SyncTool = %+v", tool)
	}
	if got := tool.Metadata().Extra["no_cache"]; got != true {
		t.Fatalf("no_cache = %v, want true", got)
	}

	// Unknown agent propagates the lookup error from the underlying manager.
	if _, err := backend.ExecuteWithSession(context.Background(), "", "missing", "task"); err == nil {
		t.Fatal("unknown agent must return an error")
	}

	backend.CloseSession("session-1")
	backend.Close()
}

func TestManagerResultFromSession(t *testing.T) {
	files := []string{"a.go"}
	res := managerResultFromSession(&Result{
		Output:       "child output",
		Duration:     1500 * time.Millisecond,
		Iterations:   3,
		FilesChanged: files,
		Usage:        types.Usage{TotalTokens: 9},
	})
	if res == nil {
		t.Fatal("managerResultFromSession returned nil")
	}
	if res.Output != "child output" || res.Status != manager.StatusCompleted ||
		res.DurationMS != 1500 || res.Iterations != 3 || res.Usage.TotalTokens != 9 {
		t.Fatalf("result = %+v", res)
	}
	files[0] = "mutated.go"
	if res.FilesChanged[0] != "a.go" {
		t.Fatalf("FilesChanged aliased session result: %v", res.FilesChanged)
	}

	errRes := managerResultFromSession(&Result{Error: errors.New("boom")})
	if errRes.Status != manager.StatusError || !strings.Contains(errRes.Error, "boom") {
		t.Fatalf("error result = %+v", errRes)
	}

	if managerResultFromSession(nil) != nil {
		t.Fatal("nil session result must stay nil")
	}
}

func TestReadonlyBackendNilSafe(t *testing.T) {
	var backend *readonlyBackend
	if res, err := backend.ExecuteWithSession(context.Background(), "", "a", "x"); res != nil || err != nil {
		t.Fatalf("nil backend = (%v, %v)", res, err)
	}
	if backend.SyncTool("s") != nil {
		t.Fatal("nil backend SyncTool must be nil")
	}
	backend.Close()
	backend.CloseSession("s")
}
