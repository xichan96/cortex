// Package factory assembles the session runtime: configuration wiring,
// tool and skill setup, approvals, transcripts, and session creation.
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
	// Config is the session stack configuration.
	Config = config.Config
	// TranscriptConfig is an alias for config.TranscriptConfig.
	TranscriptConfig = config.TranscriptConfig
	// ToolPipelineConfig is an alias for config.ToolPipelineConfig.
	ToolPipelineConfig = config.ToolPipelineConfig
	// HomeConfig is an alias for config.HomeConfig.
	HomeConfig = config.HomeConfig
	// TraceConfig is an alias for config.TraceConfig.
	TraceConfig = config.TraceConfig
	// MemoryConfig is an alias for config.MemoryConfig.
	MemoryConfig = config.MemoryConfig
	// PromptCachingConfig is an alias for config.PromptCachingConfig.
	PromptCachingConfig = config.PromptCachingConfig
	// MemLongTermConfig is an alias for config.MemLongTermConfig.
	MemLongTermConfig = config.MemLongTermConfig
	// PlannerModeConfig is an alias for config.PlannerModeConfig.
	PlannerModeConfig = config.PlannerModeConfig
	// ProviderConfig is an alias for config.ProviderConfig.
	ProviderConfig = config.ProviderConfig
	// SkillsConfig is an alias for config.SkillsConfig.
	SkillsConfig = config.SkillsConfig
	// ToolConfig is an alias for config.ToolConfig.
	ToolConfig = config.ToolConfig
	// LoopDetectionConfig is an alias for config.LoopDetectionConfig.
	LoopDetectionConfig = config.LoopDetectionConfig
	// MCPConfig is an alias for config.MCPConfig.
	MCPConfig = config.MCPConfig
	// MCPServerConfig is an alias for config.MCPServerConfig.
	MCPServerConfig = config.MCPServerConfig
	// OAuthConfig is an alias for config.OAuthConfig.
	OAuthConfig = config.OAuthConfig
	// BudgetConfig is an alias for config.BudgetConfig.
	BudgetConfig = config.BudgetConfig
	// LLMProviderFactory is an alias for config.LLMProviderFactory.
	LLMProviderFactory = config.LLMProviderFactory
	// ProviderError is an alias for config.ProviderError.
	ProviderError = config.ProviderError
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
	// Resource is an alias for homecfg.Resource.
	Resource = homecfg.Resource
	// HomeResources is an alias for homecfg.HomeResources.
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
	// CommandPolicy classifies shell commands before execution.
	CommandPolicy = policy.CommandPolicy
	// CommandDecision is an alias for policy.CommandDecision.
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
	// Session is the host-facing session handle.
	Session = client.Session
	// SessionOption is an alias for client.SessionOption.
	SessionOption = client.SessionOption
	// Event is an alias for client.Event.
	Event = client.Event
	// EventType is an alias for client.EventType.
	EventType = client.EventType
	// EventSource is an alias for client.EventSource.
	EventSource = client.EventSource
	// Usage is an alias for client.Usage.
	Usage = client.Usage
	// Observer is an alias for client.Observer.
	Observer = client.Observer
	// ObserverFunc is an alias for client.ObserverFunc.
	ObserverFunc = client.ObserverFunc
	// OutputObserver is an alias for client.OutputObserver.
	OutputObserver = client.OutputObserver
	// ExecuteResponse is an alias for client.ExecuteResponse.
	ExecuteResponse = client.ExecuteResponse
	// ToolCallInfo is an alias for client.ToolCallInfo.
	ToolCallInfo = client.ToolCallInfo
	// Plan is an alias for client.Plan.
	Plan = client.Plan
	// PlanStep is an alias for client.PlanStep.
	PlanStep = client.PlanStep
	// StreamEvent is an alias for client.StreamEvent.
	StreamEvent = client.StreamEvent
	// Skill is an alias for client.Skill.
	Skill = client.Skill
	// StreamEventSender is an alias for client.StreamEventSender.
	StreamEventSender = client.StreamEventSender
	// Factory is an alias for client.Factory.
	Factory = client.Factory
	// Client is an alias for client.Client.
	Client = client.Client
	// ClientOption is an alias for client.ClientOption.
	ClientOption = client.ClientOption
	// ClientSession is an alias for client.ClientSession.
	ClientSession = client.ClientSession
	// SessionLister is an alias for client.SessionLister.
	SessionLister = client.SessionLister
	// EventHandler is an alias for client.EventHandler.
	EventHandler = client.EventHandler
	// HandlerBuilder is an alias for client.HandlerBuilder.
	HandlerBuilder = client.HandlerBuilder
	// BusEvent is an alias for client.BusEvent.
	BusEvent = client.BusEvent
	// Bus is an alias for client.Bus.
	Bus = client.Bus
	// TurnObservation is an alias for client.TurnObservation.
	TurnObservation = client.TurnObservation
	// TurnCanceledError is an alias for client.TurnCanceledError.
	TurnCanceledError = client.TurnCanceledError
	// TurnSessionClosedError is an alias for client.TurnSessionClosedError.
	TurnSessionClosedError = client.TurnSessionClosedError
	// SessionRuntime is an alias for client.SessionRuntime.
	SessionRuntime = client.SessionRuntime
)

// Bus event constants re-exported from session/client.
const (
	EventTypeMessage    = client.EventTypeMessage
	EventTypeThinking   = client.EventTypeThinking
	EventTypeToolCall   = client.EventTypeToolCall
	EventTypeToolResult = client.EventTypeToolResult
	EventTypeToolStart  = client.EventTypeToolStart
	EventTypeTokenUsage = client.EventTypeTokenUsage
	EventTypeLLMUsage   = client.EventTypeLLMUsage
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
