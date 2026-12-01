package engine_test

import (
	"context"
	"fmt"

	"github.com/xichan96/cortex/agent/engine"
	"github.com/xichan96/cortex/agent/types"
)

// exampleProvider is a deterministic, in-memory types.LLMProvider. It never
// touches the network, which keeps the example runnable everywhere.
type exampleProvider struct {
	reply string
}

func (p exampleProvider) Chat(context.Context, []types.Message) (types.Message, error) {
	return types.Message{Content: p.reply, Usage: types.Usage{TotalTokens: 3}}, nil
}

func (p exampleProvider) ChatStream(ctx context.Context, messages []types.Message) (<-chan types.StreamMessage, error) {
	return p.ChatWithToolsStream(ctx, messages, nil)
}

func (p exampleProvider) ChatWithTools(context.Context, []types.Message, []types.Tool) (types.Message, error) {
	return types.Message{Content: p.reply, Usage: types.Usage{TotalTokens: 3}}, nil
}

func (p exampleProvider) ChatWithToolsStream(context.Context, []types.Message, []types.Tool) (<-chan types.StreamMessage, error) {
	ch := make(chan types.StreamMessage, 2)
	ch <- types.StreamMessage{Type: "chunk", Content: p.reply, Usage: &types.Usage{TotalTokens: 3}}
	ch <- types.StreamMessage{Type: "end"}
	close(ch)
	return ch, nil
}

func (p exampleProvider) GetModelName() string { return "example-model" }

func (p exampleProvider) GetModelMetadata() types.ModelMetadata {
	return types.ModelMetadata{Name: "example-model"}
}

// ExampleAgentEngine_Execute runs one non-streaming turn against a fake
// provider and reads the aggregated result.
func ExampleAgentEngine_Execute() {
	eng, err := engine.NewAgentEngine(exampleProvider{reply: "hello from the engine"}, engine.Options{})
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	defer func() { _ = eng.Close(context.Background()) }()

	result, err := eng.Execute(context.Background(), types.NewAgentInput("ping"), nil)
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	fmt.Println(result.Output)
	// Output: hello from the engine
}
