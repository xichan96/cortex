package session

import (
	"encoding/json"
	"time"

	"github.com/xichan96/cortex/agent/question"
	agenttypes "github.com/xichan96/cortex/agent/types"
)

// EventType identifies the kind of a session event.
type EventType string

// Event type constants emitted by a session.
const (
	EventTypeMessage    EventType = "message"
	EventTypeThinking   EventType = "thinking"
	EventTypeToolCall   EventType = "tool_call"
	EventTypeToolResult EventType = "tool_result"
	EventTypeToolStart  EventType = "tool_start"
	// EventTypeToolInputDelta 工具参数 JSON 的增量片段（Anthropic input_json_delta）。
	// Content 是这一段原文，ToolCallID/ToolName 标识归属。消费方据此边收边渲染，
	// 不必等到参数解析完才显示工具卡片。
	EventTypeToolInputDelta EventType = "tool_input_delta"
	EventTypeTokenUsage     EventType = "token_usage"
	// EventTypeLLMUsage 单次模型请求（一轮迭代）的用量明细，在该次响应流
	// 结束、工具执行之前发出，供宿主把 token 归因到具体 LLM span。
	// 整轮累计用量仍通过 EventTypeTokenUsage 在 turn 结束时发出。
	EventTypeLLMUsage EventType = "llm_usage"
	EventTypeError    EventType = "error"
	EventTypeDone     EventType = "done"
	EventTypeApproved EventType = "approved"
	EventTypeApproval EventType = "approval"
	EventTypePlan     EventType = "plan"
	EventTypePlanStep EventType = "plan_step"
	// EventTypeCompaction 自动压缩完成（threshold / compact_after_turns）。
	// 宿主据此展示“上下文已压缩”提示；手动 /compact 通过 Compact 返回值。
	EventTypeCompaction EventType = "compaction"

	// EventTypeQuestion question 工具向用户提问（P2.1，异步事件模型）。
	// session 检测到 SentinelQuestionResult 时 emit；UI 经 onQuestion 回调拿到
	// 问题，随后用 AnswerQuestion 把回答注入（作为下一条 user 消息喂回）。
	EventTypeQuestion EventType = "question"
	// EventTypeSteer 回合中用户注入的消息（Session.Steer）已被引擎吸收，在下一轮
	// LLM 迭代前进入对话。Content 是该用户消息文本，供宿主按顺序回显。
	EventTypeSteer EventType = "steer"
	// EventTypeProgressStop 语义进度监控判定本轮在原地打转，已取消当前轮。
	// Content 是停止原因，供宿主展示为提示。
	EventTypeProgressStop EventType = "progress_stop"
)

// Event is the unit delivered to session observers and the session output
// channel. Only the fields relevant to Type are populated.
type Event struct {
	Type       EventType      `json:"type"`
	SessionID  string         `json:"session_id"`
	Content    string         `json:"content,omitempty"`
	Thinking   string         `json:"thinking,omitempty"`
	ToolCallID string         `json:"tool_call_id,omitempty"`
	ToolName   string         `json:"tool_name,omitempty"`
	ToolInput  map[string]any `json:"tool_input,omitempty"`
	ToolOutput any            `json:"tool_output,omitempty"`
	Error      string         `json:"error,omitempty"`
	Approved   bool           `json:"approved,omitempty"`
	// ApprovalPending 为 true 时，这次 EventTypeApproval 表示「请求尚在等待
	// 用户决议」（RequestID 可用于回灌），而不是「策略已给出结论」。
	ApprovalPending bool `json:"approval_pending,omitempty"`
	// RequestID 审批请求 ID（ApprovalPending 为 true 时有值）。
	// 消费方拿到后调 Factory.RespondToolApproval(requestID, approved) 回灌。
	RequestID  string          `json:"request_id,omitempty"`
	Usage      *Usage          `json:"usage,omitempty"`
	Plan       *Plan           `json:"plan,omitempty"`
	Compaction *CompactionInfo `json:"compaction,omitempty"`
	StopCause  string          `json:"stop_cause,omitempty"`
	// Question question 工具向用户提问的内容（P2.1）。配套 QuestionID 供回答注入。
	// 结构化提问时 Question 保留首题文本，兼容旧消费方。
	QuestionID string `json:"question_id,omitempty"`
	Question   string `json:"question,omitempty"`
	// Questions 是结构化的 1-3 个问题（id/header/question/options/multiSelect/
	// isSecret）。消费方按 questions[] 解析；旧消费方只看 Question 仍可用。
	Questions []question.Spec `json:"questions,omitempty"`
	// QuestionPending 为 true 表示本轮阻塞等待答案（同轮阻塞模式）。
	// 消费方用 QuestionID（请求 ID）调用 AnswerQuestionWithData 回灌；
	// false/缺失表示旧模式：答案通过 AnswerQuestion 作为新输入回流。
	QuestionPending bool `json:"question_pending,omitempty"`
	// Source 事件来源（S4/B2，subagent-s3s4 §7.7）。默认 "user"（向后兼容，
	// 缺失字段 = user）。唤醒注入 turn = "subagent"，供消费方（client.go /
	// turn_observe.go）识别并折叠，避免"幽灵用户消息"喷到 UI 与 assistant-text。
	Source    EventSource `json:"source,omitempty"`
	Timestamp time.Time   `json:"timestamp"`
}

// CompactionInfo describes one automatic memory compression.
type CompactionInfo struct {
	Reason     string `json:"reason"` // threshold | compact_after_turns | threshold_and_turns
	Compacted  int    `json:"compacted"`
	Kept       int    `json:"kept"`
	SummaryLen int    `json:"summary_len"`
	UsedLLM    bool   `json:"used_llm"`
}

// EventSource marks who caused a turn. The zero value means user input.
type EventSource string

const (
	// EventSourceUser 用户输入触发的 turn（默认）。
	EventSourceUser EventSource = "user"
	// EventSourceSubagent 子代理完成唤醒注入的 turn。
	EventSourceSubagent EventSource = "subagent"
)

// Plan is a tool-call plan proposed by the planner before execution.
type Plan struct {
	Goal      string     `json:"goal,omitempty"`
	Steps     []PlanStep `json:"steps"`
	Reasoning string     `json:"reasoning,omitempty"`
	Approved  bool       `json:"approved"`
}

// PlanStep is one tool invocation in a Plan.
type PlanStep struct {
	Index     int                    `json:"index"`
	Tool      string                 `json:"tool"`
	Input     map[string]interface{} `json:"input"`
	Reasoning string                 `json:"reasoning"`
}

// Usage is the token accounting reported for a turn.
type Usage = agenttypes.Usage

func (e *Event) IsMessage() bool    { return e.Type == EventTypeMessage }
func (e *Event) IsThinking() bool   { return e.Type == EventTypeThinking }
func (e *Event) IsToolCall() bool   { return e.Type == EventTypeToolCall }
func (e *Event) IsToolResult() bool { return e.Type == EventTypeToolResult }
func (e *Event) IsError() bool      { return e.Type == EventTypeError }
func (e *Event) IsDone() bool       { return e.Type == EventTypeDone }
func (e *Event) IsApproval() bool   { return e.Type == EventTypeApproval || e.Type == EventTypeApproved }
func (e *Event) IsTokenUsage() bool { return e.Type == EventTypeTokenUsage }
func (e *Event) IsPlan() bool       { return e.Type == EventTypePlan }
func (e *Event) IsSteer() bool      { return e.Type == EventTypeSteer }

func (e *Event) String() string {
	if e == nil {
		return ""
	}
	data, err := json.Marshal(e)
	if err != nil {
		return ""
	}
	return string(data)
}
