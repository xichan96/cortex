package factory

import (
	"github.com/xichan96/cortex/session/client"
	"github.com/xichan96/cortex/session/config"
	"github.com/xichan96/cortex/session/factory/internal/homecfg"
	"github.com/xichan96/cortex/session/policy"
)

// This file re-exports config, client and policy helpers from the factory
// package so factory sources and tests can name them without repeating
// qualified imports. New code should import session/config, session/client and
// session/policy directly.

// --- session/config -----------------------------------------------------------

// Configuration aliases re-exported from session/config.
type (
	Config              = config.Config
	TranscriptConfig    = config.TranscriptConfig
	ToolPipelineConfig  = config.ToolPipelineConfig
	HomeConfig          = config.HomeConfig
	TraceConfig         = config.TraceConfig
	MemoryConfig        = config.MemoryConfig
	PromptCachingConfig = config.PromptCachingConfig
	MemLongTermConfig   = config.MemLongTermConfig
	PlannerModeConfig   = config.PlannerModeConfig
	ProviderConfig      = config.ProviderConfig
	SkillsConfig        = config.SkillsConfig
	ToolConfig          = config.ToolConfig
	LoopDetectionConfig = config.LoopDetectionConfig
	MCPConfig           = config.MCPConfig
	MCPServerConfig     = config.MCPServerConfig
	OAuthConfig         = config.OAuthConfig
	BudgetConfig        = config.BudgetConfig
	LLMProviderFactory  = config.LLMProviderFactory
	ProviderError       = config.ProviderError
)

// Configuration constant aliases re-exported from session/config.
const (
	AnthropicProviderType = config.AnthropicProviderType
	OpenAIProviderType    = config.OpenAIProviderType

	ToolPipelineAuthorizerAllowAll = config.ToolPipelineAuthorizerAllowAll
	ToolPipelineAuthorizerApproval = config.ToolPipelineAuthorizerApproval

	ErrProviderNotFound = config.ErrProviderNotFound
)

// Configuration function aliases re-exported from session/config.
var (
	DefaultConfig             = config.DefaultConfig
	CloneConfig               = config.CloneConfig
	ValidateConfig            = config.ValidateConfig
	RegisterLLMProvider       = config.RegisterLLMProvider
	GetRegisteredProviders    = config.GetRegisteredProviders
	ClearProviderRegistry     = config.ClearProviderRegistry
	ConfigurePromptCache      = config.ConfigurePromptCache
	NewAnthropicModelProvider = config.NewAnthropicModelProvider
	NewOpenAIModelProvider    = config.NewOpenAIModelProvider

	createLLMProvider = config.CreateLLMProvider
)

// --- home discovery (internal/homecfg) --------------------------------------

// Agent-home resource aliases re-exported from internal/homecfg.
type (
	Resource      = homecfg.Resource
	HomeResources = homecfg.HomeResources
)

// Resource scope constants re-exported from internal/homecfg.
const (
	ResourceScopeUser    = homecfg.ResourceScopeUser
	ResourceScopeProject = homecfg.ResourceScopeProject
)

// --- session/policy -----------------------------------------------------------

// Command policy aliases re-exported from session/policy.
type (
	CommandPolicy   = policy.CommandPolicy
	CommandDecision = policy.CommandDecision
)

// Command decision constants re-exported from session/policy.
const (
	CommandAllow = policy.CommandAllow
	CommandAsk   = policy.CommandAsk
	CommandDeny  = policy.CommandDeny
)

var (
	wrapCommandPolicyTool    = policy.WrapTool
	normalizeCommandDecision = policy.NormalizeDecision
	commandPolicyReason      = policy.Reason
	commandFromCall          = policy.CommandFromCall
)

// --- session/client -----------------------------------------------------------

// Client and session type aliases re-exported from session/client.
type (
	Session                = client.Session
	SessionOption          = client.SessionOption
	Event                  = client.Event
	EventType              = client.EventType
	EventSource            = client.EventSource
	Usage                  = client.Usage
	Observer               = client.Observer
	ObserverFunc           = client.ObserverFunc
	OutputObserver         = client.OutputObserver
	ExecuteResponse        = client.ExecuteResponse
	ToolCallInfo           = client.ToolCallInfo
	Plan                   = client.Plan
	PlanStep               = client.PlanStep
	StreamEvent            = client.StreamEvent
	Skill                  = client.Skill
	StreamEventSender      = client.StreamEventSender
	Factory                = client.Factory
	Client                 = client.Client
	ClientOption           = client.ClientOption
	ClientSession          = client.ClientSession
	SessionLister          = client.SessionLister
	EventHandler           = client.EventHandler
	HandlerBuilder         = client.HandlerBuilder
	BusEvent               = client.BusEvent
	Bus                    = client.Bus
	TurnObservation        = client.TurnObservation
	TurnCanceledError      = client.TurnCanceledError
	TurnSessionClosedError = client.TurnSessionClosedError
	SessionRuntime         = client.SessionRuntime
)

// Bus event constants re-exported from session/client.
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

// Client constructor and bus function aliases re-exported from session/client.
var (
	WithInputBufferSize     = client.WithInputBufferSize
	WithOutputBufferSize    = client.WithOutputBufferSize
	WithQueueEnabled        = client.WithQueueEnabled
	WithPlannerEnabled      = client.WithPlannerEnabled
	NewClient               = client.NewClient
	WithSessionBufferSize   = client.WithSessionBufferSize
	WithSessionQueueEnabled = client.WithSessionQueueEnabled
	NewAgentInput           = client.NewAgentInput
	NewBus                  = client.NewBus
	Publish                 = client.Publish
	Subscribe               = client.Subscribe
	SubscribeAsync          = client.SubscribeAsync
	SubscribeOnce           = client.SubscribeOnce
	SubscribeOnceAsync      = client.SubscribeOnceAsync
	Unsubscribe             = client.Unsubscribe
	HasSubscribers          = client.HasSubscribers
	WaitAsync               = client.WaitAsync
	GetGlobalBus            = client.GetGlobalBus
	SetGlobalBus            = client.SetGlobalBus
	ObserveOneUserTurn      = client.ObserveOneUserTurn
	NewSessionRuntime       = client.NewSessionRuntime
)
