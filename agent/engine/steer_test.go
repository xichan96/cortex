package engine

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/xichan96/cortex/agent/types"
)

// steerTestProvider records the messages of every ChatWithToolsStream call and
// scripts the stream per call index.
type steerTestProvider struct {
	mu      sync.Mutex
	calls   [][]types.Message
	handler func(call int, messages []types.Message) []types.StreamMessage
}

func (p *steerTestProvider) Chat(context.Context, []types.Message) (types.Message, error) {
	return types.Message{}, nil
}

func (p *steerTestProvider) ChatStream(ctx context.Context, messages []types.Message) (<-chan types.StreamMessage, error) {
	return p.ChatWithToolsStream(ctx, messages, nil)
}

func (p *steerTestProvider) ChatWithTools(context.Context, []types.Message, []types.Tool) (types.Message, error) {
	return types.Message{}, nil
}

func (p *steerTestProvider) ChatWithToolsStream(ctx context.Context, messages []types.Message, _ []types.Tool) (<-chan types.StreamMessage, error) {
	snapshot := append([]types.Message(nil), messages...)
	p.mu.Lock()
	call := len(p.calls)
	p.calls = append(p.calls, snapshot)
	handler := p.handler
	p.mu.Unlock()

	out := []types.StreamMessage{{Type: "chunk", Content: "done"}}
	if handler != nil {
		out = handler(call, snapshot)
	}
	ch := make(chan types.StreamMessage, len(out)+1)
	go func() {
		defer close(ch)
		for _, msg := range out {
			select {
			case ch <- msg:
			case <-ctx.Done():
				return
			}
		}
	}()
	return ch, nil
}

func (p *steerTestProvider) GetModelName() string { return "steer-test-model" }

func (p *steerTestProvider) GetModelMetadata() types.ModelMetadata {
	return types.ModelMetadata{Name: "steer-test-model"}
}

func (p *steerTestProvider) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.calls)
}

func (p *steerTestProvider) messagesAt(i int) []types.Message {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls[i]
}

func collectEngineStream(t *testing.T, eng *AgentEngine, input types.AgentInput) ([]types.StreamResult, *types.AgentResult) {
	t.Helper()
	stream, err := eng.ExecuteStream(context.Background(), input, nil)
	if err != nil {
		t.Fatalf("ExecuteStream: %v", err)
	}
	var results []types.StreamResult
	var end *types.AgentResult
	for r := range stream {
		if r.Type == "error" {
			t.Fatalf("unexpected stream error: %v", r.Error)
		}
		results = append(results, r)
		if r.Type == "end" {
			end = r.Result
		}
	}
	if end == nil {
		t.Fatal("stream ended without an end result")
	}
	return results, end
}

func lastUserMessage(messages []types.Message) string {
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == "user" {
			return messages[i].Content
		}
	}
	return ""
}

// TestExecuteStream_SteerDuringToolContinuesTurn verifies that a Steer call
// made while a tool is executing is appended after the tool result and seen by
// the next LLM iteration, and that consumers receive a "steer" stream event.
func TestExecuteStream_SteerDuringToolContinuesTurn(t *testing.T) {
	provider := &steerTestProvider{}
	provider.handler = func(call int, _ []types.Message) []types.StreamMessage {
		switch call {
		case 0:
			return []types.StreamMessage{
				{Type: "chunk", Content: "working"},
				{Type: "tool_calls", ToolCalls: []types.ToolCall{{
					ID: "call-0", Type: "function",
					Function: types.ToolFunction{Name: "echo_tool", Arguments: map[string]interface{}{"round": 0}},
				}}},
			}
		case 1:
			return []types.StreamMessage{{Type: "chunk", Content: "adjusted"}}
		default:
			t.Fatalf("unexpected LLM call %d", call)
			return nil
		}
	}
	cfg := types.NewAgentConfig()
	cfg.MaxIterations = 2
	eng := newTestEngine(t, provider, cfg)

	steerErrCh := make(chan error, 1)
	addTestTool(eng, NewMockTool("echo_tool").WithExecuteFunc(func(context.Context, map[string]interface{}) (interface{}, error) {
		steerErrCh <- eng.Steer(types.NewAgentInput("change direction"))
		return "ok", nil
	}))

	results, end := collectEngineStream(t, eng, types.NewAgentInput("go"))
	if steerErr := <-steerErrCh; steerErr != nil {
		t.Fatalf("Steer during tool execution: %v", steerErr)
	}
	if got := provider.callCount(); got != 2 {
		t.Fatalf("LLM calls = %d, want 2", got)
	}
	if got := lastUserMessage(provider.messagesAt(1)); got != "change direction" {
		t.Fatalf("second LLM call last user message = %q, want %q", got, "change direction")
	}
	msgs := provider.messagesAt(1)
	if msgs[len(msgs)-1].Role != "user" || msgs[len(msgs)-1].Content != "change direction" {
		t.Fatalf("steer message must be last, got %+v", msgs[len(msgs)-1])
	}
	if msgs[len(msgs)-2].Role != "tool" {
		t.Fatalf("steer message must follow the tool result, got %+v", msgs[len(msgs)-2])
	}
	var steered bool
	for _, r := range results {
		if r.Type == "steer" {
			steered = true
			if r.Content != "change direction" {
				t.Fatalf("steer event content = %q", r.Content)
			}
		}
	}
	if !steered {
		t.Fatal("expected a steer stream result")
	}
	if end.Output != "adjusted" && end.Output != "workingadjusted" {
		t.Fatalf("final output = %q", end.Output)
	}
}

// TestExecuteStream_SteerWhenModelStopsContinuesTurn verifies that a message
// injected while the model was answering continues the turn instead of being
// lost when the model stops without tool calls.
func TestExecuteStream_SteerWhenModelStopsContinuesTurn(t *testing.T) {
	provider := &steerTestProvider{}
	var eng *AgentEngine
	provider.handler = func(call int, _ []types.Message) []types.StreamMessage {
		if call == 0 {
			if err := eng.Steer(types.NewAgentInput("also add tests")); err != nil {
				t.Errorf("Steer: %v", err)
			}
			return []types.StreamMessage{{Type: "chunk", Content: "first answer"}}
		}
		if call == 1 {
			return []types.StreamMessage{{Type: "chunk", Content: "second answer"}}
		}
		t.Fatalf("unexpected LLM call %d", call)
		return nil
	}
	cfg := types.NewAgentConfig()
	cfg.MaxIterations = 1 // the steer must earn its continuation iteration
	eng = newTestEngine(t, provider, cfg)

	_, end := collectEngineStream(t, eng, types.NewAgentInput("go"))
	if got := provider.callCount(); got != 2 {
		t.Fatalf("LLM calls = %d, want 2 (steer continues a stopping turn)", got)
	}
	msgs := provider.messagesAt(1)
	if got := lastUserMessage(msgs); got != "also add tests" {
		t.Fatalf("last user message = %q, want %q", got, "also add tests")
	}
	if end.StopCause != "" {
		t.Fatalf("StopCause = %q, want empty", end.StopCause)
	}
	if end.Output != "second answer" {
		t.Fatalf("final output = %q, want %q", end.Output, "second answer")
	}
}

// TestExecuteStream_SteerAfterTurnIsInactive verifies that Steer reports
// ErrSteerInactive once the turn has stopped, so the session can submit the
// message as a new turn instead.
func TestExecuteStream_SteerAfterTurnIsInactive(t *testing.T) {
	provider := &steerTestProvider{}
	cfg := types.NewAgentConfig()
	eng := newTestEngine(t, provider, cfg)

	collectEngineStream(t, eng, types.NewAgentInput("go"))
	if err := eng.Steer(types.NewAgentInput("late")); !errors.Is(err, ErrSteerInactive) {
		t.Fatalf("Steer after turn = %v, want ErrSteerInactive", err)
	}
	if eng.Busy() {
		t.Fatal("engine still busy after the stream ended")
	}
}

// steerRecordingMemory records SaveContext calls so the persisted transcript
// order around a mid-turn steer can be asserted.
type steerRecordingMemory struct {
	mu     sync.Mutex
	inputs []string
	steps  [][]types.ToolCallData
}

func (m *steerRecordingMemory) LoadMemoryVariables(context.Context) (map[string]interface{}, error) {
	return nil, nil
}

func (m *steerRecordingMemory) SaveContext(_ context.Context, input, output map[string]interface{}) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	in, _ := input["input"].(string)
	m.inputs = append(m.inputs, in)
	var steps []types.ToolCallData
	if output != nil {
		if s, ok := output["intermediate_steps"].([]types.ToolCallData); ok {
			steps = s
		}
	}
	m.steps = append(m.steps, steps)
	return nil
}

func (m *steerRecordingMemory) Clear(context.Context) error { return nil }

func (m *steerRecordingMemory) GetChatHistory(context.Context) ([]types.Message, error) {
	return nil, nil
}

func (m *steerRecordingMemory) CompressMemory(context.Context, types.LLMProvider, int) error {
	return nil
}

// TestExecuteStream_SteerPersistsInOrder verifies that a steered turn is saved
// as segments: initial input + steps before the steer, then the steer message
// + remaining steps/output.
func TestExecuteStream_SteerPersistsInOrder(t *testing.T) {
	provider := &steerTestProvider{}
	provider.handler = func(call int, _ []types.Message) []types.StreamMessage {
		switch call {
		case 0:
			return []types.StreamMessage{{Type: "tool_calls", ToolCalls: []types.ToolCall{{
				ID: "call-0", Type: "function",
				Function: types.ToolFunction{Name: "echo_tool", Arguments: map[string]interface{}{"round": 0}},
			}}}}
		case 1:
			return []types.StreamMessage{{Type: "chunk", Content: "final answer"}}
		default:
			t.Fatalf("unexpected LLM call %d", call)
			return nil
		}
	}
	cfg := types.NewAgentConfig()
	cfg.MaxIterations = 3
	cfg.EnableMemoryCompress = false
	mem := &steerRecordingMemory{}
	eng := newTestEngineWith(t, provider, Options{Config: cfg, Memory: mem})

	addTestTool(eng, NewMockTool("echo_tool").WithExecuteFunc(func(context.Context, map[string]interface{}) (interface{}, error) {
		if err := eng.Steer(types.NewAgentInput("steer message")); err != nil {
			t.Errorf("Steer: %v", err)
		}
		return "ok", nil
	}))

	collectEngineStream(t, eng, types.NewAgentInput("initial message"))

	mem.mu.Lock()
	defer mem.mu.Unlock()
	if len(mem.inputs) != 2 {
		t.Fatalf("SaveContext calls = %d, want 2 (one per segment): %v", len(mem.inputs), mem.inputs)
	}
	if mem.inputs[0] != "initial message" || mem.inputs[1] != "steer message" {
		t.Fatalf("saved inputs = %v, want [initial message, steer message]", mem.inputs)
	}
	if len(mem.steps[0]) != 1 {
		t.Fatalf("first segment steps = %d, want 1 (tool ran before steer)", len(mem.steps[0]))
	}
	if len(mem.steps[1]) != 0 {
		t.Fatalf("second segment steps = %d, want 0", len(mem.steps[1]))
	}
}
