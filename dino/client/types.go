package client

import (
	"github.com/xichan96/cortex/agent/question"
	"github.com/xichan96/cortex/dino/session"
)

// Session-facing aliases kept in the client package so Client/ClientSession
// can speak in dino terms. The root dino package re-exports them, so hosts
// that imported dino.Event (etc.) keep working.

// Session aliases.
type (
	Session       = session.Session
	SessionOption = session.Option
)

// Event and result aliases.
type (
	Event           = session.Event
	EventType       = session.EventType
	EventSource     = session.EventSource
	Usage           = session.Usage
	Observer        = session.Observer
	ObserverFunc    = session.ObserverFunc
	OutputObserver  = session.OutputObserver
	ExecuteResponse = session.ExecuteResponse
	ToolCallInfo    = session.ToolCallInfo
	Plan            = session.Plan
	PlanStep        = session.PlanStep
)

// QuestionSpec / QuestionOption are the public structured-question types
// carried on session events.
type (
	QuestionSpec   = question.Spec
	QuestionOption = question.Option
)

// Event type constants, re-exported from dino/session. StreamEvent* names are
// the legacy spellings of the same values.
const (
	EventTypeMessage    = session.EventTypeMessage
	EventTypeThinking   = session.EventTypeThinking
	EventTypeToolCall   = session.EventTypeToolCall
	EventTypeToolResult = session.EventTypeToolResult
	EventTypeToolStart  = session.EventTypeToolStart
	EventTypeTokenUsage = session.EventTypeTokenUsage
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
