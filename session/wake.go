package session

import (
	"log/slog"

	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/pkg/logger"
)

// B2 turn 唤醒（S4，subagent-s3s4 §7）。session/session 不依赖 session/agent（§1.4 包解耦）：
// session 只见纯数据 WakePayload + WakeSource 接口，mailbox 的 DrainAll/Truncated 全在
// session/factory/factory.go 的 sessionWakeSource 适配器完成。
//
// 评审 BLOCKER-2 修正（实现偏差，记录）：设计 §7.2 原案让适配器在 SubscribeAll 回调里
// DrainAll，与 wait_agent 的 Drain(taskID) 竞争同一 mailbox 条目。本实现改为：
//   - `Wake() <-chan struct{}` 只产"有新消息"信号（适配器回调里 select+drop 非阻塞投递，
//     不取走消息；评审 RECOMMENDED-2：不阻塞 notifier / 子代理 goroutine）。
//   - `Collect() []WakePayload` 由 session 在 `onSubagentCompletion` 里调用（此时 session
//     select 循环 idle，wait_agent 只在 turn 内阻塞 → 两者结构互斥，无竞态）。Collect 内
//     才 DrainAll + Truncated，消息留在 mailbox 直到被取 → 唤醒可重入、不丢消息（§7.4）。

// WakePayload 已完成子代理的紧凑注入单元（纯数据，session 不接触 agent 类型）。
type WakePayload struct {
	// TaskID DelegateResult.TaskID（spawn_agent 返回的 task_id）。
	TaskID string
	// Text DelegateResult.Truncated() 结果，直接注入下一 turn。
	Text string
}

// WakeSource 有新完成通知时产出信号；session idle 时经 Collect 取走 payload。
type WakeSource interface {
	// Wake 有新完成通知时产出信号（不携带 payload；payload 经 Collect 获取）。
	Wake() <-chan struct{}
	// Collect 取走全部未读完成（DrainAll + Truncated）。仅 session idle 时调用
	// （onSubagentCompletion），与 wait_agent（turn 内阻塞）互斥。
	Collect() []WakePayload
}

// noWake 无唤醒源（WakeOnCompletion=false 时用，行为同现状）。
type noWake struct{}

// NoWakeSource 返回永不产出的唤醒源。
func NoWakeSource() WakeSource { return (*noWake)(nil) }

func (*noWake) Wake() <-chan struct{}  { return nil }
func (*noWake) Collect() []WakePayload { return nil }

// onSubagentCompletion（S4/B2，subagent-s3s4 §7.5）：收到唤醒信号 → 从唤醒源 Collect
// 全部未读完成 → 每个 payload 注入一个新 turn（父代理自主继续，非用户输入响应）。
// 评审修正：
//   - 只在 idle 时可达（turn 内 select 循环不服务本分支；wait_agent 只在 turn 内阻塞）
//     → Collect（DrainAll）与 wait_agent 的 Drain(taskID) 结构互斥（BLOCKER-2）。
//   - 唤醒可重入：payload 由 Collect 从 mailbox 取走，若预算耗尽被跳过，消息已消费，
//     不重复注入（评审 RECOMMENDED-6：注入前查 budget，避免刷屏）。
func (s *Session) onSubagentCompletion() {
	if s.wake == nil || !s.IsRunning() {
		return
	}
	payloads := s.wake.Collect()
	if len(payloads) == 0 {
		return
	}
	for _, p := range payloads {
		if s.budget != nil && !s.budget.CanExecute(s.id) {
			logger.Warn("[session] subagent completion skipped: budget exhausted",
				slog.String("session_id", s.id),
				slog.String("task_id", p.TaskID))
			continue
		}
		s.executeWithInput(s.ctx, types.NewAgentInput(p.Text), subagentCompletionDisplay)
	}
}

// subagentCompletionDisplay 唤醒 turn 的 displayContent 标记（S4/B2，subagent-s3s4 §7.7）。
// executeWithInput 用它在 EventTypeMessage 上打 Source=subagent，消费方（client.go /
// turn_observe.go）据此折叠，避免"幽灵用户消息"喷到 UI 与 assistant-text 统计。
const subagentCompletionDisplay = "[subagent-completion]"
