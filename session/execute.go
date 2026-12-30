package session

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/xichan96/cortex/agent/engine"
	"github.com/xichan96/cortex/agent/question"
	"github.com/xichan96/cortex/agent/tools/builtin/runtime"
	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/pkg/logger"

	agentutils "github.com/xichan96/cortex/agent/utils"
)

func (s *Session) processInput(input string) *ExecuteResponse {
	return s.processInputWithResult(input)
}

func (s *Session) processInputWithResult(input string) *ExecuteResponse {
	return s.executeWithInput(s.ctx, types.NewAgentInput(input), input)
}

func (s *Session) processInputWithAgentInput(agentInput types.AgentInput) *ExecuteResponse {
	return s.executeWithInput(s.ctx, agentInput, agentInput.String())
}

// CancelCurrentTurn cancels the in-flight agent turn, if any.
func (s *Session) CancelCurrentTurn() {
	s.turnMu.Lock()
	fn := s.cancelCurrentTurn
	s.turnMu.Unlock()
	if fn != nil {
		fn()
	}
}

// TrySteer injects a user message into the turn that is currently running. The
// message is appended to the conversation before the model's next iteration
// (or continues the turn when the model was about to stop), without cancelling
// in-flight model calls or tool execution. An EventTypeSteer event is emitted
// when the running turn absorbs the message. When no turn is active it returns
// engine.ErrSteerInactive so the caller can decide how to submit a new turn.
func (s *Session) TrySteer(input types.AgentInput) error {
	if err := s.ctx.Err(); err != nil {
		return err
	}
	if s.agent == nil {
		return engine.ErrSteerInactive
	}
	return s.agent.Steer(input)
}

// Steer injects a user message into the turn that is currently running, or
// submits it as a new turn when the session is idle.
func (s *Session) Steer(input types.AgentInput) error {
	err := s.TrySteer(input)
	if !errors.Is(err, engine.ErrSteerInactive) {
		return err
	}
	select {
	case s.input <- input:
		return nil
	case <-s.ctx.Done():
		return s.ctx.Err()
	}
}

// resetTurnBudget clears a per-session budget before a new run when the
// implementation supports Reset. Kept as an optional interface so old fake
// budgets that only implement CanExecute keep compiling.
func resetTurnBudget(budget Budget, sessionID string) {
	if resetter, ok := budget.(interface{ Reset(string) }); ok {
		resetter.Reset(sessionID)
	}
}

func (s *Session) executeWithInput(ctx context.Context, agentInput types.AgentInput, displayContent string) *ExecuteResponse {
	if err := s.ctx.Err(); err != nil {
		return &ExecuteResponse{
			SessionID: s.id,
			Error:     err,
		}
	}
	if s.agent == nil {
		err := errors.New("session: agent is not available")
		s.emit(&Event{Type: EventTypeError, Error: err.Error()})
		return &ExecuteResponse{SessionID: s.id, Error: err}
	}

	turnCtx, finishTurn := s.beginTurn(ctx)
	defer finishTurn()

	if resp := s.checkTurnBudget(); resp != nil {
		return resp
	}

	s.emitTurnMessage(displayContent)

	if resp := s.detectInputLoop(turnCtx, displayContent); resp != nil {
		return resp
	}

	// The progress monitor compares recent tool calls against the request the
	// user actually made; a per-turn goal keeps it accurate across turns.
	if goalSetter, ok := s.factory.(interface{ SetProgressGoal(string, string) }); ok {
		goalSetter.SetProgressGoal(s.id, displayContent)
	}

	if resp := s.runPlanner(turnCtx, displayContent); resp != nil {
		return resp
	}

	stream, err := s.agent.ExecuteStream(turnCtx, agentInput, nil)
	if err != nil {
		s.emit(&Event{Type: EventTypeError, Error: err.Error()})
		return &ExecuteResponse{SessionID: s.id, Error: err}
	}

	execResult, streamed, early := s.consumeStream(stream)
	if early != nil {
		return early
	}
	if execResult == nil {
		return s.finishTurnWithoutResult(turnCtx)
	}

	if s.factory != nil {
		s.factory.RecordTokens(turnCtx, s.id, execResult.Usage.TotalTokens)
	}

	s.emitFinalOutput(execResult, streamed)
	s.emitTokenUsage(&execResult.Usage)
	s.emitDone(execResult.StopCause)

	return &ExecuteResponse{
		SessionID: s.id,
		Content:   execResult.Output,
		Usage:     execResult.Usage,
	}
}

// beginTurn derives the per-turn context, optionally installs the blocking
// question asker, and records the turn's cancel func so CancelCurrentTurn can
// interrupt it. The returned cleanup clears the registration and releases the
// derived context; callers defer it for the duration of the turn.
func (s *Session) beginTurn(ctx context.Context) (context.Context, func()) {
	turnCtx, cancelTurn := context.WithCancel(ctx)
	// 同轮阻塞提问：只有显式开启时才把 asker 注入 turn ctx。没有 asker 的
	// turn 里 question 工具回退为哨兵/暂停（旧行为），所以关闭时行为不变。
	if s.config != nil && s.config.QuestionBlocking {
		turnCtx = question.WithAsker(turnCtx, &sessionQuestionAsker{sess: s})
	}
	s.turnMu.Lock()
	s.cancelCurrentTurn = cancelTurn
	s.turnMu.Unlock()
	return turnCtx, func() {
		s.turnMu.Lock()
		s.cancelCurrentTurn = nil
		s.turnMu.Unlock()
		cancelTurn()
	}
}

// checkTurnBudget resets the per-run budget (when the implementation supports
// it) and rejects the turn if it is already exhausted. A nil budget means
// unlimited.
func (s *Session) checkTurnBudget() *ExecuteResponse {
	// Budget 是「一次运行」的预算，不是会话生命周期累计：cortex 的
	// agentutils.Budget 按 session 累加 tokens/tool calls/time，若不在每轮
	// 开始时清零，长会话迟早会永久停在 “Budget exceeded”。带 Reset 的实现
	// 在这里清零；只实现 CanExecute 的旧 fake 保持原行为。
	resetTurnBudget(s.budget, s.id)
	if s.budget != nil && !s.budget.CanExecute(s.id) {
		s.emit(&Event{Type: EventTypeError, Error: "Budget exceeded"})
		return &ExecuteResponse{
			SessionID: s.id,
			Error:     fmt.Errorf("budget exceeded"),
		}
	}
	return nil
}

// emitTurnMessage emits the display echo for the turn input. Injected
// subagent/question turns are tagged as subagent so consumers can fold them.
func (s *Session) emitTurnMessage(displayContent string) {
	msgEv := &Event{
		Type:    EventTypeMessage,
		Content: displayContent,
		// S4/B2（subagent-s3s4 §7.7）：Source 默认 user；唤醒注入 turn 打 subagent
		// 供消费方折叠（评审 O-3）。JSON omitempty："" 不序列化（旧消费方兼容），
		// 显式 user 序列化为 "user"（语义一致）。
		Source: EventSourceUser,
	}
	if displayContent == subagentCompletionDisplay || displayContent == questionAnswerDisplay {
		msgEv.Source = EventSourceSubagent
	}
	s.emit(msgEv)
}

// detectInputLoop asks the factory's loop detector about this input and returns
// an error response when the input closes a detected loop. A non-loop repeat
// count is only logged.
func (s *Session) detectInputLoop(ctx context.Context, displayContent string) *ExecuteResponse {
	if s.factory == nil {
		return nil
	}
	result := s.factory.Detect(ctx, s.id, agentutils.LoopDetectAction{Type: "input", Content: displayContent})
	if result == nil {
		return nil
	}
	if result.IsLoop {
		logger.Warn("[session] loop detected",
			slog.String("session_id", s.id),
			slog.String("suggestion", result.Suggestion))
		s.emit(&Event{Type: EventTypeError, Error: result.Suggestion})
		return &ExecuteResponse{SessionID: s.id, Error: fmt.Errorf("%s", result.Suggestion)}
	}
	if result.Count > 0 {
		logger.Info("[session] repeated action count",
			slog.String("session_id", s.id),
			slog.Int("count", result.Count))
	}
	return nil
}

// ApprovePlan forwards a plan decision to the session's planner, when one is
// configured.
func (s *Session) ApprovePlan(approved bool) {
	if s.planner != nil {
		s.planner.Approve(approved)
	}
}

// runPlanner creates and requests approval for a plan when the planner is
// enabled. A rejected plan ends the turn with a plain response, not an error.
func (s *Session) runPlanner(ctx context.Context, displayContent string) *ExecuteResponse {
	if s.planner == nil || !s.planner.IsEnabled() {
		return nil
	}
	plan, err := s.planner.CreatePlan(ctx, displayContent)
	if err != nil {
		s.emit(&Event{Type: EventTypeError, Error: fmt.Sprintf("Failed to create plan: %v", err)})
		return nil
	}
	if plan == nil {
		return nil
	}
	s.emitPlan(plan)
	if !s.planner.RequestApproval(ctx, plan) {
		s.emit(&Event{Type: EventTypeDone})
		return &ExecuteResponse{
			SessionID: s.id,
			Content:   "Plan rejected by user",
		}
	}
	return nil
}

// consumeStream drains the engine stream, forwarding each item as a session
// event, and returns the last AgentResult together with the assistant text that
// was streamed. A stream error is emitted and returned as an early response.
func (s *Session) consumeStream(stream <-chan types.StreamResult) (*types.AgentResult, string, *ExecuteResponse) {
	var execResult *types.AgentResult
	var streamed strings.Builder
	for result := range stream {
		if result.Error != nil {
			ev := &Event{Type: EventTypeError, Error: result.Error.Error()}
			if result.StopCause != "" {
				ev.StopCause = string(result.StopCause)
			}
			s.emit(ev)
			return nil, "", &ExecuteResponse{SessionID: s.id, Error: result.Error}
		}
		s.forwardStreamResult(result, &streamed)
		if result.Result != nil {
			execResult = result.Result
		}
	}
	return execResult, streamed.String(), nil
}

// forwardStreamResult translates one engine stream item into session events.
func (s *Session) forwardStreamResult(result types.StreamResult, streamed *strings.Builder) {
	switch result.Type {
	case "reasoning":
		s.emit(&Event{Type: EventTypeThinking, Content: result.Content})
	case "chunk":
		streamed.WriteString(result.Content)
		s.emit(&Event{Type: EventTypeMessage, Content: result.Content})
	case "tool_call":
		if result.ToolEvent != nil {
			s.emit(&Event{
				Type:      EventTypeToolCall,
				ToolName:  result.ToolEvent.ToolName,
				ToolInput: result.ToolEvent.Input,
			})
		}
	case "tool_input_delta":
		if result.ToolEvent != nil {
			s.emit(&Event{
				Type:       EventTypeToolInputDelta,
				ToolName:   result.ToolEvent.ToolName,
				ToolCallID: result.ToolEvent.ToolCallID,
				Content:    deltaString(result.ToolEvent.Input["delta"]),
			})
		}
	case "llm_usage":
		if result.Usage != nil {
			usage := *result.Usage
			s.emit(&Event{Type: EventTypeLLMUsage, Usage: &usage})
		}
	case "tool_event":
		s.forwardToolEvent(result.ToolEvent)
	case "steer":
		s.emit(&Event{Type: EventTypeSteer, Content: result.Content, Source: EventSourceUser})
	}
}

// forwardToolEvent translates a tool lifecycle event (tool_event stream items).
func (s *Session) forwardToolEvent(toolEvent *types.ToolEvent) {
	if toolEvent == nil {
		return
	}
	switch toolEvent.Event {
	case "tool_call", "tool_input_start":
		s.emit(&Event{
			Type:       EventTypeToolCall,
			ToolName:   toolEvent.ToolName,
			ToolCallID: toolEvent.ToolCallID,
			ToolInput:  toolEvent.Input,
		})
	case "tool_result":
		// P2.1 question 工具：输出为 SentinelQuestionResult（AskUser=true）
		// 时 emit EventTypeQuestion，UI 拿到问题后可回答注入。
		// 同轮阻塞模式的结果没有 ask_user 标记，且问题事件已由
		// askQuestion 发出，这里不会重复 emit。
		if toolEvent.ToolName == "question" {
			if q := runtime.SentinelFromOutput(toolEvent.Output); q != nil {
				s.emit(&Event{
					Type:       EventTypeQuestion,
					SessionID:  s.id,
					ToolName:   toolEvent.ToolName,
					ToolCallID: toolEvent.ToolCallID,
					Question:   q.Question,
					Questions:  q.Questions,
				})
			}
		}
		s.emit(&Event{
			Type:       EventTypeToolResult,
			ToolName:   toolEvent.ToolName,
			ToolCallID: toolEvent.ToolCallID,
			ToolOutput: toolEvent.Output,
		})
	case "tool_error":
		s.emit(&Event{
			Type:       EventTypeError,
			Content:    toolEvent.Error,
			ToolName:   toolEvent.ToolName,
			ToolCallID: toolEvent.ToolCallID,
		})
	}
}

// finishTurnWithoutResult ends a turn that produced no AgentResult. A canceled
// turn is surfaced as an error event before the done event.
func (s *Session) finishTurnWithoutResult(turnCtx context.Context) *ExecuteResponse {
	if errors.Is(turnCtx.Err(), context.Canceled) {
		s.emit(&Event{Type: EventTypeError, Error: "cancelled"})
	}
	s.emit(&Event{Type: EventTypeDone})
	return &ExecuteResponse{SessionID: s.id, Error: turnCtx.Err()}
}

// emitFinalOutput emits any final assistant text that the streamed chunks did
// not already account for, avoiding duplicate output.
func (s *Session) emitFinalOutput(execResult *types.AgentResult, streamed string) {
	out := execResult.Output
	if out == "" {
		return
	}
	switch {
	case streamed == "":
		s.emit(&Event{Type: EventTypeMessage, Content: out})
	case out == streamed:
	case strings.HasPrefix(out, streamed):
		if tail := out[len(streamed):]; tail != "" {
			s.emit(&Event{Type: EventTypeMessage, Content: tail})
		}
	case strings.HasSuffix(streamed, out):
	default:
		s.emit(&Event{Type: EventTypeMessage, Content: out})
	}
}

func (s *Session) emitTokenUsage(usage *types.Usage) {
	if usage.TotalTokens > 0 {
		s.emit(&Event{Type: EventTypeTokenUsage, Usage: usage})
	}
}

func (s *Session) emitDone(stopCause types.AgentStopCause) {
	doneEv := &Event{Type: EventTypeDone}
	if stopCause != "" {
		doneEv.StopCause = string(stopCause)
	}
	s.emit(doneEv)
}

// deltaString 从 map 里取字符串（tool_input_delta 的 delta 字段）。
func deltaString(v interface{}) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}
