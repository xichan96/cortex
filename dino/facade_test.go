package dino

import (
	"context"
	"testing"

	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/dino/client"
	"github.com/xichan96/cortex/dino/config"
	"github.com/xichan96/cortex/dino/policy"
)

// Compile-time proof that the root facade aliases the subpackage types instead
// of redefining them. If a future refactor drops an alias, this fails to build.
var (
	_ client.DinoFactory   = DinoFactory(nil)
	_ *config.Config       = (*Config)(nil)
	_ policy.CommandPolicy = CommandPolicy(nil)
)

type facadeProvider struct{}

func (facadeProvider) Chat(context.Context, []types.Message) (types.Message, error) {
	return types.Message{Role: "assistant", Content: "ok"}, nil
}

func (facadeProvider) ChatStream(context.Context, []types.Message) (<-chan types.StreamMessage, error) {
	ch := make(chan types.StreamMessage)
	close(ch)
	return ch, nil
}

func (facadeProvider) ChatWithTools(context.Context, []types.Message, []types.Tool) (types.Message, error) {
	return types.Message{Role: "assistant", Content: "ok"}, nil
}

func (facadeProvider) ChatWithToolsStream(context.Context, []types.Message, []types.Tool) (<-chan types.StreamMessage, error) {
	ch := make(chan types.StreamMessage)
	close(ch)
	return ch, nil
}

func (facadeProvider) GetModelName() string { return "facade-test" }

func (facadeProvider) GetModelMetadata() types.ModelMetadata {
	return types.ModelMetadata{Name: "facade-test"}
}

// TestFacadeBuildsFactory exercises the historical dino entry points through
// the facade: DefaultConfig -> RegisterLLMProvider -> NewDinoFactory ->
// CreateSession, plus the lightweight constructors hosts import.
func TestFacadeBuildsFactory(t *testing.T) {
	const providerName = "facade-test-provider"
	RegisterLLMProvider(providerName, func(*Config) (types.LLMProvider, error) {
		return facadeProvider{}, nil
	})

	cfg := DefaultConfig()
	cfg.Provider.Type = providerName
	cfg.DefaultModel = "facade-test-model"

	f, err := NewDinoFactory(cfg)
	if err != nil {
		t.Fatalf("NewDinoFactory via facade: %v", err)
	}
	defer func() {
		if err := f.Shutdown(context.Background()); err != nil {
			t.Errorf("Shutdown: %v", err)
		}
	}()

	sess, err := f.CreateSession(context.Background(), "facade-session")
	if err != nil {
		t.Fatalf("CreateSession via facade: %v", err)
	}
	if sess == nil {
		t.Fatal("CreateSession returned nil session")
	}
	if got := f.GetSession("facade-session"); got != sess {
		t.Fatalf("GetSession = %p, want %p", got, sess)
	}
}

// TestFacadeValueSurfaces guards the constants/constructors that are easy to
// drop during a package split: event names, budget, approvals and sandbox
// wrappers must still be reachable from the root package.
func TestFacadeValueSurfaces(t *testing.T) {
	if EventTypeMessage == "" || EventSourceUser == "" {
		t.Fatal("event constants not forwarded")
	}
	if EventTypeMessage != client.EventTypeMessage {
		t.Fatalf("EventTypeMessage = %q, want %q", EventTypeMessage, client.EventTypeMessage)
	}
	if NewBudget(&BudgetConfig{}) == nil {
		t.Fatal("NewBudget returned nil")
	}
	if NewApprovalStore(0) == nil {
		t.Fatal("NewApprovalStore returned nil")
	}
	if _, ok := WrapToolWithSandbox(nil, nil); ok {
		t.Fatal("WrapToolWithSandbox(nil, nil) must not report a wrapper")
	}
}
