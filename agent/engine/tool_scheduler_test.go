package engine

import (
	"context"
	"testing"

	"github.com/xichan96/cortex/agent/types"
)

type schedulerTestTool struct {
	name string
	safe bool
	meta types.ToolMetadata
}

func (t *schedulerTestTool) Name() string                   { return t.name }
func (t *schedulerTestTool) Description() string            { return t.name }
func (t *schedulerTestTool) Schema() map[string]interface{} { return nil }
func (t *schedulerTestTool) Metadata() types.ToolMetadata   { return t.meta }
func (t *schedulerTestTool) Execute(context.Context, map[string]interface{}) (interface{}, error) {
	return nil, nil
}
func (t *schedulerTestTool) IsConcurrencySafe(map[string]interface{}) bool { return t.safe }

func TestLayerParallelismLimit(t *testing.T) {
	safeTool := &schedulerTestTool{name: "read", safe: true}
	barrierTool := &schedulerTestTool{name: "write", safe: false}
	tools := []types.Tool{safeTool, barrierTool}
	calls := []types.ToolCall{
		{ID: "1", Function: types.ToolFunction{Name: "read"}},
		{ID: "2", Function: types.ToolFunction{Name: "write"}},
	}

	if got := layerParallelismLimit(tools, calls, []bool{true, true}, []int{0, 1}, 4); got != 1 {
		t.Fatalf("layer with a barrier: got %d, want 1", got)
	}
	if got := layerParallelismLimit(tools, calls, []bool{true, true}, []int{0}, 4); got != 4 {
		t.Fatalf("read-only layer: got %d, want 4", got)
	}
	// Missing tools are skipped: an unresolved mutating call is not a barrier.
	if got := layerParallelismLimit(tools, calls, []bool{false, false}, []int{1}, 4); got != 4 {
		t.Fatalf("missing tool layer: got %d, want 4", got)
	}
}

func TestToolNoCache(t *testing.T) {
	withCache := &schedulerTestTool{name: "cached"}
	noCache := &schedulerTestTool{name: "uncached", meta: types.ToolMetadata{
		Extra: map[string]interface{}{"no_cache": true},
	}}
	if toolNoCache(withCache) {
		t.Fatal("tool without no_cache flag reported as no_cache")
	}
	if !toolNoCache(noCache) {
		t.Fatal("tool with no_cache flag not reported")
	}
}

func TestNormalizeToolArgs(t *testing.T) {
	got := normalizeToolArgs(nil)
	if got == nil || len(got) != 0 {
		t.Fatalf("nil args = %v, want empty non-nil map", got)
	}
	args := map[string]interface{}{"a": 1}
	if got := normalizeToolArgs(args); len(got) != 1 || got["a"] != 1 {
		t.Fatalf("args changed: %v", got)
	}
}
