// Package dino is the session stack facade.
//
// The implementation now lives in focused subpackages (config, client,
// factory, policy) and the sandbox tool wrappers live in dino/sandbox. This
// file only re-exports the historical API with type aliases and forwarding
// functions, so existing hosts can keep importing dino; new code should import
// the subpackage directly.
package dino

import (
	"context"
	"time"

	"github.com/xichan96/cortex/agent/approval"
	"github.com/xichan96/cortex/agent/extensions"
	"github.com/xichan96/cortex/agent/hooks"
	"github.com/xichan96/cortex/agent/question"
	agentskills "github.com/xichan96/cortex/agent/skills"
	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/dino/chatstore"
	"github.com/xichan96/cortex/dino/client"
	"github.com/xichan96/cortex/dino/config"
	"github.com/xichan96/cortex/dino/factory"
	"github.com/xichan96/cortex/dino/policy"
	"github.com/xichan96/cortex/dino/sandbox"
	dinoTools "github.com/xichan96/cortex/dino/tools"
)

// --- dino/config -----------------------------------------------------------

type Config = config.Config
type TranscriptConfig = config.TranscriptConfig
type ToolPipelineConfig = config.ToolPipelineConfig
type HomeConfig = config.HomeConfig
type TraceConfig = config.TraceConfig
type MemoryConfig = config.MemoryConfig
type PromptCachingConfig = config.PromptCachingConfig
type MemLongTermConfig = config.MemLongTermConfig
type PlannerModeConfig = config.PlannerModeConfig
type ProviderConfig = config.ProviderConfig
type SkillsConfig = config.SkillsConfig
type ToolConfig = config.ToolConfig
type LoopDetectionConfig = config.LoopDetectionConfig
type MCPConfig = config.MCPConfig
type MCPServerConfig = config.MCPServerConfig
type OAuthConfig = config.OAuthConfig
type BudgetConfig = config.BudgetConfig
type LLMProviderFactory = config.LLMProviderFactory
type ProviderError = config.ProviderError

const (
	AnthropicProviderType = config.AnthropicProviderType
	OpenAIProviderType    = config.OpenAIProviderType

	ToolPipelineAuthorizerAllowAll = config.ToolPipelineAuthorizerAllowAll
	ToolPipelineAuthorizerApproval = config.ToolPipelineAuthorizerApproval

	ErrProviderNotFound = config.ErrProviderNotFound
)

func DefaultConfig() *Config { return config.DefaultConfig() }

func CloneConfig(cfg *Config) (*Config, error) { return config.CloneConfig(cfg) }

func ValidateConfig(cfg *Config) error { return config.ValidateConfig(cfg) }

func RegisterLLMProvider(name string, f LLMProviderFactory) { config.RegisterLLMProvider(name, f) }

func GetRegisteredProviders() []string { return config.GetRegisteredProviders() }

func ClearProviderRegistry() { config.ClearProviderRegistry() }

func ConfigurePromptCache(provider types.LLMProvider, opts types.PromptCacheOptions) {
	config.ConfigurePromptCache(provider, opts)
}

// NewAnthropicModelProvider builds the built-in Anthropic-capable provider.
func NewAnthropicModelProvider(cfg *Config) (types.LLMProvider, error) {
	return config.NewAnthropicModelProvider(cfg)
}

// NewOpenAIModelProvider builds the built-in OpenAI-compatible provider.
func NewOpenAIModelProvider(cfg *Config) (types.LLMProvider, error) {
	return config.NewOpenAIModelProvider(cfg)
}

// --- dino/policy -----------------------------------------------------------

type CommandPolicy = policy.CommandPolicy
type CommandDecision = policy.CommandDecision

const (
	CommandAllow = policy.CommandAllow
	CommandAsk   = policy.CommandAsk
	CommandDeny  = policy.CommandDeny
)

// --- dino/client -----------------------------------------------------------

type Session = client.Session
type SessionOption = client.SessionOption
type Event = client.Event
type EventType = client.EventType
type EventSource = client.EventSource
type Usage = client.Usage
type Observer = client.Observer
type ObserverFunc = client.ObserverFunc
type OutputObserver = client.OutputObserver
type ExecuteResponse = client.ExecuteResponse
type ToolCallInfo = client.ToolCallInfo
type Plan = client.Plan
type PlanStep = client.PlanStep
type StreamEvent = client.StreamEvent
type Skill = client.Skill
type StreamEventSender = client.StreamEventSender
type DinoFactory = client.DinoFactory
type Client = client.Client
type ClientOption = client.ClientOption
type ClientSession = client.ClientSession
type SessionLister = client.SessionLister
type EventHandler = client.EventHandler
type HandlerBuilder = client.HandlerBuilder
type BusEvent = client.BusEvent
type Bus = client.Bus
type TurnObservation = client.TurnObservation
type TurnCanceledError = client.TurnCanceledError
type TurnSessionClosedError = client.TurnSessionClosedError
type SessionRuntime = client.SessionRuntime

const (
	EventTypeMessage    = client.EventTypeMessage
	EventTypeThinking   = client.EventTypeThinking
	EventTypeToolCall   = client.EventTypeToolCall
	EventTypeToolResult = client.EventTypeToolResult
	EventTypeToolStart  = client.EventTypeToolStart
	EventTypeTokenUsage = client.EventTypeTokenUsage
	EventTypeError      = client.EventTypeError
	EventTypeDone       = client.EventTypeDone
	EventTypeApproved   = client.EventTypeApproved
	EventTypeApproval   = client.EventTypeApproval
	EventTypePlan       = client.EventTypePlan
	EventTypePlanStep   = client.EventTypePlanStep
	EventTypeQuestion   = client.EventTypeQuestion

	StreamEventContent    = client.StreamEventContent
	StreamEventReasoning  = client.StreamEventReasoning
	StreamEventToolCall   = client.StreamEventToolCall
	StreamEventToolResult = client.StreamEventToolResult
	StreamEventError      = client.StreamEventError
	StreamEventDone       = client.StreamEventDone
	StreamEventApproval   = client.StreamEventApproval

	EventSourceUser     = client.EventSourceUser
	EventSourceSubagent = client.EventSourceSubagent

	EventSessionCreated = client.EventSessionCreated
	EventSessionUpdated = client.EventSessionUpdated
	EventSessionDeleted = client.EventSessionDeleted
	EventSessionError   = client.EventSessionError

	EventMessageCreated = client.EventMessageCreated
	EventMessageUpdated = client.EventMessageUpdated
	EventMessageDeleted = client.EventMessageDeleted

	EventToolInvoked = client.EventToolInvoked
	EventToolResult  = client.EventToolResult
	EventToolError   = client.EventToolError

	EventUsageUpdated = client.EventUsageUpdated

	EventApprovalRequired = client.EventApprovalRequired
	EventApprovalGiven    = client.EventApprovalGiven
	EventApprovalDenied   = client.EventApprovalDenied

	EventPermissionAsked = client.EventPermissionAsked
	EventPermissionReply = client.EventPermissionReply
)

func WithInputBufferSize(size int) SessionOption {
	return client.WithInputBufferSize(size)
}

func WithOutputBufferSize(size int) SessionOption {
	return client.WithOutputBufferSize(size)
}

func WithQueueEnabled(maxSize, maxPending int) SessionOption {
	return client.WithQueueEnabled(maxSize, maxPending)
}

func WithPlannerEnabled(enabled bool, prompt string, autoApprove bool) SessionOption {
	return client.WithPlannerEnabled(enabled, prompt, autoApprove)
}

func NewClient(f DinoFactory, opts ...ClientOption) *Client { return client.NewClient(f, opts...) }

func WithSessionBufferSize(size int) ClientOption {
	return client.WithSessionBufferSize(size)
}

func WithSessionQueueEnabled(maxSize, maxPending int) ClientOption {
	return client.WithSessionQueueEnabled(maxSize, maxPending)
}

func NewAgentInput(text string) types.AgentInput { return client.NewAgentInput(text) }

func NewBus() *Bus { return client.NewBus() }

func Publish(eventType string, sessionID string, data interface{}) {
	client.Publish(eventType, sessionID, data)
}

func Subscribe(eventType string, handler func(BusEvent)) { client.Subscribe(eventType, handler) }

func SubscribeAsync(eventType string, handler func(BusEvent), transactional bool) {
	client.SubscribeAsync(eventType, handler, transactional)
}

func SubscribeOnce(eventType string, handler func(BusEvent)) {
	client.SubscribeOnce(eventType, handler)
}

func SubscribeOnceAsync(eventType string, handler func(BusEvent)) {
	client.SubscribeOnceAsync(eventType, handler)
}

func Unsubscribe(eventType string, handler func(BusEvent)) bool {
	return client.Unsubscribe(eventType, handler)
}

func HasSubscribers(eventType string) bool { return client.HasSubscribers(eventType) }

func WaitAsync() { client.WaitAsync() }

func GetGlobalBus() *Bus { return client.GetGlobalBus() }

func SetGlobalBus(bus *Bus) { client.SetGlobalBus(bus) }

func ObserveOneUserTurn(ctx context.Context, s *Session, in types.AgentInput) (*TurnObservation, bool, error) {
	return client.ObserveOneUserTurn(ctx, s, in)
}

func NewSessionRuntime(cs *ClientSession) *SessionRuntime { return client.NewSessionRuntime(cs) }

// --- dino/sandbox ----------------------------------------------------------

type SandboxedBashTool = sandbox.SandboxedBashTool
type SandboxedReadFileTool = sandbox.SandboxedReadFileTool
type SandboxedWriteFileTool = sandbox.SandboxedWriteFileTool

func WrapToolWithSandbox(tool types.Tool, sb sandbox.Sandbox) (types.Tool, bool) {
	return sandbox.WrapToolWithSandbox(tool, sb)
}

func NewSandboxedBashTool(inner types.Tool, sb sandbox.Sandbox) *SandboxedBashTool {
	return sandbox.NewSandboxedBashTool(inner, sb)
}

func NewSandboxedReadFileTool(inner types.Tool, sb sandbox.Sandbox) *SandboxedReadFileTool {
	return sandbox.NewSandboxedReadFileTool(inner, sb)
}

func NewSandboxedWriteFileTool(inner types.Tool, sb sandbox.Sandbox) *SandboxedWriteFileTool {
	return sandbox.NewSandboxedWriteFileTool(inner, sb)
}

// --- dino/factory ----------------------------------------------------------

// QuestionSpec / QuestionOption are the public structured-question types
// carried on session events.
type QuestionSpec = question.Spec
type QuestionOption = question.Option

type Message = factory.Message
type MessageRole = factory.MessageRole
type MessageMetadata = factory.MessageMetadata
type MessageTime = factory.MessageTime
type MessageError = factory.MessageError
type ToolMeta = factory.ToolMeta
type ToolMetaTime = factory.ToolMetaTime
type AssistantMeta = factory.AssistantMeta
type AssistantPath = factory.AssistantPath
type TokenInfo = factory.TokenInfo
type TokenCache = factory.TokenCache
type Part = factory.Part
type TextPart = factory.TextPart
type ReasoningPart = factory.ReasoningPart
type ToolInvocationPart = factory.ToolInvocationPart
type SourceURLPart = factory.SourceURLPart
type FilePart = factory.FilePart
type StepStartPart = factory.StepStartPart
type ToolInvocation = factory.ToolInvocation
type ToolInvocationState = factory.ToolInvocationState

const (
	RoleUser      = factory.RoleUser
	RoleAssistant = factory.RoleAssistant

	ToolStateCall        = factory.ToolStateCall
	ToolStatePartialCall = factory.ToolStatePartialCall
	ToolStateResult      = factory.ToolStateResult
)

func NewMessage(id string, role MessageRole, sessionID string) *Message {
	return factory.NewMessage(id, role, sessionID)
}

type ExecuteRequest = factory.ExecuteRequest
type FileAttachment = factory.FileAttachment
type DefinedTool = factory.DefinedTool
type ToolDefinition = factory.ToolDefinition
type ToolMetadataExt = factory.ToolMetadataExt
type ToolContext = factory.ToolContext
type MessageInfo = factory.MessageInfo
type PartInfo = factory.PartInfo
type ToolState = factory.ToolState
type ToolTime = factory.ToolTime
type ToolResult = factory.ToolResult
type ToolExecutor = factory.ToolExecutor
type PermissionRequest = factory.PermissionRequest
type ApprovalStore = factory.ApprovalStore
type ApprovalSender = factory.ApprovalSender
type ApprovalError = factory.ApprovalError
type ApprovalRejectedError = factory.ApprovalRejectedError
type ApprovalTool = factory.ApprovalTool
type ExternalPathApprovalTool = factory.ExternalPathApprovalTool
type FactoryOption = factory.FactoryOption
type SessionToolPolicy = factory.SessionToolPolicy
type SessionToolPolicyProvider = factory.SessionToolPolicyProvider
type SessionSystemPromptProvider = factory.SessionSystemPromptProvider
type SessionSkillFilter = factory.SessionSkillFilter
type SessionToolSchemaProvider = factory.SessionToolSchemaProvider
type Resource = factory.Resource
type HomeResources = factory.HomeResources

type Budget = factory.Budget
type Cost = factory.Cost
type BudgetRequest = factory.BudgetRequest
type BudgetResult = factory.BudgetResult
type BudgetState = factory.BudgetState

type ExtensionSessionPayload = factory.ExtensionSessionPayload
type ExtensionTurnPayload = factory.ExtensionTurnPayload
type ExtensionMessagePayload = factory.ExtensionMessagePayload
type ExtensionToolPayload = factory.ExtensionToolPayload

const (
	ErrApprovalTimeout      = factory.ErrApprovalTimeout
	ErrApprovalNotAvailable = factory.ErrApprovalNotAvailable

	ResourceScopeUser    = factory.ResourceScopeUser
	ResourceScopeProject = factory.ResourceScopeProject
)

func NewDinoFactory(cfg *Config, opts ...FactoryOption) (DinoFactory, error) {
	return factory.NewDinoFactory(cfg, opts...)
}

func NewDefinedTool(id, name, description string, executor ToolExecutor) *DefinedTool {
	return factory.NewDefinedTool(id, name, description, executor)
}

func DefinedToolFromAgent(agentTool types.Tool) *DefinedTool {
	return factory.DefinedToolFromAgent(agentTool)
}

func DefinedToolFromJSON(jsonStr string) (*DefinedTool, error) {
	return factory.DefinedToolFromJSON(jsonStr)
}

func NewApprovalStore(timeout time.Duration) *ApprovalStore {
	return factory.NewApprovalStore(timeout)
}

func NewApprovalTool(inner types.Tool, sessionID string, store *ApprovalStore, dangerous map[string]bool) *ApprovalTool {
	return factory.NewApprovalTool(inner, sessionID, store, dangerous)
}

func NewExternalPathApprovalTool(inner types.Tool, workspace, sessionID string, store *ApprovalStore, extraReadRoots ...string) *ExternalPathApprovalTool {
	return factory.NewExternalPathApprovalTool(inner, workspace, sessionID, store, extraReadRoots...)
}

func NewBudget(cfg *BudgetConfig) Budget { return factory.NewBudget(cfg) }

func PolicyForSkill(index *agentskills.Index, name string) (agentskills.SkillPolicy, bool) {
	return factory.PolicyForSkill(index, name)
}

func ApplySkillPolicy(tools []types.Tool, skillPolicy agentskills.SkillPolicy) []types.Tool {
	return factory.ApplySkillPolicy(tools, skillPolicy)
}

func RestrictToolNames(available, allowed []string) []string {
	return factory.RestrictToolNames(available, allowed)
}

func WithStreamEventSender(sender StreamEventSender) FactoryOption {
	return factory.WithStreamEventSender(sender)
}

func WithApprovalSender(sender ApprovalSender) FactoryOption {
	return factory.WithApprovalSender(sender)
}

func WithUIBridge(b approval.Bridge) FactoryOption { return factory.WithUIBridge(b) }

func WithSessionTools(fn func(sessionID string) []types.Tool) FactoryOption {
	return factory.WithSessionTools(fn)
}

func WithCommandPolicy(commandPolicy CommandPolicy) FactoryOption {
	return factory.WithCommandPolicy(commandPolicy)
}

func WithSkillObserver(obs dinoTools.SkillObserver) FactoryOption {
	return factory.WithSkillObserver(obs)
}

func WithHooks(h hooks.Hooks) FactoryOption { return factory.WithHooks(h) }

func WithMemoryProvider(p chatstore.Provider) FactoryOption {
	return factory.WithMemoryProvider(p)
}

func WithExtensionRegistry(reg *extensions.Registry) FactoryOption {
	return factory.WithExtensionRegistry(reg)
}

func WithSessionToolPolicy(provider SessionToolPolicyProvider) FactoryOption {
	return factory.WithSessionToolPolicy(provider)
}

func WithSessionSystemPrompt(provider SessionSystemPromptProvider) FactoryOption {
	return factory.WithSessionSystemPrompt(provider)
}

func WithSessionSkillFilter(filter SessionSkillFilter) FactoryOption {
	return factory.WithSessionSkillFilter(filter)
}

func WithSessionToolSchema(provider SessionToolSchemaProvider) FactoryOption {
	return factory.WithSessionToolSchema(provider)
}
