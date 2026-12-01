package client

import (
	"github.com/xichan96/cortex/agent/question"
	"github.com/xichan96/cortex/dino/session"
)

// Session-facing aliases kept in the client package so Client/ClientSession
// can speak in dino terms. The root dino package re-exports them, so hosts
// that imported dino.Event (etc.) keep working.

type Session = session.Session
type SessionOption = session.Option

type Event = session.Event
type EventType = session.EventType
type EventSource = session.EventSource
type Usage = session.Usage
type Observer = session.Observer
type ObserverFunc = session.ObserverFunc
type OutputObserver = session.OutputObserver
type ExecuteResponse = session.ExecuteResponse
type ToolCallInfo = session.ToolCallInfo
type Plan = session.Plan
type PlanStep = session.PlanStep

// QuestionSpec / QuestionOption are the public structured-question types
// carried on session events.
type QuestionSpec = question.Spec
type QuestionOption = question.Option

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

type StreamEvent = session.Event

func WithInputBufferSize(size int) SessionOption {
	return session.WithInputBufferSize(size)
}

func WithOutputBufferSize(size int) SessionOption {
	return session.WithOutputBufferSize(size)
}

func WithQueueEnabled(maxSize, maxPending int) SessionOption {
	return session.WithQueueEnabled(maxSize, maxPending)
}

func WithPlannerEnabled(enabled bool, prompt string, autoApprove bool) SessionOption {
	return session.WithPlannerEnabled(enabled, prompt, autoApprove)
}
