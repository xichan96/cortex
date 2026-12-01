package session

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/xichan96/cortex/agent/question"
	"github.com/xichan96/cortex/agent/tools/builtin/runtime"
)

// AnswerQuestion 把用户对 question 工具的回答注入为下一条输入（question-reflow
// §2.2）。toolCallID 与 EventTypeQuestion 事件的 ToolCallID 对应
// （client.go onQuestion 回调）。注入走 s.input 通道，session 循环消费后作为
// 新 turn 执行；回答的 displayContent 标记为 questionAnswerDisplay，UI 折叠显示。
func (s *Session) AnswerQuestion(toolCallID, answer string) error {
	if s == nil {
		return errors.New("question: nil session")
	}
	if toolCallID == "" {
		return errors.New("question: tool_call_id is required")
	}
	text := fmt.Sprintf("[question answer for %s] %s", toolCallID, answer)
	select {
	case s.input <- &questionAnswerInput{text: text}:
	case <-s.ctx.Done():
		return s.ctx.Err()
	}
	return nil
}

// questionAnswerInput 是 AnswerQuestion 注入的输入载体（内部类型，避免与普通
// user 输入混淆）。session 循环 type-switch 识别后走 questionAnswerDisplay 标记。
type questionAnswerInput struct {
	text string
}

// questionAnswerDisplay 是 AnswerQuestion 注入 turn 的 displayContent 标记
// （question-reflow §2.2 / 评审 R3）。与 subagent-completion 同理，用它把注入的
// 回答从「用户消息回声」中折叠，避免 UI 噪音与 ObserveOneUserTurn 的统计污染。
const questionAnswerDisplay = "[question-answer]"

// pendingQuestion 是一次等待中的结构化提问。answers 只需 1 个缓冲：投递方
// 在投递前先从表里摘除，保证「只答一次」。
type pendingQuestion struct {
	requestID  string
	toolCallID string
	answers    chan question.Answers
}

// AnswerQuestionWithData 回答一次**同轮阻塞**的提问（QuestionPending=true 的
// EventTypeQuestion）。id 可以是事件里的 QuestionID（请求 ID），也可以是
// ToolCallID（兼容只持有 tool call ID 的消费方）。答案按请求 ID 路由到对应
// 的等待者，作为 question 工具的 tool result 返回，本轮继续。
//
// 空闲/旧模式下没有等待中的请求时返回 question.ErrUnknownQuestion；旧模式
// 回答请继续使用 AnswerQuestion。
func (s *Session) AnswerQuestionWithData(id string, answers map[string][]string) error {
	if s == nil {
		return errors.New("question: nil session")
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("question: request id is required")
	}
	return s.deliverQuestionAnswers(id, question.Answers(answers))
}

// deliverQuestionAnswers 按请求 ID（或 tool_call_id）投递答案。
func (s *Session) deliverQuestionAnswers(id string, answers question.Answers) error {
	s.questionMu.Lock()
	pq := s.pendingQuestions[id]
	if pq == nil {
		if requestID, ok := s.questionToolCalls[id]; ok {
			pq = s.pendingQuestions[requestID]
		}
	}
	if pq == nil {
		s.questionMu.Unlock()
		return fmt.Errorf("%w: %s", question.ErrUnknownQuestion, id)
	}
	// 投递前摘除：重复回答得到 ErrUnknownQuestion，而不会阻塞或覆盖。
	delete(s.pendingQuestions, pq.requestID)
	if pq.toolCallID != "" {
		delete(s.questionToolCalls, pq.toolCallID)
	}
	s.questionMu.Unlock()

	select {
	case pq.answers <- question.NormalizeAnswers(answers):
		return nil
	default:
		return fmt.Errorf("%w: %s", question.ErrUnknownQuestion, id)
	}
}

func (s *Session) registerPendingQuestion(pq *pendingQuestion) error {
	s.questionMu.Lock()
	defer s.questionMu.Unlock()
	if _, ok := s.pendingQuestions[pq.requestID]; ok {
		return fmt.Errorf("%w: %s", question.ErrDuplicateQuestion, pq.requestID)
	}
	if pq.toolCallID != "" {
		if _, taken := s.questionToolCalls[pq.toolCallID]; taken {
			return fmt.Errorf("%w: tool_call_id %s", question.ErrDuplicateQuestion, pq.toolCallID)
		}
		s.questionToolCalls[pq.toolCallID] = pq.requestID
	}
	s.pendingQuestions[pq.requestID] = pq
	return nil
}

func (s *Session) unregisterPendingQuestion(pq *pendingQuestion) {
	s.questionMu.Lock()
	defer s.questionMu.Unlock()
	if cur, ok := s.pendingQuestions[pq.requestID]; ok && cur == pq {
		delete(s.pendingQuestions, pq.requestID)
	}
	if pq.toolCallID != "" {
		if requestID, ok := s.questionToolCalls[pq.toolCallID]; ok && requestID == pq.requestID {
			delete(s.questionToolCalls, pq.toolCallID)
		}
	}
}

// PendingQuestionIDs 返回当前等待回答的请求 ID（调试/管理用）。
func (s *Session) PendingQuestionIDs() []string {
	if s == nil {
		return nil
	}
	s.questionMu.Lock()
	defer s.questionMu.Unlock()
	out := make([]string, 0, len(s.pendingQuestions))
	for id := range s.pendingQuestions {
		out = append(out, id)
	}
	return out
}

// sessionQuestionAsker 把 Session 适配成 question.Asker：emit 一次问题事件，
// 然后阻塞等待 AnswerQuestionWithData。turn ctx 取消、会话关闭、请求超时都会
// 返回明确错误并清理待答表，不会永久卡住。
type sessionQuestionAsker struct {
	sess *Session
}

func (a *sessionQuestionAsker) Ask(ctx context.Context, req question.Request) (question.Answers, error) {
	if a == nil || a.sess == nil {
		return nil, question.ErrQuestionUnavailable
	}
	return a.sess.askQuestion(ctx, req)
}

func (s *Session) askQuestion(ctx context.Context, req question.Request) (question.Answers, error) {
	if len(req.Questions) == 0 {
		return nil, fmt.Errorf("question: no questions to ask")
	}
	requestID := strings.TrimSpace(req.ID)
	if requestID == "" {
		requestID = "question-" + uuid.NewString()
	}
	pq := &pendingQuestion{
		requestID:  requestID,
		toolCallID: req.ToolCallID,
		answers:    make(chan question.Answers, 1),
	}
	if err := s.registerPendingQuestion(pq); err != nil {
		return nil, err
	}
	defer s.unregisterPendingQuestion(pq)

	// 只 emit 一次：事件用请求 ID 作为 QuestionID，ToolCallID 关联工具分片。
	s.emit(&Event{
		Type:            EventTypeQuestion,
		ToolName:        "question",
		ToolCallID:      req.ToolCallID,
		QuestionID:      requestID,
		Question:        question.FirstText(req.Questions),
		Questions:       req.Questions,
		QuestionPending: true,
	})

	var timeoutCh <-chan time.Time
	if s.config != nil && s.config.QuestionTimeout > 0 {
		timer := time.NewTimer(s.config.QuestionTimeout)
		defer timer.Stop()
		timeoutCh = timer.C
	}

	select {
	case answers := <-pq.answers:
		return answers, nil
	case <-timeoutCh:
		return nil, fmt.Errorf("%w: %s", question.ErrQuestionTimeout, requestID)
	case <-ctx.Done():
		return nil, question.ContextError(requestID, ctx.Err())
	case <-s.ctx.Done():
		return nil, fmt.Errorf("%w: %s: session closed", question.ErrQuestionCancelled, requestID)
	}
}

// questionFromOutput 从 question 工具输出提取提问内容（P2.1）。
// SentinelQuestionResult 可能以命名 struct 或 JSON 反序列化后的 map 形态出现；
// 非 question sentinel 返回空串。
//
// 评审 B1（question-reflow）：struct 分支必须断言命名类型
// runtime.SentinelQuestionResult —— Go 的类型断言对「命名类型 vs 匿名 struct」
// 要求类型同一性，匿名 struct 断言对命名类型永不命中（此前 P2.1 的
// EventTypeQuestion 因此在真实流中从未触发）。
func questionFromOutput(output interface{}) string {
	if q := runtime.SentinelFromOutput(output); q != nil {
		return q.Question
	}
	return ""
}
