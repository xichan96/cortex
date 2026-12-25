package engine

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/pipeline"
	"github.com/xichan96/cortex/agent/types"
	corterrors "github.com/xichan96/cortex/pkg/errors"
)

type pipelineFakeTool struct {
	name  string
	calls atomic.Int32
	exec  func(ctx context.Context, input map[string]interface{}) (interface{}, error)
}

func (t *pipelineFakeTool) Name() string        { return t.name }
func (t *pipelineFakeTool) Description() string { return "fake tool for pipeline integration" }
func (t *pipelineFakeTool) Schema() map[string]interface{} {
	return map[string]interface{}{"type": "object", "properties": map[string]interface{}{}}
}
func (t *pipelineFakeTool) Execute(ctx context.Context, input map[string]interface{}) (interface{}, error) {
	t.calls.Add(1)
	return t.exec(ctx, input)
}
func (t *pipelineFakeTool) Metadata() types.ToolMetadata { return types.ToolMetadata{} }

func TestExecuteToolCallWithTimeout_PipelineSuccess(t *testing.T) {
	tool := &pipelineFakeTool{
		name: "demo",
		exec: func(context.Context, map[string]interface{}) (interface{}, error) {
			return "pipeline-ok", nil
		},
	}

	var mu sync.Mutex
	var events []pipeline.Event
	p := pipeline.New(pipeline.Config{
		Authorizer: pipeline.AllowAllAuthorizer{},
		EventSink: pipeline.EventSinkFunc(func(_ context.Context, ev pipeline.Event) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		}),
	})

	ae := newTestEngineWith(t, nil, Options{ToolPipeline: p})

	got, err := ae.executeToolCallWithTimeout(context.Background(), tool, "call-42", map[string]interface{}{}, time.Second)
	if err != nil {
		t.Fatalf("executeToolCallWithTimeout: %v", err)
	}
	if got != "pipeline-ok" {
		t.Fatalf("result = %v, want pipeline-ok", got)
	}
	if tool.calls.Load() != 1 {
		t.Fatalf("tool calls = %d, want 1", tool.calls.Load())
	}

	mu.Lock()
	defer mu.Unlock()
	var sawStart, sawEnd bool
	for _, ev := range events {
		if ev.CallID != "call-42" {
			continue
		}
		switch ev.Type {
		case pipeline.EventToolExecutionStart:
			sawStart = true
		case pipeline.EventToolExecutionEnd:
			sawEnd = true
			if ev.IsError {
				t.Errorf("end event marked error: %+v", ev)
			}
		}
	}
	if !sawStart || !sawEnd {
		t.Fatalf("events = %+v, want start and end for call-42", events)
	}
}

func TestExecuteToolCallWithTimeout_PipelineDeny(t *testing.T) {
	tool := &pipelineFakeTool{
		name: "dangerous",
		exec: func(context.Context, map[string]interface{}) (interface{}, error) {
			return "should not run", nil
		},
	}
	p := pipeline.New(pipeline.Config{
		Authorizer: pipeline.DenyAllAuthorizer{Reason: "blocked by test"},
	})
	ae := newTestEngineWith(t, nil, Options{ToolPipeline: p})

	got, err := ae.executeToolCallWithTimeout(context.Background(), tool, "call-deny", map[string]interface{}{}, time.Second)
	if err != nil {
		t.Fatalf("denied call must be a recoverable observation, got error: %v", err)
	}
	if tool.calls.Load() != 0 {
		t.Fatalf("tool calls = %d, want 0", tool.calls.Load())
	}
	obs, ok := got.(map[string]interface{})
	if !ok {
		t.Fatalf("result = %T (%v), want map observation", got, got)
	}
	if obs["ok"] != false {
		t.Fatalf("observation = %+v, want ok=false", obs)
	}
	if msg, _ := obs["error"].(string); msg == "" {
		t.Fatalf("observation = %+v, want a non-empty error message", obs)
	}
}

func TestExecuteToolCallWithTimeout_PipelineFatalPropagates(t *testing.T) {
	tool := &pipelineFakeTool{
		name: "fatal",
		exec: func(context.Context, map[string]interface{}) (interface{}, error) {
			return nil, &types.FatalToolError{Reason: "fatal test error"}
		},
	}
	p := pipeline.New(pipeline.Config{Authorizer: pipeline.AllowAllAuthorizer{}})
	ae := newTestEngineWith(t, nil, Options{ToolPipeline: p})

	_, err := ae.executeToolCallWithTimeout(context.Background(), tool, "call-fatal", map[string]interface{}{}, time.Second)
	if err == nil {
		t.Fatal("fatal tool error must propagate")
	}
	if !types.IsFatalToolError(err) {
		t.Fatalf("err = %v, want FatalToolErrorKind", err)
	}
}

func TestExecuteToolCallWithTimeout_PipelineApprovalWaitExcludedFromToolTimeout(t *testing.T) {
	tool := &pipelineFakeTool{
		name: "edit",
		exec: func(context.Context, map[string]interface{}) (interface{}, error) {
			return "edited", nil
		},
	}
	auth := pipeline.AuthorizerFunc(func(ctx context.Context, _ *pipeline.Call) (pipeline.Decision, error) {
		select {
		case <-time.After(80 * time.Millisecond):
			return pipeline.Continue(), nil
		case <-ctx.Done():
			return pipeline.Decision{}, ctx.Err()
		}
	})
	p := pipeline.New(pipeline.Config{Authorizer: auth})
	ae := newTestEngineWith(t, nil, Options{ToolPipeline: p})

	got, err := ae.executeToolCallWithTimeout(context.Background(), tool, "call-approval", map[string]interface{}{}, 30*time.Millisecond)
	if err != nil {
		t.Fatalf("approval wait must not consume the tool timeout: %v", err)
	}
	if got != "edited" {
		t.Fatalf("result = %v, want edited", got)
	}
	if tool.calls.Load() != 1 {
		t.Fatalf("tool calls = %d, want 1", tool.calls.Load())
	}
}

func TestExecuteToolCallWithTimeout_PipelineTimeoutStillEnforced(t *testing.T) {
	tool := &pipelineFakeTool{
		name: "slow",
		exec: func(ctx context.Context, _ map[string]interface{}) (interface{}, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		},
	}
	p := pipeline.New(pipeline.Config{Authorizer: pipeline.AllowAllAuthorizer{}})
	ae := newTestEngineWith(t, nil, Options{ToolPipeline: p})

	start := time.Now()
	got, err := ae.executeToolCallWithTimeout(context.Background(), tool, "call-slow", map[string]interface{}{}, 30*time.Millisecond)
	if err == nil {
		t.Fatalf("expected tool timeout error, got %v", got)
	}
	if !errors.Is(err, corterrors.EC_TOOL_EXECUTION_TIMEOUT) {
		t.Fatalf("err = %v, want EC_TOOL_EXECUTION_TIMEOUT", err)
	}
	if time.Since(start) > time.Second {
		t.Fatalf("timeout took too long: %v", time.Since(start))
	}
}

func TestExecuteToolCallWithTimeout_LegacyWithoutPipeline(t *testing.T) {
	tool := &pipelineFakeTool{
		name: "legacy",
		exec: func(context.Context, map[string]interface{}) (interface{}, error) {
			return "legacy-ok", nil
		},
	}
	ae := newTestEngine(t, nil, types.NewAgentConfig())

	got, err := ae.executeToolCallWithTimeout(context.Background(), tool, "call-legacy", map[string]interface{}{}, time.Second)
	if err != nil {
		t.Fatalf("legacy execution: %v", err)
	}
	if got != "legacy-ok" {
		t.Fatalf("result = %v, want legacy-ok", got)
	}
	if tool.calls.Load() != 1 {
		t.Fatalf("tool calls = %d, want 1", tool.calls.Load())
	}
}
