package types

import (
	"strings"
)

type AgentStopCause string

const (
	AgentStopCauseNone          AgentStopCause = ""
	AgentStopCauseMaxIterations AgentStopCause = "max_iterations"
	AgentStopCauseContextWindow AgentStopCause = "context_window"
	AgentStopCauseDoomLoop      AgentStopCause = "doom_loop"
	// AgentStopCauseLength 表示模型回复因达到单次输出 token 上限（max_tokens）
	// 而被截断（model.StopReasonLength）。调用方据此提示截断，避免把没有正文
	// 的截断响应误判成“模型返回空回复”。
	AgentStopCauseLength AgentStopCause = "length"
)

func StopCauseFromChatError(err error) AgentStopCause {
	if err == nil {
		return AgentStopCauseNone
	}
	s := strings.ToLower(err.Error())
	if strings.Contains(s, "context length") || strings.Contains(s, "context window") {
		return AgentStopCauseContextWindow
	}
	if strings.Contains(s, "maximum context") {
		return AgentStopCauseContextWindow
	}
	if strings.Contains(s, "context_window_exceeded") || (strings.Contains(s, "token") && strings.Contains(s, "limit")) {
		return AgentStopCauseContextWindow
	}
	if strings.Contains(s, "too many tokens") || strings.Contains(s, "prompt is too long") {
		return AgentStopCauseContextWindow
	}
	return AgentStopCauseNone
}
