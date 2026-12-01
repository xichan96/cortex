package session_test

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/xichan96/cortex/agent/engine"
	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/session"
)

// exampleLLM answers every turn with a deterministic echo of the last user
// message. It is a types.LLMProvider, so no network or API key is needed.
type exampleLLM struct{}

func (exampleLLM) Chat(context.Context, []types.Message) (types.Message, error) {
	return types.Message{Content: "processed", Usage: types.Usage{TotalTokens: 4}}, nil
}

func (exampleLLM) ChatStream(ctx context.Context, messages []types.Message) (<-chan types.StreamMessage, error) {
	return exampleLLM{}.ChatWithToolsStream(ctx, messages, nil)
}

func (exampleLLM) ChatWithTools(context.Context, []types.Message, []types.Tool) (types.Message, error) {
	return types.Message{Content: "processed", Usage: types.Usage{TotalTokens: 4}}, nil
}

func (exampleLLM) ChatWithToolsStream(_ context.Context, messages []types.Message, _ []types.Tool) (<-chan types.StreamMessage, error) {
	last := ""
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == "user" && messages[i].Content != "" {
			last = messages[i].Content
			break
		}
	}
	ch := make(chan types.StreamMessage, 2)
	ch <- types.StreamMessage{Type: "chunk", Content: "processed: " + last, Usage: &types.Usage{TotalTokens: 4}}
	ch <- types.StreamMessage{Type: "end"}
	close(ch)
	return ch, nil
}

func (exampleLLM) GetModelName() string { return "example-session-model" }

func (exampleLLM) GetModelMetadata() types.ModelMetadata {
	return types.ModelMetadata{Name: "example-session-model"}
}

// ExampleSession runs one complete session turn: submit input, observe the
// assistant text and the done event, then shut the loop down.
func ExampleSession() {
	eng, err := engine.NewAgentEngine(exampleLLM{}, engine.Options{Config: types.NewAgentConfig()})
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	sess := session.NewSession(session.SessionOptions{
		ID:     "example-session",
		Agent:  eng,
		Config: session.DefaultConfig(),
	})
	sess.Start()
	defer sess.Close()

	var mu sync.Mutex
	var reply string
	done := make(chan struct{}, 1)
	sess.Subscribe(session.ObserverFunc(func(ev *session.Event) {
		switch ev.Type {
		case session.EventTypeMessage:
			// Skip the session's echo of the user's own input.
			if ev.Source == session.EventSourceUser {
				return
			}
			mu.Lock()
			reply += ev.Content
			mu.Unlock()
		case session.EventTypeDone:
			select {
			case done <- struct{}{}:
			default:
			}
		}
	}))

	sess.Input() <- "hello"
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		fmt.Println("timed out")
		return
	}

	mu.Lock()
	fmt.Println(reply)
	mu.Unlock()
	// Output: processed: hello
}
