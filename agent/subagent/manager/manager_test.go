package manager

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/types"
	agentutils "github.com/xichan96/cortex/agent/utils"
	dinoagent "github.com/xichan96/cortex/dino/agent"
)

type fakeFactory struct {
	agents map[string]*dinoagent.Info
	parent agentutils.PermRuleset
	tools  []types.Tool
	llm    types.LLMProvider
}

func (f *fakeFactory) GetLLMProvider() types.LLMProvider { return f.llm }

func (f *fakeFactory) GetTools() []types.Tool { return f.tools }

func (f *fakeFactory) GetAgent(name string) (*dinoagent.Info, bool) {
	info, ok := f.agents[name]
	return info, ok
}

func (f *fakeFactory) GetParentRuleset() agentutils.PermRuleset { return f.parent }

// baseOnlyFactory 只实现 manager.Factory，不暴露 GetAgent/GetParentRuleset。
type baseOnlyFactory struct{}

func (baseOnlyFactory) GetLLMProvider() types.LLMProvider { return nil }

func (baseOnlyFactory) GetTools() []types.Tool { return nil }

func TestNewRequiresFactory(t *testing.T) {
	if _, err := New(nil, Config{}); !errors.Is(err, ErrNilFactory) {
		t.Fatalf("nil factory error = %v, want ErrNilFactory", err)
	}
}

func TestNewRequiresCapabilities(t *testing.T) {
	if _, err := New(baseOnlyFactory{}, Config{}); !errors.Is(err, ErrMissingCapabilities) {
		t.Fatalf("base-only factory error = %v, want ErrMissingCapabilities", err)
	}
}

func TestNewBuildsReadonlyManager(t *testing.T) {
	factory := &fakeFactory{
		agents: map[string]*dinoagent.Info{
			"general": {Name: "general", Mode: dinoagent.ModeSubagent},
		},
		parent: agentutils.PermFromAllowDenyAsk(nil, nil, []string{
			"Read", "Glob", "Grep", "WebFetch", "WebSearch", "skill",
		}),
	}

	m, err := New(factory, Config{ReadonlyTools: []string{"Read", "Grep"}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(m.Close)

	if got := m.ReadonlyTools(); !equalStrings(got, []string{"Read", "Grep"}) {
		t.Fatalf("ReadonlyTools = %v", got)
	}

	tool := m.SyncTool("session-1")
	if tool == nil {
		t.Fatal("SyncTool returned nil")
	}
	if got := tool.Name(); got != "delegate_to_agent" {
		t.Fatalf("sync tool name = %q", got)
	}
	if got := tool.Metadata().Extra["no_cache"]; got != true {
		t.Fatalf("sync tool no_cache = %v, want true", got)
	}
}

func TestNewDefaultsToDefaultReadonlyTools(t *testing.T) {
	m, err := New(&fakeFactory{}, Config{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(m.Close)
	if got := m.ReadonlyTools(); !equalStrings(got, DefaultReadonlyTools) {
		t.Fatalf("default ReadonlyTools = %v, want %v", got, DefaultReadonlyTools)
	}
}

func TestReadonlyFactoryNarrowsParentRuleset(t *testing.T) {
	caps := &fakeFactory{
		parent: agentutils.PermFromAllowDenyAsk(nil, nil, []string{
			"Read", "Glob", "Grep", "WebFetch", "WebSearch", "skill",
		}),
	}
	factory := &readonlyFactory{
		factory:       caps,
		caps:          caps,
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

func TestFromDinoResult(t *testing.T) {
	files := []string{"a.go"}
	res := fromDinoResult(&dinoagent.Result{
		Output:       "child output",
		Duration:     1500 * time.Millisecond,
		Iterations:   3,
		FilesChanged: files,
		Usage:        types.Usage{TotalTokens: 9},
	})
	if res == nil {
		t.Fatal("fromDinoResult returned nil")
	}
	if res.Output != "child output" || res.Status != StatusCompleted ||
		res.DurationMS != 1500 || res.Iterations != 3 || res.Usage.TotalTokens != 9 {
		t.Fatalf("result = %+v", res)
	}
	files[0] = "mutated.go"
	if res.FilesChanged[0] != "a.go" {
		t.Fatalf("FilesChanged aliased dino result: %v", res.FilesChanged)
	}

	errRes := fromDinoResult(&dinoagent.Result{Error: errors.New("boom")})
	if errRes.Status != StatusError || !strings.Contains(errRes.Error, "boom") {
		t.Fatalf("error result = %+v", errRes)
	}

	if fromDinoResult(nil) != nil {
		t.Fatal("nil dino result must stay nil")
	}
}

func TestNilManagerIsSafe(t *testing.T) {
	var m *Manager
	if m.ReadonlyTools() != nil {
		t.Fatal("nil manager ReadonlyTools must be nil")
	}
	if m.SyncTool("s") != nil {
		t.Fatal("nil manager SyncTool must be nil")
	}
	res, err := m.ExecuteWithSession(nil, "s", "general", "task")
	if res != nil || err != nil {
		t.Fatalf("nil manager ExecuteWithSession = (%v, %v)", res, err)
	}
	m.Close()
	m.CloseSession("s")
}
