package main

import (
	"bufio"
	"context"
	"fmt"
	"log"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/session"
	"github.com/xichan96/cortex/session/client"
	"github.com/xichan96/cortex/session/config"
	"github.com/xichan96/cortex/session/factory"
	"github.com/xichan96/cortex/session/statedir"
)

// defaultModel is used when OPENAI_MODEL is not set.
const defaultModel = "gpt-5.2"

// providerSettingsFromEnv resolves the OpenAI-compatible endpoint from the
// environment. OPENAI_BASE_URL and OPENAI_MODEL are optional; a missing API
// key is reported with setup instructions.
func providerSettingsFromEnv() (apiKey, baseURL, modelID string, err error) {
	apiKey = strings.TrimSpace(os.Getenv("OPENAI_API_KEY"))
	baseURL = strings.TrimSpace(os.Getenv("OPENAI_BASE_URL"))
	modelID = strings.TrimSpace(os.Getenv("OPENAI_MODEL"))
	if modelID == "" {
		modelID = defaultModel
	}
	if apiKey == "" {
		return "", "", "", fmt.Errorf(
			"OPENAI_API_KEY is not set; export OPENAI_API_KEY (and optionally OPENAI_BASE_URL / OPENAI_MODEL) before running this example")
	}
	return apiKey, baseURL, modelID, nil
}

func main() {
	fmt.Println("╔═══════════════════════════════════════════════════════════╗")
	fmt.Println("║          Dino Terminal Chat - Advanced Example            ║")
	fmt.Println("╚═══════════════════════════════════════════════════════════╝")

	apiKey, baseURL, modelID, err := providerSettingsFromEnv()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}

	cfg := config.DefaultConfig()

	cfg.Provider = config.ProviderConfig{
		Type:    "openai",
		APIKey:  apiKey,
		BaseURL: baseURL,
		Models: map[string]string{
			"default": modelID,
		},
	}

	cfg.DefaultModel = modelID
	cfg.WorkspaceRoot = "./"
	cfg.SystemPrompt = `You are Dino, a helpful AI assistant with access to various tools.
You can execute commands, read/write files, search the web, and use skills.
Always provide clear and concise responses.`

	cfg.MaxIterations = 100
	cfg.Temperature = 0.7
	cfg.MaxTokens = 2048
	cfg.Timeout = 60 * time.Second
	cfg.ToolExecutionTimeout = 120 * time.Second

	cfg.Skills.Paths = []string{"./skills"}
	cfg.Skills.AutoLoad = true

	cfg.Tools.Allowed = []string{
		"Read",
		"Write",
		"Edit",
		"Glob",
		"Grep",
		"Bash",
		"skill",
		"question",
		"job_kill",
		"job_output",
		"WebFetch",
		"WebSearch",
		"todo",
	}
	cfg.Tools.ApprovalRequired = []string{}
	cfg.Tools.Denied = []string{}

	cfg.ToolTimeouts = map[string]time.Duration{
		"Bash":      120 * time.Second,
		"WebFetch":  30 * time.Second,
		"WebSearch": 45 * time.Second,
		"Glob":      10 * time.Second,
		"Grep":      30 * time.Second,
		"Read":      15 * time.Second,
		"Write":     30 * time.Second,
		"Edit":      15 * time.Second,
	}

	cfg.ToolTimeoutCalculator = func(toolName string, input map[string]interface{}) time.Duration {
		if toolName == "Bash" {
			if cmd, ok := input["command"].(string); ok {
				cmdLower := strings.ToLower(cmd)
				if strings.Contains(cmdLower, "sleep") {
					if match := regexp.MustCompile(`sleep\s+(\d+)`).FindStringSubmatch(cmd); len(match) > 1 {
						if seconds, _ := strconv.Atoi(match[1]); seconds > 0 {
							return time.Duration(seconds+30) * time.Second
						}
					}
				}
				if strings.Contains(cmdLower, "curl") || strings.Contains(cmdLower, "wget") {
					return 180 * time.Second
				}
				if strings.Contains(cmdLower, "git") && (strings.Contains(cmdLower, "clone") || strings.Contains(cmdLower, "pull")) {
					return 300 * time.Second
				}
				if strings.Contains(cmdLower, "npm") || strings.Contains(cmdLower, "yarn") || strings.Contains(cmdLower, "pip") {
					return 240 * time.Second
				}
				if strings.Contains(cmdLower, "docker") {
					return 180 * time.Second
				}
			}
		}
		if toolName == "WebSearch" {
			return 60 * time.Second
		}
		return 0
	}

	cfg.LoopDetection.Enabled = true
	cfg.LoopDetection.MaxRepeats = 5
	cfg.LoopDetection.SimilarityThreshold = 0.8
	cfg.LoopDetection.InputMaxRepeats = 10

	cfg.Budget.Enabled = true
	cfg.Budget.MaxTokens = 100000
	cfg.Budget.MaxToolCalls = 50
	cfg.Budget.MaxTimeMs = 300000

	cfg.PlannerMode.Enabled = false
	cfg.PlannerMode.PromptPlan = "Think silently about the steps needed. First explain your plan, then proceed."
	cfg.PlannerMode.AutoApprove = false

	cfg.Memory.EnableCompress = true
	cfg.Memory.MaxHistoryMessages = 100
	cfg.Memory.CompressThreshold = 50
	cfg.Memory.CompactAfterTurns = 5
	cfg.Memory.MaxBudgetTokens = 32000
	cfg.Memory.KeepRecentCount = 10
	cfg.Memory.PersistDirectory = statedir.SessionsDir
	cfg.Memory.PersistEnabled = true
	cfg.Memory.Type = "sqlite"

	f, err := factory.New(cfg)
	if err != nil {
		log.Fatalf("Error creating Dino factory: %v", err)
	}
	defer func() { _ = f.Shutdown(context.Background()) }()

	c := client.NewClient(f)

	sess, err := c.CreateSession(context.Background(), "chat-session")
	if err != nil {
		log.Fatalf("Error creating session: %v", err)
	}

	sess.SubscribeFunc(func(event *session.Event) {
		switch event.Type {
		case session.EventTypeThinking:
			if event.Thinking != "" {
				fmt.Printf("\n🤔 Thinking: %s\n", truncate(event.Thinking, 200))
			}
		case session.EventTypeMessage:
			fmt.Printf("\n🤖 Assistant: %s\n", event.Content)
		case session.EventTypeToolCall:
			fmt.Printf("\n🔧 Tool Call: %s\n", event.ToolName)
			if event.ToolInput != nil {
				fmt.Printf("   Input: %s\n", truncate(fmt.Sprintf("%v", event.ToolInput), 100))
			}
		case session.EventTypeToolStart:
			fmt.Printf("\n🚀 Tool Starting: %s\n", event.ToolName)
		case session.EventTypeToolResult:
			fmt.Printf("   ✅ Result: %s\n", truncate(event.ToolOutput, 150))
		case session.EventTypeTokenUsage:
			if event.Usage != nil {
				fmt.Printf("\n📊 Token Usage: Input=%d, Output=%d, Total=%d\n",
					event.Usage.PromptTokens,
					event.Usage.CompletionTokens,
					event.Usage.TotalTokens)
			}
		case session.EventTypeApproval:
			fmt.Printf("\n⚠️  Approval Required: %s\n", event.ToolName)
			fmt.Printf("   Input: %v\n", event.ToolInput)
		case session.EventTypeApproved:
			fmt.Printf("   ✅ Approved\n")
		case session.EventTypePlan:
			fmt.Printf("\n📋 Plan:\n")
			if event.Plan != nil {
				for i, step := range event.Plan.Steps {
					fmt.Printf("   %d. Use %s\n", i+1, step.Tool)
				}
			}
		case session.EventTypeError:
			fmt.Printf("\n❌ Error: %s\n", event.Error)
		case session.EventTypeDone:
			fmt.Print("\n" + strings.Repeat("─", 50) + "\n")
		}
	})

	reader := bufio.NewReader(os.Stdin)

	printHelp()

	for {
		fmt.Print("\n👤 User: ")
		userInput, _ := reader.ReadString('\n')
		userInput = strings.TrimSpace(userInput)

		if userInput == "quit" || userInput == "exit" {
			break
		}

		if userInput == "help" {
			printHelp()
			continue
		}

		if userInput == "skills" {
			skills := f.GetSkills()
			fmt.Println("\n📦 Available Skills:")
			for _, s := range skills {
				fmt.Printf("  - %s: %s\n", s.Name, s.Description)
			}
			continue
		}

		if userInput == "clear" {
			fmt.Print("\033[2J\033[H")
			fmt.Println("=== Dino Terminal Chat ===")
			continue
		}

		if userInput == "" {
			continue
		}

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		agentInput := types.NewAgentInput(userInput)
		event, err := sess.SendAndWait(ctx, agentInput)
		cancel()

		if err != nil {
			log.Printf("Error: %v", err)
			continue
		}

		if event.Error != "" {
			log.Printf("Session error: %s", event.Error)
		}
	}

	fmt.Println("\n👋 Goodbye!")
}

func printHelp() {
	fmt.Print(`
╔═══════════════════════════════════════════════════════════╗
║                     Available Commands                      ║
╠═══════════════════════════════════════════════════════════╣
║  help      - Show this help message                        ║
║  skills    - List available skills                         ║
║  clear     - Clear the screen                              ║
║  quit/exit - Exit the chat                                 ║
╚═══════════════════════════════════════════════════════════╝

You can chat naturally with the AI assistant.
The assistant has access to various tools for:
  - File operations (read, write, edit)
  - Command execution (Bash)
  - Web search and fetch
  - Custom skills
`)
}

func truncate(v any, maxLen int) string {
	s, ok := v.(string)
	if !ok {
		if s2, ok := v.(fmt.Stringer); ok {
			s = s2.String()
		} else {
			return ""
		}
	}
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "..."
}
