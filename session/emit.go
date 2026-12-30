package session

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/xichan96/cortex/agent/engine"
	"github.com/xichan96/cortex/pkg/logger"
)

// Observer receives session events synchronously from the session loop.
type Observer interface {
	OnEvent(event *Event)
}

// ObserverFunc adapts a function to the Observer interface.
type ObserverFunc func(event *Event)

// OnEvent implements Observer by calling f.
func (f ObserverFunc) OnEvent(event *Event) {
	f(event)
}

// OutputObserver streams session events (same contract as Observer). Subscribe runs
// callbacks synchronously in the session loop; for channel fan-out, use a goroutine
// ranging Session.Output() so slow consumers do not block emit.
type OutputObserver = Observer

// Subscribe registers an event observer and returns its id.
func (s *Session) Subscribe(obs Observer) string {
	id := generateUUID()
	s.observersMu.Lock()
	s.observers[id] = obs
	s.observersMu.Unlock()
	return id
}

// Unsubscribe removes a previously registered observer.
func (s *Session) Unsubscribe(id string) {
	s.observersMu.Lock()
	delete(s.observers, id)
	s.observersMu.Unlock()
}

func (s *Session) notifyObservers(event *Event) {
	s.observersMu.RLock()
	observers := make([]Observer, 0, len(s.observers))
	for _, obs := range s.observers {
		observers = append(observers, obs)
	}
	s.observersMu.RUnlock()

	for _, obs := range observers {
		obs.OnEvent(event)
	}
}

// EmitApprovalRequest 把一次「工具等待审批」推给观察者。
//
// 为什么需要导出：审批是**阻塞等待用户输入**的（ApprovalStore 里 select 等
// channel），而消费方（上层 UI/网关）只有通过事件才知道「现在有一个审批在等」。
// 没有这条事件，用户永远看不到请求，只能等超时——那和「静默拒绝」没区别。
//
// 与 EventTypeApproval 的区别：那个是**策略已给出结论**（如自动批准），
// 这条是**请求尚在等待**，载荷带 requestID 供消费方回灌决议。
func (s *Session) EmitApprovalRequest(requestID, toolName, arguments string) {
	s.emit(&Event{
		Type:            EventTypeApproval,
		ToolName:        toolName,
		RequestID:       requestID,
		Content:         arguments,
		ApprovalPending: true,
	})
}

// NotifyCompaction is called by the host's compaction observer to surface an
// automatic compression as a session event. Safe to call from the background
// compression goroutine: emit only pushes to the output channel.
func (s *Session) NotifyCompaction(reason string, result engine.CompactResult) {
	if s == nil {
		return
	}
	s.emit(&Event{
		Type: EventTypeCompaction,
		Compaction: &CompactionInfo{
			Reason:     reason,
			Compacted:  result.Compacted,
			Kept:       result.Kept,
			SummaryLen: result.SummaryLen,
			UsedLLM:    result.UsedLLM,
		},
	})
}

func (s *Session) emit(event *Event) {
	event.Timestamp = time.Now()
	event.SessionID = s.id
	s.notifyObservers(event)
	ctx, cancel := context.WithTimeout(s.ctx, 5*time.Second)
	defer cancel()
	select {
	case s.output <- event:
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			logger.Error("[session] event send timeout",
				slog.String("session_id", s.id),
				slog.String("type", string(event.Type)))
		} else {
			logger.Warn("[session] event not sent: session closed",
				slog.String("session_id", s.id),
				slog.String("type", string(event.Type)))
		}
	}
}

func (s *Session) emitPlan(plan *Plan) {
	s.emit(&Event{
		Type: EventTypePlan,
		Plan: plan,
	})

	for _, step := range plan.Steps {
		s.emit(&Event{
			Type:    EventTypePlanStep,
			Content: fmt.Sprintf("%d. %s: %v", step.Index+1, step.Tool, step.Input),
		})
	}
}

// EmitProgressStop surfaces a progress-monitor stop to observers and the output
// stream. The turn is cancelled separately by the caller (CancelCurrentTurn),
// so hosts see the reason before the turn's error/done events.
func (s *Session) EmitProgressStop(reason string) {
	if s == nil {
		return
	}
	s.emit(&Event{Type: EventTypeProgressStop, Content: reason})
}
