package dino

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/xichan96/cortex/agent/pipeline"
	"github.com/xichan96/cortex/agent/types"
)

// largeOutputTool always returns a fixed, oversized string.
type largeOutputTool struct {
	name   string
	output string
	calls  int
}

func (t *largeOutputTool) Name() string                   { return t.name }
func (t *largeOutputTool) Description() string            { return "large output test tool" }
func (t *largeOutputTool) Schema() map[string]interface{} { return map[string]interface{}{} }
func (t *largeOutputTool) Metadata() types.ToolMetadata   { return types.ToolMetadata{} }
func (t *largeOutputTool) Execute(context.Context, map[string]interface{}) (interface{}, error) {
	t.calls++
	return t.output, nil
}

func newToolPipelineHookFactory(t *testing.T, mutate func(*Config)) *dinoFactory {
	t.Helper()
	cfg := getTestConfig()
	cfg.ToolPipeline.Enabled = true
	if mutate != nil {
		mutate(cfg)
	}
	raw, err := NewDinoFactory(cfg)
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

// TestToolPipelineInjectedExecutor proves Config.ToolPipeline.Executor reaches
// pipeline.New: the injected executor replaces ToolExecutor and the tool itself
// never runs.
func TestToolPipelineInjectedExecutor(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	df := newToolPipelineHookFactory(t, func(cfg *Config) {
		cfg.ToolPipeline.Executor = pipeline.ExecutorFunc(func(_ context.Context, c *pipeline.Call) (any, error) {
			mu.Lock()
			seen = append(seen, c.Name)
			mu.Unlock()
			return "from-injected-executor", nil
		})
	})

	tool := &countingPipeTool{name: "hooked_tool"}
	res, err := df.GetToolPipeline().ExecuteOne(context.Background(), &pipeline.Call{
		ID: "c1", Name: tool.name, Tool: tool,
	})
	if err != nil {
		t.Fatalf("ExecuteOne: %v", err)
	}
	if res.IsError {
		t.Fatalf("result is an error: %s", res.Text())
	}
	if got := res.Text(); got != "from-injected-executor" {
		t.Fatalf("result = %q, want the injected executor's output", got)
	}
	if tool.CallCount() != 0 {
		t.Fatalf("tool executed %d times, want 0 with an injected executor", tool.CallCount())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 1 || seen[0] != "hooked_tool" {
		t.Fatalf("injected executor saw %v, want [hooked_tool]", seen)
	}
}

// TestToolPipelineInjectedSpillWriter proves Config.ToolPipeline.SpillWriter
// reaches pipeline.New: far-over-budget output is spilled and the model sees a
// path hint instead of the body.
func TestToolPipelineInjectedSpillWriter(t *testing.T) {
	var mu sync.Mutex
	var spilled []string
	// Keep the budget large enough for the path hint to survive truncation
	// but well below output/8 (the spill threshold).
	output := strings.Repeat("x", 4000)
	df := newToolPipelineHookFactory(t, func(cfg *Config) {
		cfg.ToolPipeline.TruncationMaxBytes = 200
		cfg.ToolPipeline.SpillWriter = pipeline.SpillWriterFunc(func(_ context.Context, _ *pipeline.Call, content string) (string, error) {
			mu.Lock()
			spilled = append(spilled, content)
			mu.Unlock()
			return "/tmp/spill-test.txt", nil
		})
	})

	tool := &largeOutputTool{name: "big_output", output: output}
	res, err := df.GetToolPipeline().ExecuteOne(context.Background(), &pipeline.Call{
		ID: "c2", Name: tool.name, Tool: tool,
	})
	if err != nil {
		t.Fatalf("ExecuteOne: %v", err)
	}
	mu.Lock()
	calls := len(spilled)
	mu.Unlock()
	if calls != 1 {
		t.Fatalf("spill writer calls = %d, want 1", calls)
	}
	if text := res.Text(); !strings.Contains(text, "/tmp/spill-test.txt") {
		t.Fatalf("result = %q, want the spill path hint", text)
	}
	if tool.calls != 1 {
		t.Fatalf("tool calls = %d, want 1", tool.calls)
	}
}

// TestToolPipelineInjectedEventSink proves Config.ToolPipeline.EventSink
// reaches pipeline.New and observes the start/end lifecycle pair.
func TestToolPipelineInjectedEventSink(t *testing.T) {
	var mu sync.Mutex
	var events []pipeline.Event
	df := newToolPipelineHookFactory(t, func(cfg *Config) {
		cfg.ToolPipeline.EventSink = pipeline.EventSinkFunc(func(_ context.Context, ev pipeline.Event) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		})
	})

	tool := &countingPipeTool{name: "observed_tool"}
	if _, err := df.GetToolPipeline().ExecuteOne(context.Background(), &pipeline.Call{
		ID: "c3", Name: tool.name, Tool: tool, SessionID: "sess-events",
	}); err != nil {
		t.Fatalf("ExecuteOne: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(events) != 2 {
		t.Fatalf("events = %+v, want a start/end pair", events)
	}
	if events[0].Type != pipeline.EventToolExecutionStart || events[1].Type != pipeline.EventToolExecutionEnd {
		t.Fatalf("event types = [%s %s], want [%s %s]",
			events[0].Type, events[1].Type,
			pipeline.EventToolExecutionStart, pipeline.EventToolExecutionEnd)
	}
	for _, ev := range events {
		if ev.Name != tool.name || ev.SessionID != "sess-events" {
			t.Fatalf("event = %+v, want name=%s session=sess-events", ev, tool.name)
		}
	}
	if tool.CallCount() != 1 {
		t.Fatalf("tool calls = %d, want 1", tool.CallCount())
	}
}

// TestToolPipelineNilHooksKeepDefaults pins the nil contract: an enabled
// pipeline with no injected hooks still uses the default executor.
func TestToolPipelineNilHooksKeepDefaults(t *testing.T) {
	df := newToolPipelineHookFactory(t, nil)
	tool := &countingPipeTool{name: "default_executor_tool"}
	res, err := df.GetToolPipeline().ExecuteOne(context.Background(), &pipeline.Call{
		ID: "c4", Name: tool.name, Tool: tool,
	})
	if err != nil {
		t.Fatalf("ExecuteOne: %v", err)
	}
	if res.IsError {
		t.Fatalf("result is an error: %s", res.Text())
	}
	if got := res.Text(); got != "executed" {
		t.Fatalf("result = %q, want the tool's own output", got)
	}
	if tool.CallCount() != 1 {
		t.Fatalf("tool calls = %d, want 1 via the default executor", tool.CallCount())
	}
}
