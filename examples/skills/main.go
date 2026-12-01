package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/xichan96/cortex/agent/engine"
	"github.com/xichan96/cortex/agent/memory/providers"
	"github.com/xichan96/cortex/agent/model"
	"github.com/xichan96/cortex/agent/model/providers/openai"
	"github.com/xichan96/cortex/agent/skills"
	"github.com/xichan96/cortex/agent/tools/builtin/fs"
	"github.com/xichan96/cortex/agent/tools/builtin/runtime"
	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/pkg/logger"
)

// Defaults for the Volcengine OpenAI-compatible endpoint this example uses.
const (
	defaultBaseURL = "https://ark.cn-beijing.volces.com/api/v3"
	defaultModel   = "deepseek-v3-1-250821"
)

// providerSettingsFromEnv resolves the OpenAI-compatible endpoint from the
// environment. OPENAI_* takes precedence; ARK_API_KEY and the Volcengine
// defaults keep the example working as before.
func providerSettingsFromEnv() (apiKey, baseURL, modelID string, err error) {
	apiKey = strings.TrimSpace(os.Getenv("OPENAI_API_KEY"))
	if apiKey == "" {
		apiKey = strings.TrimSpace(os.Getenv("ARK_API_KEY"))
	}
	baseURL = strings.TrimSpace(os.Getenv("OPENAI_BASE_URL"))
	if baseURL == "" {
		baseURL = defaultBaseURL
	}
	modelID = strings.TrimSpace(os.Getenv("OPENAI_MODEL"))
	if modelID == "" {
		modelID = defaultModel
	}
	if apiKey == "" {
		return "", "", "", fmt.Errorf(
			"no API key: export OPENAI_API_KEY, or ARK_API_KEY for the default Volcengine endpoint")
	}
	return apiKey, baseURL, modelID, nil
}

// getLLMProvider creates an OpenAI-compatible LLM provider. Any endpoint that
// speaks the OpenAI chat-completions protocol works; only BaseURL and Model
// change (this example defaults to Volcengine).
func getLLMProvider() (types.LLMProvider, error) {
	apiKey, baseURL, modelID, err := providerSettingsFromEnv()
	if err != nil {
		return nil, err
	}

	provider := openai.New(openai.Config{
		APIKey:                    apiKey,
		BaseURL:                   baseURL,
		PreferMaxCompletionTokens: true,
	})
	m := model.ModelFor(provider, modelID, model.APIOpenAICompletions, []model.Modality{
		model.ModalityText, model.ModalityImage,
	})
	if m == nil {
		return nil, fmt.Errorf("failed to resolve model")
	}
	llmProvider, err := model.NewEngineProvider(provider, m, model.EngineOptions{})
	if err != nil {
		return nil, fmt.Errorf("failed to create LLM provider: %w", err)
	}
	return llmProvider, nil
}

// ToolEventCallback demonstrates the ToolCallback interface for real-time tool events
type ToolEventCallback struct{}

func (t *ToolEventCallback) OnToolCall(toolName string, toolCallID string, input map[string]interface{}) {
	inputJSON, _ := json.Marshal(input)
	fmt.Printf("\n🔧 [Tool Event] Tool Call: %s (ID: %s)\n   Input: %s\n", toolName, toolCallID, inputJSON)
}

func (t *ToolEventCallback) OnToolInputStart(toolName string, toolCallID string, input map[string]interface{}) {
	fmt.Printf("   📥 [Tool Event] Input Start: %s\n", toolName)
}

func (t *ToolEventCallback) OnToolInputEnd(toolName string, toolCallID string, input map[string]interface{}) {
	fmt.Printf("   ✅ [Tool Event] Input End: %s\n", toolName)
}

func (t *ToolEventCallback) OnToolResult(toolName string, toolCallID string, output interface{}) {
	outputStr := ""
	switch v := output.(type) {
	case string:
		if len(v) > 200 {
			outputStr = v[:200] + "..."
		} else {
			outputStr = v
		}
	case nil:
		outputStr = "(no output)"
	default:
		b, _ := json.Marshal(v)
		s := string(b)
		if len(s) > 200 {
			outputStr = s[:200] + "..."
		} else {
			outputStr = s
		}
	}
	fmt.Printf("   📤 [Tool Event] Result: %s\n   Output: %s\n", toolName, outputStr)
}

func (t *ToolEventCallback) OnToolError(toolName string, toolCallID string, err error) {
	fmt.Printf("   ❌ [Tool Event] Error: %s - %v\n", toolName, err)
}

// loadAndInjectSkills handles skill loading and system prompt injection
func loadAndInjectSkills(ctx context.Context, agentConfig *types.AgentConfig) ([]skills.Skill, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return nil, fmt.Errorf("failed to get current working directory: %w", err)
	}

	// Try to find the skills directory
	skillsDir := filepath.Join(cwd, "examples", "skills", "skills")
	if _, err := os.Stat(skillsDir); os.IsNotExist(err) {
		skillsDir = filepath.Join(cwd, "skills")
	}

	fmt.Printf("Loading skills from: %s\n", skillsDir)

	loadedSkills, err := skills.LoadSkillsFromDirs(ctx, logger.GetLogger(), []string{skillsDir})
	if err != nil {
		return nil, fmt.Errorf("failed to load skills: %w", err)
	}

	fmt.Printf("Successfully loaded %d skills.\n", len(loadedSkills))
	for _, s := range loadedSkills {
		fmt.Printf(" - Loaded Skill: %s (Path: %s)\n", s.Name, s.Path)
	}

	// Inject skills into system prompt (Lazy Load pattern)
	skillsPrompt := skills.BuildSystemPromptInjection(loadedSkills)
	if skillsPrompt != "" {
		fmt.Println("\n[System] Injecting skills prompt...")
		agentConfig.SystemMessage += skillsPrompt
	}

	return loadedSkills, nil
}

func main() {
	fmt.Println("=== Agent Skills Example ===")

	// 1. Initialize LLM Provider
	llmProvider, err := getLLMProvider()
	if err != nil {
		log.Fatalf("Error initializing LLM: %v", err)
	}

	// 2. Initialize Agent Config (matching basic/main.go structure)
	agentConfig := types.NewAgentConfig()
	agentConfig.SystemMessage = "You are a helpful AI assistant."

	// Advanced parameters
	agentConfig.MaxIterations = 10
	agentConfig.Temperature = 0.7
	agentConfig.MaxTokens = 2048
	agentConfig.TopP = 0.9
	agentConfig.FrequencyPenalty = 0.1
	agentConfig.PresencePenalty = 0.1
	agentConfig.Timeout = 60 * time.Second
	agentConfig.RetryAttempts = 3
	agentConfig.EnableToolRetry = true
	agentConfig.LogSilent = true // Enable silent mode for logger

	ctx := context.Background()
	// 3. Load Skills and update System Prompt
	loadedSkills, err := loadAndInjectSkills(ctx, agentConfig)
	if err != nil {
		log.Fatalf("Skill loading error: %v", err)
	}

	// 3.1 Register skills for Planner
	registry := skills.NewRegistry()
	for i := range loadedSkills {
		registry.Register(&loadedSkills[i])
	}
	planner := skills.NewPlanner(registry)

	// 4. Initialize Memory (Explicitly using SimpleMemoryProvider)
	memory := providers.NewSimpleMemoryProvider()

	// 5. Create Agent Engine with construction-time configuration:
	// memory, tools and the real-time tool callback are all immutable options.
	// The agent needs 'Read' to read skill definitions, and 'command' to execute
	// skill instructions.
	agentEngine, err := engine.NewAgentEngine(llmProvider, engine.Options{
		Config: agentConfig,
		Memory: memory,
		Tools: []types.Tool{
			fs.NewFileTool(""),
			runtime.NewCommandTool(""),
		},
		Callbacks: engine.Callbacks{
			ToolCallback: &ToolEventCallback{},
		},
	})
	if err != nil {
		log.Fatalf("Engine creation error: %v", err)
	}
	fmt.Println("✅ Tool callback registered for real-time events")

	fmt.Println("\n=== Final System Prompt ===")
	fmt.Println(agentConfig.SystemMessage)
	fmt.Println("===========================")

	// 7. Interactive Loop
	reader := bufio.NewReader(os.Stdin)

	fmt.Println("\nChat with the agent (type 'quit' or 'exit' to stop):")

	for {
		fmt.Print("\nUser: ")
		userInput, _ := reader.ReadString('\n')
		userInput = strings.TrimSpace(userInput)

		if userInput == "quit" || userInput == "exit" {
			break
		}
		if userInput == "" {
			continue
		}

		// Check for skills execution plan
		plan, err := planner.Plan(ctx, userInput)
		if err == nil && len(plan.Steps) > 0 {
			fmt.Println("\n[Planner] Identified skills execution plan:")
			var skillsContext strings.Builder
			skillsContext.WriteString("Based on your request, the following skills have been identified. You MUST use their instructions to fulfill the request:\n\n")

			for i, step := range plan.Steps {
				skillNames := make([]string, len(step.Skills))
				for j, s := range step.Skills {
					skillNames[j] = s.Name
					// Append skill content to context
					skillsContext.WriteString(fmt.Sprintf("## Skill: %s\n%s\n\n", s.Name, s.Content))
				}
				fmt.Printf("  Step %d (%s): Executing %s\n", i+1, step.Mode, strings.Join(skillNames, ", "))
			}

			// Update userInput with context to fast-track execution
			userInput = skillsContext.String() + "User Request: " + userInput
			fmt.Println("[Planner] Injecting skill context and executing...")
		}

		fmt.Printf("Assistant: ")

		// Use streaming execution
		stream, err := agentEngine.ExecuteStream(ctx, types.NewAgentInput(userInput), nil) // passing nil for tool_choice
		if err != nil {
			log.Printf("Execution error: %v", err)
			continue
		}

		var finalResult *types.AgentResult

		for result := range stream {
			switch result.Type {
			case "chunk":
				fmt.Print(result.Content)
			case "error":
				log.Printf("\nStreaming error: %v", result.Error)
			case "end":
				finalResult = result.Result
			}
		}
		fmt.Println() // Newline after stream

		// Display usage statistics
		if finalResult != nil {
			fmt.Printf("\n--- Token Usage ---\n")
			fmt.Printf("Prompt: %d, Completion: %d, Total: %d\n",
				finalResult.Usage.PromptTokens,
				finalResult.Usage.CompletionTokens,
				finalResult.Usage.TotalTokens)
			fmt.Println("-------------------")
		}

		// Display tool calls if any occurred
		if finalResult != nil && len(finalResult.ToolCalls) > 0 {
			fmt.Println("\n--- Tool Call Details ---")
			for i, toolCall := range finalResult.ToolCalls {
				fmt.Printf("Tool Call %d:\n", i+1)
				fmt.Printf("  Tool: %s\n", toolCall.Tool)
				fmt.Printf("  Input: %v\n", toolCall.ToolInput)
			}
			fmt.Println("-------------------------")
		}
	}

	// Display total usage statistics
	totalUsage := agentEngine.GetTotalUsage()
	fmt.Println("\n=== Final Token Usage ===")
	fmt.Printf("Total Prompt Tokens: %d\n", totalUsage.PromptTokens)
	fmt.Printf("Total Completion Tokens: %d\n", totalUsage.CompletionTokens)
	fmt.Printf("Total Tokens: %d\n", totalUsage.TotalTokens)
	fmt.Println("=========================")

	fmt.Println("Goodbye!")
}
