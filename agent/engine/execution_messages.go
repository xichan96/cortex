package engine

import (
	"context"
	"strings"

	"github.com/xichan96/cortex/agent/hooks"
	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/pkg/errors"
)

// prepareMessages prepares messages
// Builds a complete message list including system messages, chat history, tool call context, and user input
// Parameters:
//   - ctx: context
//   - input: user input
//   - previousRequests: previous tool call requests
//
// Returns:
//   - built message list
//   - error information
func (ae *AgentEngine) prepareMessages(ctx context.Context, input types.AgentInput, previousRequests []types.ToolCallData) ([]types.Message, error) {
	var history []types.Message
	var historyErr error
	if ae.memory != nil {
		history, historyErr = ae.memory.GetChatHistory(ctx)
		if historyErr != nil {
			return nil, errors.NewError(errors.EC_MEMORY_HISTORY_FAILED.Code, errors.EC_MEMORY_HISTORY_FAILED.Message).Wrap(historyErr)
		}
	}

	config := ae.getConfig()
	prevMsgs := 0
	if len(previousRequests) > 0 {
		prevMsgs = 1 + len(previousRequests)
	}
	systemMessage := ""
	if config != nil {
		systemMessage = config.EffectiveSystemMessageForSession(ae.SessionID())
	}
	estimatedSize := 1 + len(history) + prevMsgs
	if systemMessage != "" {
		estimatedSize++
	}

	messages := make([]types.Message, 0, estimatedSize)

	if systemMessage != "" {
		messages = append(messages, types.Message{
			Role:    "system",
			Content: systemMessage,
		})
	}

	// 压缩摘要：若 memory 实现了可选 GetSummary 接口，读出摘要字符串。
	// 注入位置取决于 CompactionPrefix：
	//   - 关闭（默认）：维持现状 —— 作为 system 消息插在 system 之后、history
	//     之前（R3 语义：L1 记忆在前、摘要在后）。
	//   - 开启：不再头部注入（避免双摘要，评审 R1），摘要作为独立 assistant
	//     消息放在 history 尾部之后、previousRequests 之前 —— 不进 system
	//     拼接，保 prompt-cache 段1/段2（B2）；参与三段式 trim 时若被折进
	//     mid 摘要则不再单独注入。
	hasSummary := false
	var summaryStr string
	if ae.memory != nil {
		if gs, ok := ae.memory.(interface {
			GetSummary(context.Context) (string, error)
		}); ok {
			if summary, sErr := gs.GetSummary(ctx); sErr == nil && summary != "" {
				hasSummary = true
				summaryStr = summary
			}
		}
	}

	compactionEnabled := config != nil && config.CompactionPrefix

	// CompactionPrefix 关闭：头部 system 摘要注入，与现状逐字节一致。
	if !compactionEnabled && hasSummary {
		messages = append(messages, types.Message{
			Role:    "system",
			Content: "Previous conversation summary:\n" + summaryStr,
		})
	}

	budgetCap := 0
	budgetTrim := false
	if config != nil {
		if config.MaxBudgetTokens > 0 {
			budgetCap = config.MaxBudgetTokens
			budgetTrim = true
		}
		if config.RemainPromptTokens != nil {
			if r := config.RemainPromptTokens(); r >= 0 {
				budgetTrim = true
				if budgetCap > 0 {
					budgetCap = min(budgetCap, r)
				} else {
					budgetCap = r
				}
			}
		}
	}

	summaryFolded := false
	beforeCount := len(history)
	trimmed := false
	if compactionEnabled && budgetTrim {
		// 三段式 trim：保头（缓存锚）+ 压缩中间（SummaryGenerator）+ 保尾。
		// existingSummary 折进摘要，避免跨多次压缩的累积摘要丢失（R3）。
		history, summaryFolded = trimHistoryToTokenBudgetCompactionCtx(
			ctx, history, budgetCap, config, ae.getCompactionOptions(), summaryStr, previousRequests, input, &ae.compactionCache)
		trimmed = true
	} else if budgetTrim {
		history = trimHistoryToTokenBudget(history, budgetCap, config, previousRequests, input)
		trimmed = true
	}
	history = repairLLMMessageToolOrdering(history)
	if trimmed {
		// context-trace: compaction event (evidence for eval accounting).
		mode := "tail_only"
		if compactionEnabled {
			mode = "three_phase"
		}
		ae.recordTrace(hooks.TraceEvent{
			Type: traceCompaction,
			Payload: traceCompactionPayload{
				BeforeCount:   beforeCount,
				AfterCount:    len(history),
				BudgetTokens:  budgetCap,
				SummaryFolded: summaryFolded,
				HasSummary:    hasSummary,
				Mode:          mode,
			},
		})
	}

	if len(history) > 0 {
		messages = append(messages, history...)
	}

	// CompactionPrefix 开启：摘要（assistant）追加在 history 之后、
	// previousRequests 之前（未折进三段式 trim 时）。
	if compactionEnabled && hasSummary && !summaryFolded {
		messages = append(messages, summaryMessage(summaryStr))
	}

	if len(previousRequests) > 0 {
		messages = append(messages, types.MessagesFromToolSteps("", previousRequests)...)
	}

	messages = append(messages, input.ToMessage("user"))

	return messages, nil
}

// repairLLMMessageToolOrdering fixes history after token trim or DB compress: drops leading orphan tools,
// drops tools not after an assistant with tool_calls, and strips tool_calls (and following partial tool
// block) when not every tool_call_id has a matching tool message (OpenAI 400 otherwise).
func repairLLMMessageToolOrdering(history []types.Message) []types.Message {
	if len(history) == 0 {
		return history
	}
	i := 0
	for i < len(history) && strings.EqualFold(history[i].Role, "tool") {
		i++
	}
	history = history[i:]
	if len(history) == 0 {
		return history
	}
	out := make([]types.Message, 0, len(history))
	k := 0
	for k < len(history) {
		m := history[k]
		if !strings.EqualFold(m.Role, "assistant") || len(m.ToolCalls) == 0 {
			if strings.EqualFold(m.Role, "tool") {
				if len(out) == 0 {
					k++
					continue
				}
				prev := out[len(out)-1]
				if !strings.EqualFold(prev.Role, "assistant") || len(prev.ToolCalls) == 0 {
					k++
					continue
				}
			}
			out = append(out, m)
			k++
			continue
		}
		need := make(map[string]struct{})
		for _, tc := range m.ToolCalls {
			if tc.ID != "" {
				need[tc.ID] = struct{}{}
			}
		}
		if len(need) == 0 {
			mm := m
			mm.ToolCalls = nil
			out = append(out, mm)
			k++
			continue
		}
		tEnd := k + 1
		for tEnd < len(history) && strings.EqualFold(history[tEnd].Role, "tool") {
			tEnd++
		}
		toolRun := history[k+1 : tEnd]
		got := make(map[string]struct{})
		for _, t := range toolRun {
			if t.ToolCallID != "" {
				if _, ok := need[t.ToolCallID]; ok {
					got[t.ToolCallID] = struct{}{}
				}
			}
		}
		complete := true
		for id := range need {
			if _, ok := got[id]; !ok {
				complete = false
				break
			}
		}
		if !complete {
			mm := m
			mm.ToolCalls = nil
			out = append(out, mm)
			k = tEnd
			continue
		}
		out = append(out, m)
		out = append(out, toolRun...)
		k = tEnd
	}
	return out
}

// repairToolPairing normalizes history before a model request:
//   - every assistant tool_call gets exactly one tool result, immediately after
//     the assistant message and in call order;
//   - orphan tool results (no matching call, e.g. after a cancelled turn) are
//     dropped;
//   - a missing result becomes an explicit error observation.
//
// Valid histories are returned unchanged. This prevents malformed
// tool_use/tool_result pairs from poisoning every later request.
func repairToolPairing(messages []types.Message) []types.Message {
	if len(messages) == 0 {
		return messages
	}
	results := make(map[string]types.Message, len(messages))
	for _, m := range messages {
		if m.Role == "tool" && m.ToolCallID != "" {
			if _, exists := results[m.ToolCallID]; !exists {
				results[m.ToolCallID] = m
			}
		}
	}

	out := make([]types.Message, 0, len(messages))
	used := make(map[string]bool, len(results))
	changed := false
	for _, m := range messages {
		if m.Role == "tool" {
			// Re-emitted after its assistant message below.
			changed = true
			continue
		}
		out = append(out, m)
		if m.Role != "assistant" || len(m.ToolCalls) == 0 {
			continue
		}
		for _, tc := range m.ToolCalls {
			if tc.ID == "" {
				continue
			}
			if r, ok := results[tc.ID]; ok && !used[tc.ID] {
				out = append(out, r)
				used[tc.ID] = true
				continue
			}
			changed = true
			out = append(out, types.Message{
				Role:       "tool",
				ToolCallID: tc.ID,
				Name:       tc.Function.Name,
				Content:    "tool result missing (previous turn was interrupted)",
			})
		}
	}
	if !changed {
		return messages
	}
	return out
}
