package engine

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/xichan96/cortex/agent/hooks"
	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/agent/utils"
	"github.com/xichan96/cortex/pkg/errors"
	"github.com/xichan96/cortex/pkg/logger"
)

// LangChainAgentEngine is a legacy second engine implementation.
//
// Deprecated: use AgentEngine. This type is kept only for v1 source
// compatibility and will be removed in a future major release.
type LangChainAgentEngine struct {
	_                  Agent // Ensure LangChainAgentEngine implements Agent interface
	llm                types.LLMProvider
	mu                 sync.RWMutex
	tools              []types.Tool
	toolsMap           map[string]types.Tool
	systemPrompt       string
	memory             []types.Message
	maxHistoryMessages int
	totalUsage         types.Usage
}

// NewLangChainAgentEngine creates a legacy LangChain agent engine.
//
// Deprecated: use NewAgentEngine with types.NewAgentConfig().
func NewLangChainAgentEngine(llm types.LLMProvider, systemPrompt string) *LangChainAgentEngine {
	e := &LangChainAgentEngine{
		llm:                llm,
		tools:              make([]types.Tool, 0),
		toolsMap:           make(map[string]types.Tool),
		systemPrompt:       systemPrompt,
		memory:             make([]types.Message, 0),
		maxHistoryMessages: 100,
	}

	// Propagatlogger.to llm if supported
	if provider, ok := llm.(interface{ SetLogger(*logger.Logger) }); ok {
		provider.SetLogger(logger.GetLogger())
	}

	return e
}

// NewLangChainAgent creates a legacy LangChain agent instance.
//
// Deprecated: use NewAgentEngine with types.NewAgentConfig().
func NewLangChainAgent(llm types.LLMProvider, systemPrompt string) Agent {
	return NewLangChainAgentEngine(llm, systemPrompt)
}

// AddTool adds a tool
func (e *LangChainAgentEngine) AddTool(ctx context.Context, tool types.Tool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.tools = append(e.tools, tool)
	e.toolsMap[tool.Name()] = tool
}

// SetTools sets tools
func (e *LangChainAgentEngine) SetTools(tools []types.Tool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.tools = tools
	e.toolsMap = make(map[string]types.Tool, len(tools))
	for _, tool := range tools {
		e.toolsMap[tool.Name()] = tool
	}
}

// BuildAgent builds the agent (simplified version)
func (e *LangChainAgentEngine) BuildAgent() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.systemPrompt != "" && len(e.memory) == 0 {
		e.memory = append(e.memory, types.Message{
			Role:    "system",
			Content: e.systemPrompt,
		})
	}
	return nil
}

// ExecuteSimple simple execution method (for backward compatibility)
func (e *LangChainAgentEngine) ExecuteSimple(ctx context.Context, input types.AgentInput) (string, error) {
	e.mu.Lock()
	e.memory = append(e.memory, input.ToMessage("user"))
	e.limitMemoryLocked()
	tools := make([]types.Tool, len(e.tools))
	copy(tools, e.tools)
	memory := make([]types.Message, len(e.memory))
	copy(memory, e.memory)
	e.mu.Unlock()

	if e.llm == nil {
		return "", errors.NewError(errors.EC_LLM_CALL_FAILED.Code, "LLM provider is nil")
	}

	if len(tools) > 0 {
		response, err := e.llm.ChatWithTools(ctx, memory, tools)
		if err != nil {
			return "", errors.NewError(errors.EC_LLM_CALL_FAILED.Code, errors.EC_LLM_CALL_FAILED.Message).Wrap(err)
		}

		e.mu.Lock()
		e.totalUsage.PromptTokens += response.Usage.PromptTokens
		e.totalUsage.CompletionTokens += response.Usage.CompletionTokens
		e.totalUsage.TotalTokens += response.Usage.TotalTokens
		e.totalUsage.CachedTokens += response.Usage.CachedTokens
		e.totalUsage.CacheCreationTokens += response.Usage.CacheCreationTokens
		e.memory = append(e.memory, response)
		e.limitMemoryLocked()
		e.mu.Unlock()

		if len(response.ToolCalls) > 0 {
			return e.handleToolCalls(ctx, response)
		}

		return response.Content, nil
	}

	response, err := e.llm.Chat(ctx, memory)
	if err != nil {
		return "", errors.NewError(errors.EC_LLM_CALL_FAILED.Code, errors.EC_LLM_CALL_FAILED.Message).Wrap(err)
	}

	e.mu.Lock()
	e.totalUsage.PromptTokens += response.Usage.PromptTokens
	e.totalUsage.CompletionTokens += response.Usage.CompletionTokens
	e.totalUsage.TotalTokens += response.Usage.TotalTokens
	e.totalUsage.CachedTokens += response.Usage.CachedTokens
	e.totalUsage.CacheCreationTokens += response.Usage.CacheCreationTokens
	e.memory = append(e.memory, response)
	e.limitMemoryLocked()
	e.mu.Unlock()

	return response.Content, nil
}

// ExecuteStreamSimple simple streaming execution (for backward compatibility)
func (e *LangChainAgentEngine) ExecuteStreamSimple(ctx context.Context, input types.AgentInput) (<-chan string, error) {
	e.mu.Lock()
	e.memory = append(e.memory, input.ToMessage("user"))
	memory := make([]types.Message, len(e.memory))
	copy(memory, e.memory)
	e.mu.Unlock()

	if e.llm == nil {
		outputChan := make(chan string, 1)
		outputChan <- "Error: LLM provider is nil"
		close(outputChan)
		return outputChan, nil
	}

	outputChan := make(chan string, 100)

	go func() {
		defer close(outputChan)

		stream, err := e.llm.ChatStream(ctx, memory)
		if err != nil {
			outputChan <- fmt.Sprintf("Error: %v", err)
			return
		}

		var fullContent strings.Builder
		for msg := range stream {
			if msg.Usage != nil {
				e.mu.Lock()
				e.totalUsage.PromptTokens += msg.Usage.PromptTokens
				e.totalUsage.CompletionTokens += msg.Usage.CompletionTokens
				e.totalUsage.TotalTokens += msg.Usage.TotalTokens
				e.totalUsage.CachedTokens += msg.Usage.CachedTokens
				e.totalUsage.CacheCreationTokens += msg.Usage.CacheCreationTokens
				e.totalUsage.ReasoningTokens += msg.Usage.ReasoningTokens
				e.mu.Unlock()
			}
			select {
			case <-ctx.Done():
				return
			default:
				if msg.Type == "chunk" {
					outputChan <- msg.Content
					fullContent.WriteString(msg.Content)
				} else if msg.Type == "error" {
					outputChan <- fmt.Sprintf("Error: %s", msg.Error)
					return
				}
			}
		}

		e.mu.Lock()
		e.memory = append(e.memory, types.Message{
			Role:    "assistant",
			Content: fullContent.String(),
		})
		e.limitMemoryLocked()
		e.mu.Unlock()
	}()

	return outputChan, nil
}

// handleToolCalls handles tool calls
func (e *LangChainAgentEngine) handleToolCalls(ctx context.Context, response types.Message) (string, error) {
	results := make([]string, 0, len(response.ToolCalls))

	e.mu.RLock()
	toolsMap := make(map[string]types.Tool, len(e.toolsMap))
	for k, v := range e.toolsMap {
		toolsMap[k] = v
	}
	e.mu.RUnlock()

	for _, toolCall := range response.ToolCalls {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		default:
		}

		tool, exists := toolsMap[toolCall.Function.Name]
		if !exists {
			results = append(results, fmt.Sprintf("Tool %s not found", toolCall.Function.Name))
			continue
		}

		result, err := tool.Execute(ctx, toolCall.Function.Arguments)
		if err != nil {
			results = append(results, fmt.Sprintf("Tool %s execution failed: %v", toolCall.Function.Name, err))
			continue
		}

		results = append(results, fmt.Sprintf("Tool %s execution result: %v", toolCall.Function.Name, result))
	}

	return strings.Join(results, "\n"), nil
}

// GetMemory gets memory
func (e *LangChainAgentEngine) GetMemory() []types.Message {
	e.mu.RLock()
	defer e.mu.RUnlock()
	memory := make([]types.Message, len(e.memory))
	copy(memory, e.memory)
	return memory
}

// ClearMemory clears memory
func (e *LangChainAgentEngine) ClearMemory() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.memory = make([]types.Message, 0)
	if e.systemPrompt != "" {
		e.memory = append(e.memory, types.Message{
			Role:    "system",
			Content: e.systemPrompt,
		})
	}
}

// SetTemperature sets temperature parameter
func (e *LangChainAgentEngine) SetTemperature(ctx context.Context, temperature float32) {
	// LangChain engine will handle temperature parameter through model configuration
	if cfg, ok := e.llm.(interface{ SetTemperature(float32) }); ok {
		cfg.SetTemperature(temperature)
	}
}

// SetMaxTokens sets maximum tokens
func (e *LangChainAgentEngine) SetMaxTokens(ctx context.Context, maxTokens int) {
	if cfg, ok := e.llm.(interface{ SetMaxTokens(int) }); ok {
		cfg.SetMaxTokens(maxTokens)
	}
}

// SetTopP sets Top P sampling
func (e *LangChainAgentEngine) SetTopP(ctx context.Context, topP float32) {
	if cfg, ok := e.llm.(interface{ SetTopP(float32) }); ok {
		cfg.SetTopP(topP)
	}
}

// SetFrequencyPenalty sets frequency penalty
func (e *LangChainAgentEngine) SetFrequencyPenalty(ctx context.Context, penalty float32) {
	if cfg, ok := e.llm.(interface{ SetFrequencyPenalty(float32) }); ok {
		cfg.SetFrequencyPenalty(penalty)
	}
}

// SetPresencePenalty sets presence penalty
func (e *LangChainAgentEngine) SetPresencePenalty(ctx context.Context, penalty float32) {
	if cfg, ok := e.llm.(interface{ SetPresencePenalty(float32) }); ok {
		cfg.SetPresencePenalty(penalty)
	}
}

// SetStopSequences sets stop sequences
func (e *LangChainAgentEngine) SetStopSequences(ctx context.Context, sequences []string) {
	if cfg, ok := e.llm.(interface{ SetStopSequences([]string) }); ok {
		cfg.SetStopSequences(sequences)
	}
}

// SetTimeout sets timeout duration
func (e *LangChainAgentEngine) SetTimeout(ctx context.Context, timeout time.Duration) {
	if cfg, ok := e.llm.(interface{ SetTimeout(time.Duration) }); ok {
		cfg.SetTimeout(timeout)
	}
}

// SetRetryAttempts sets retry attempts
func (e *LangChainAgentEngine) SetRetryAttempts(ctx context.Context, attempts int) {
	if cfg, ok := e.llm.(interface{ SetRetryAttempts(int) }); ok {
		cfg.SetRetryAttempts(attempts)
	}
}

// SetRetryDelay sets retry delay
func (e *LangChainAgentEngine) SetRetryDelay(ctx context.Context, delay time.Duration) {
	if cfg, ok := e.llm.(interface{ SetRetryDelay(time.Duration) }); ok {
		cfg.SetRetryDelay(delay)
	}
}

// SetEnableToolRetry sets whether to enable tool retry
func (e *LangChainAgentEngine) SetEnableToolRetry(ctx context.Context, enable bool) {
	// Support determined by specific LLM implementation
}

// SetConfig sets complete configuration
func (e *LangChainAgentEngine) SetConfig(ctx context.Context, config *types.AgentConfig) {
	if config == nil {
		return
	}
	e.SetTemperature(ctx, config.Temperature)
	e.SetMaxTokens(ctx, config.EffectiveMaxCompletionTokens())
	e.SetTopP(ctx, config.TopP)
	e.SetFrequencyPenalty(ctx, config.FrequencyPenalty)
	e.SetPresencePenalty(ctx, config.PresencePenalty)
	e.SetStopSequences(ctx, config.StopSequences)
	e.SetTimeout(ctx, config.Timeout)
	e.SetRetryAttempts(ctx, config.RetryAttempts)
	e.SetRetryDelay(ctx, config.RetryDelay)
	e.mu.Lock()
	e.maxHistoryMessages = config.MaxHistoryMessages

	// loggerConfig := &logger.LoggerConfig{
	// 	Silent:   config.LogSilent,
	// 	FilePath: config.LogFile,
	// }
	// // Use global logger, do not re-initialize

	// Propagate global logger to llm if supported
	if provider, ok := e.llm.(interface{ SetLogger(*logger.Logger) }); ok {
		provider.SetLogger(logger.GetLogger())
	}

	e.limitMemoryLocked()
	e.mu.Unlock()
}

// SetRateLimiter sets the rate limiter (not implemented for LangChain engine)
func (e *LangChainAgentEngine) SetRateLimiter(ctx context.Context, limiter utils.RateLimiter) {
	// LangChain engine does not implement rate limiting
}

// SetToolCallback sets the tool callback (not implemented for LangChain engine)
func (e *LangChainAgentEngine) SetToolCallback(ctx context.Context, callback types.ToolCallback) {
	// LangChain engine does not implement tool callback
}

// SetHooks sets the hooks (not implemented for LangChain engine)
func (e *LangChainAgentEngine) SetHooks(ctx context.Context, h hooks.Hooks) {
	// LangChain engine does not implement hooks
}

// limitMemory limits memory size based on maxHistoryMessages
func (e *LangChainAgentEngine) limitMemory() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.limitMemoryLocked()
}

// limitMemoryLocked limits memory size (must be called with lock held)
func (e *LangChainAgentEngine) limitMemoryLocked() {
	if e.maxHistoryMessages > 0 && len(e.memory) > e.maxHistoryMessages {
		keepSystem := false
		var systemMsg types.Message
		if len(e.memory) > 0 && e.memory[0].Role == "system" {
			keepSystem = true
			systemMsg = e.memory[0]
		}
		start := len(e.memory) - e.maxHistoryMessages
		if keepSystem {
			e.memory = append([]types.Message{systemMsg}, e.memory[start+1:]...)
		} else {
			e.memory = e.memory[start:]
		}
	}
}

// SetMemory sets memory system (LangChain engine uses internal memory management)
func (e *LangChainAgentEngine) SetMemory(ctx context.Context, memory types.MemoryProvider) {
	// LangChain engine uses internal memory management, this method is not implemented
}

// SetOutputParser sets output parser
func (e *LangChainAgentEngine) SetOutputParser(ctx context.Context, parser types.OutputParser) {
	// Support for output parser determined by specific implementation
}

// AddTools adds tools in batch
func (e *LangChainAgentEngine) AddTools(ctx context.Context, tools []types.Tool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.tools = append(e.tools, tools...)
	for _, tool := range tools {
		e.toolsMap[tool.Name()] = tool
	}
}

// Execute executes the agent (implements Agent interface)
func (e *LangChainAgentEngine) Execute(ctx context.Context, input types.AgentInput, previousRequests []types.ToolCallData) (*types.AgentResult, error) {
	startTime := time.Now()
	logger.LogExecution("LangChainAgentEngine.Execute", 0, "Starting execution",
		slog.String("input", types.TruncateString(input.String(), 100)))

	// Adapt to Agent interface, ignore previousRequests parameter
	output, err := e.ExecuteSimple(ctx, input)
	if err != nil {
		logger.LogError("LangChainAgentEngine.Execute", err)
		return nil, err
	}

	executionTime := time.Since(startTime)
	logger.LogExecution("LangChainAgentEngine.Execute", 0, "Execution completed",
		slog.Duration("duration", executionTime))

	// Note: ExecuteSimple has already updated e.totalUsage

	return &types.AgentResult{
		Output: output,
		Usage:  e.GetTotalUsage(), // Return current total usage as this run's usage (simplified)
	}, nil
}

// ExecuteStream streams agent execution (implements Agent interface)
func (e *LangChainAgentEngine) ExecuteStream(ctx context.Context, input types.AgentInput, previousRequests []types.ToolCallData) (<-chan types.StreamResult, error) {
	// Adapt to Agent interface, ignore previousRequests parameter
	outputChan, err := e.ExecuteStreamSimple(ctx, input)
	if err != nil {
		return nil, err
	}

	resultChan := make(chan types.StreamResult, 100)

	go func() {
		defer close(resultChan)

		for content := range outputChan {
			select {
			case <-ctx.Done():
				return
			default:
				resultChan <- types.StreamResult{
					Type:    "chunk",
					Content: content,
				}
			}
		}

		select {
		case <-ctx.Done():
			return
		default:
			resultChan <- types.StreamResult{
				Type: "end",
			}
		}
	}()

	return resultChan, nil
}

// Stop stops the agent engine (LangChain engine requires no special stop operation)
func (e *LangChainAgentEngine) Stop(ctx context.Context) {
	// LangChain engine requires no special stop operation
}

// GetTotalUsage gets total token usage
func (e *LangChainAgentEngine) GetTotalUsage() types.Usage {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.totalUsage
}
