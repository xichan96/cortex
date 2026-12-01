package factory

import (
	"github.com/xichan96/cortex/dino/client"
	"github.com/xichan96/cortex/dino/config"
	"github.com/xichan96/cortex/dino/factory/internal/homecfg"
	"github.com/xichan96/cortex/dino/policy"
)

// This file keeps the factory package source and its internal tests close to
// the historical dino package spelling (Config, Event, ...) without importing
// the facade package (which would be a cycle). New code should import
// dino/config and dino/client directly.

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

type Resource = homecfg.Resource
type HomeResources = homecfg.HomeResources

const (
	ResourceScopeUser    = homecfg.ResourceScopeUser
	ResourceScopeProject = homecfg.ResourceScopeProject
)

// --- dino/policy -----------------------------------------------------------

type CommandPolicy = policy.CommandPolicy
type CommandDecision = policy.CommandDecision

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
