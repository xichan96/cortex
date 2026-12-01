// Command quickstart mirrors the "Minimal Example" in README.md.
//
// It is compiled by `go build ./...` and `go test ./...`, so a broken README
// snippet fails CI instead of reaching users. It needs a real API key to run:
//
//	OPENAI_API_KEY=... go run ./examples/quickstart
package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/xichan96/cortex/agent/engine"
	"github.com/xichan96/cortex/agent/model"
	"github.com/xichan96/cortex/agent/model/providers/openai"
	"github.com/xichan96/cortex/agent/types"
)

func main() {
	// 1. Initialize LLM Provider (OpenAI-compatible protocol)
	key := os.Getenv("OPENAI_API_KEY")
	provider := openai.New(openai.Config{APIKey: key})
	m := model.ModelFor(provider, "gpt-4o-mini", model.APIOpenAICompletions, []model.Modality{
		model.ModalityText, model.ModalityImage,
	})
	llmProvider, err := model.NewEngineProvider(provider, m, model.EngineOptions{})
	if err != nil {
		panic(err)
	}

	// 2. Configure Agent
	agentConfig := types.NewAgentConfig()
	agentConfig.SystemMessage = "You are a helpful AI assistant."
	agentConfig.Timeout = 30 * time.Second

	// 3. Create Engine
	agentEngine, err := engine.NewAgentEngine(llmProvider, engine.Options{Config: agentConfig})
	if err != nil {
		fmt.Printf("Engine creation failed: %v\n", err)
		return
	}

	// 4. Execute
	result, err := agentEngine.Execute(context.Background(), types.NewAgentInput("What is the weather in New York?"), nil)
	if err != nil {
		fmt.Printf("Execution failed: %v\n", err)
		return
	}

	fmt.Printf("Response: %s\n", result.Output)
}
