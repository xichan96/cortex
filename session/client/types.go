package client

import (
	"github.com/xichan96/cortex/agent/question"
	"github.com/xichan96/cortex/session"
)

// Session-facing aliases kept in the client package so Client/ClientSession
// can use the core types. They alias the root session package types, so values
// from the two packages are interchangeable.

// Session aliases.
type (
	// Session is an alias for session.Session.
	Session = session.Session
	// SessionOption configures a Session.
	SessionOption = session.Option
)

// Event and result aliases.
type (
	// Event is an alias for session.Event.
	Event = session.Event
	// EventType identifies a session event.
	EventType = session.EventType
	// EventSource is an alias for session.EventSource.
	EventSource = session.EventSource
	// Usage is an alias for session.Usage.
	Usage = session.Usage
	// Observer is an alias for session.Observer.
	Observer = session.Observer
	// ObserverFunc is an alias for session.ObserverFunc.
	ObserverFunc = session.ObserverFunc
	// OutputObserver is an alias for session.OutputObserver.
	OutputObserver = session.OutputObserver
	// ExecuteResponse is an alias for session.ExecuteResponse.
	ExecuteResponse = session.ExecuteResponse
	// ToolCallInfo is an alias for session.ToolCallInfo.
	ToolCallInfo = session.ToolCallInfo
	// Plan is an alias for session.Plan.
	Plan = session.Plan
	// PlanStep is an alias for session.PlanStep.
	PlanStep = session.PlanStep
)

// QuestionSpec / QuestionOption are the public structured-question types
// carried on session events.
type (
	// QuestionSpec is an alias for question.Spec.
	QuestionSpec = question.Spec
	// QuestionOption is an alias for question.Option.
	QuestionOption = question.Option
)

// Event type constants, re-exported from session/session. StreamEvent* names are
// the legacy spellings of the same values.
const (
	EventTypeMessage    = session.EventTypeMessage
	EventTypeThinking   = session.EventTypeThinking
	EventTypeToolCall   = session.EventTypeToolCall
	EventTypeToolResult = session.EventTypeToolResult
	EventTypeToolStart  = session.EventTypeToolStart
	EventTypeTokenUsage = session.EventTypeTokenUsage
	EventTypeLLMUsage   = session.EventTypeLLMUsage
	EventTypeError      = session.EventTypeError
	EventTypeDone       = session.EventTypeDone
	EventTypeApproved   = session.EventTypeApproved
	EventTypeApproval   = session.EventTypeApproval
	EventTypePlan       = session.EventTypePlan
	EventTypePlanStep   = session.EventTypePlanStep
	EventTypeQuestion   = session.EventTypeQuestion

	StreamEventContent    = session.EventTypeMessage
	StreamEventReasoning  = session.EventTypeThinking
	StreamEventToolCall   = session.EventTypeToolCall
	StreamEventToolResult = session.EventTypeToolResult
	StreamEventError      = session.EventTypeError
	StreamEventDone       = session.EventTypeDone
	StreamEventApproval   = session.EventTypeApproval

	EventSourceUser     = session.EventSourceUser
	EventSourceSubagent = session.EventSourceSubagent
)

// StreamEvent is the legacy name for Event.
type StreamEvent = session.Event

// WithInputBufferSize sets the capacity of the session input channel.
func WithInputBufferSize(size int) SessionOption {
	return session.WithInputBufferSize(size)
}

// WithOutputBufferSize sets the capacity of the session output channel.
func WithOutputBufferSize(size int) SessionOption {
	return session.WithOutputBufferSize(size)
}

// WithQueueEnabled turns on the turn queue with the given size and pending
// limit.
func WithQueueEnabled(maxSize, maxPending int) SessionOption {
	return session.WithQueueEnabled(maxSize, maxPending)
}

// WithPlannerEnabled configures the planner prompt and automatic approval.
func WithPlannerEnabled(enabled bool, prompt string, autoApprove bool) SessionOption {
	return session.WithPlannerEnabled(enabled, prompt, autoApprove)
}
