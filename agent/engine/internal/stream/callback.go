package stream

import (
	"sync"
	"time"

	"github.com/xichan96/cortex/agent/types"
)

// Callback wraps a types.ToolCallback to also send tool lifecycle events to a
// stream result sender. Events are dropped after Close so a late tool
// goroutine cannot write to a finished turn.
type Callback struct {
	userCallback  types.ToolCallback
	resultSender  func(types.StreamResult)
	mu            sync.Mutex
	toolCallState map[string]time.Time // toolCallID -> startTime
	closed        bool
}

// NewToolCallback creates a callback that forwards to userCallback (which may
// be nil) and sends events through sender.
func NewToolCallback(userCallback types.ToolCallback, sender func(types.StreamResult)) *Callback {
	return &Callback{
		userCallback:  userCallback,
		resultSender:  sender,
		toolCallState: make(map[string]time.Time),
	}
}

// Close stops event delivery and clears the per-call start times.
func (c *Callback) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	c.toolCallState = make(map[string]time.Time)
}

func (c *Callback) sendEvent(event *types.ToolEvent) {
	if c.closed || c.resultSender == nil {
		return
	}
	c.resultSender(types.StreamResult{
		Type:      "tool_event",
		ToolEvent: event,
	})
}

func (c *Callback) OnToolCall(toolName string, toolCallID string, input map[string]interface{}) {
	c.sendEvent(&types.ToolEvent{
		Event:      types.StreamEventToolCall,
		ToolName:   toolName,
		ToolCallID: toolCallID,
		State:      types.ToolStatePending,
		Input:      input,
	})
	if c.userCallback != nil {
		c.userCallback.OnToolCall(toolName, toolCallID, input)
	}
}

func (c *Callback) OnToolInputStart(toolName string, toolCallID string, input map[string]interface{}) {
	c.mu.Lock()
	c.toolCallState[toolCallID] = time.Now()
	c.mu.Unlock()

	c.sendEvent(&types.ToolEvent{
		Event:      types.StreamEventToolInputStart,
		ToolName:   toolName,
		ToolCallID: toolCallID,
		State:      types.ToolStateRunning,
		Input:      input,
	})
	if c.userCallback != nil {
		c.userCallback.OnToolInputStart(toolName, toolCallID, input)
	}
}

func (c *Callback) OnToolInputEnd(toolName string, toolCallID string, input map[string]interface{}) {
	c.sendEvent(&types.ToolEvent{
		Event:      types.StreamEventToolInputEnd,
		ToolName:   toolName,
		ToolCallID: toolCallID,
		State:      types.ToolStateRunning,
		Input:      input,
	})
	if c.userCallback != nil {
		c.userCallback.OnToolInputEnd(toolName, toolCallID, input)
	}
}

func (c *Callback) OnToolResult(toolName string, toolCallID string, output interface{}) {
	duration := c.takeDuration(toolCallID)
	c.sendEvent(&types.ToolEvent{
		Event:      types.StreamEventToolResult,
		ToolName:   toolName,
		ToolCallID: toolCallID,
		State:      types.ToolStateCompleted,
		Output:     output,
		Duration:   duration,
	})
	if c.userCallback != nil {
		c.userCallback.OnToolResult(toolName, toolCallID, output)
	}
}

func (c *Callback) OnToolError(toolName string, toolCallID string, err error) {
	errMsg := ""
	if err != nil {
		errMsg = err.Error()
	}
	duration := c.takeDuration(toolCallID)
	c.sendEvent(&types.ToolEvent{
		Event:      types.StreamEventToolError,
		ToolName:   toolName,
		ToolCallID: toolCallID,
		State:      types.ToolStateError,
		Error:      errMsg,
		Duration:   duration,
	})
	if c.userCallback != nil {
		c.userCallback.OnToolError(toolName, toolCallID, err)
	}
}

// takeDuration returns the time since OnToolInputStart for toolCallID and
// forgets the start time.
func (c *Callback) takeDuration(toolCallID string) time.Duration {
	var duration time.Duration
	c.mu.Lock()
	if start, ok := c.toolCallState[toolCallID]; ok {
		duration = time.Since(start)
		delete(c.toolCallState, toolCallID)
	}
	c.mu.Unlock()
	return duration
}
