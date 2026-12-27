// Package memadapter adapts session's chatstore providers (and the transcript
// source-of-truth provider) to the agent's types.MemoryProvider contract.
//
// It is shared by session/factory and session/factory/internal/transcript so the
// input/output -> message serialization stays byte-for-byte identical across
// both memory backends.
package memadapter

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"

	agentproviders "github.com/xichan96/cortex/agent/memory/providers"
	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/pkg/logger"
	"github.com/xichan96/cortex/session/chatstore"
)

// Adapter wraps either a chatstore.Provider (legacy path) or a direct
// types.MemoryProvider (transcript source-of-truth, P7-A).
type Adapter struct {
	provider chatstore.Provider
	// direct, when set, makes Reads and lifecycle calls delegate to the direct
	// provider and SaveContext writes land in it; provider is ignored. nil
	// keeps the legacy chatstore path byte-for-byte unchanged.
	direct types.MemoryProvider
}

// New wraps a chatstore provider (the legacy memory path).
func New(provider chatstore.Provider) *Adapter {
	return &Adapter{provider: provider}
}

// NewDirect wraps a direct MemoryProvider (transcript source of truth).
func NewDirect(direct types.MemoryProvider) *Adapter {
	return &Adapter{direct: direct}
}

// Provider returns the wrapped chatstore provider, or nil for the direct path.
func (m *Adapter) Provider() chatstore.Provider {
	return m.provider
}

// Direct returns the wrapped direct provider, or nil for the chatstore path.
func (m *Adapter) Direct() types.MemoryProvider {
	return m.direct
}

// addMessage routes a message to whichever backend this adapter wraps.
func (m *Adapter) addMessage(ctx context.Context, msg types.Message) error {
	if m.direct != nil {
		w, ok := m.direct.(interface {
			AddMessage(context.Context, types.Message) error
		})
		if !ok {
			return fmt.Errorf("memory provider %T does not support AddMessage", m.direct)
		}
		return w.AddMessage(ctx, msg)
	}
	return m.provider.AddMessage(ctx, chatstore.Message{
		Role:       msg.Role,
		Content:    msg.Content,
		Name:       msg.Name,
		Parts:      msg.Parts,
		ToolCalls:  msg.ToolCalls,
		ToolCallID: msg.ToolCallID,
	})
}

type memProvSaver struct {
	m *Adapter
}

func (s *memProvSaver) AddMessage(ctx context.Context, msg types.Message) error {
	return s.m.addMessage(ctx, msg)
}

func (m *Adapter) LoadMemoryVariables(ctx context.Context) (map[string]interface{}, error) {
	return nil, nil
}

func (m *Adapter) SaveContext(ctx context.Context, input, output map[string]interface{}) error {
	if input != nil {
		if inputMsg, ok := input["input"].(string); ok {
			role, _ := input["role"].(string)
			if role == "" {
				role = "user"
			}
			parts, _ := input["parts"].([]types.MessagePart)
			if len(parts) > 0 {
				sp, serr := types.SerializeMessageParts(parts)
				if serr != nil {
					logger.Warn("[memoryAdapter] serialize parts", slog.String("error", serr.Error()))
					sp = "[]"
				}
				var wrap struct {
					Input string          `json:"input"`
					Role  string          `json:"role,omitempty"`
					Parts json.RawMessage `json:"parts,omitempty"`
				}
				wrap.Input = inputMsg
				wrap.Role = role
				if sp != "" {
					wrap.Parts = json.RawMessage(sp)
				}
				inputJSON, err := json.Marshal(wrap)
				if err != nil {
					logger.Warn("[memoryAdapter] failed to marshal input", slog.String("error", err.Error()))
					inputJSON = []byte(fmt.Sprintf("%v", input))
				}
				if err := m.addMessage(ctx, types.Message{
					Role:    role,
					Content: fmt.Sprintf("Input: %s", string(inputJSON)),
				}); err != nil {
					return err
				}
			} else {
				msg := types.Message{Role: role, Content: inputMsg}
				if err := m.addMessage(ctx, msg); err != nil {
					return err
				}
			}
		} else {
			var role string
			if r, ok := input["role"].(string); ok {
				role = r
			} else {
				role = "user"
			}
			inputJSON, err := json.Marshal(input)
			if err != nil {
				logger.Warn("[memoryAdapter] failed to marshal input", slog.String("error", err.Error()))
				inputJSON = []byte(fmt.Sprintf("%v", input))
			}
			if err := m.addMessage(ctx, types.Message{
				Role:    role,
				Content: fmt.Sprintf("Input: %s", string(inputJSON)),
			}); err != nil {
				return err
			}
		}
	}
	if output == nil {
		return nil
	}
	return agentproviders.SaveOutputWithToolSteps(ctx, &memProvSaver{m: m}, output)
}

func (m *Adapter) Clear(ctx context.Context) error {
	if m.direct != nil {
		return m.direct.Clear(ctx)
	}
	return m.provider.Clear(ctx)
}

// GetSummary 转发到 chatstore.Provider.GetSummary（压缩摘要注入）。
// 不加到 MemoryProvider 接口体（避免破坏 agent/memory/providers 其它实现），
// 由 engine 在 prepareMessages 用类型断言探测（评审 R3）。
//
// 评审 B1 单一注入源：Hybrid 活跃（EnableLLMCompress 且底层被 Hybrid 包裹）时，
// 摘要由 Hybrid.GetMessages 尾部注入，此处返回空禁用 engine 头部注入，避免双注入。
// 非 Hybrid 底层（新路径之外的内存/SQLite provider）仍走头部注入。
func (m *Adapter) GetSummary(ctx context.Context) (string, error) {
	if m.direct != nil {
		// Transcript source-of-truth has no summary channel: compaction is a
		// no-op in P7-A, so there is nothing to inject.
		return "", nil
	}
	if h, ok := m.provider.(*chatstore.Hybrid); ok && h.TailSummaryEnabled() {
		return "", nil
	}
	return m.provider.GetSummary(ctx)
}

// CompactSummary forwards the real summary to the engine's manual /compact
// statistics path. Unlike GetSummary it bypasses the B1 suppression above:
// that rule exists to avoid double prompt injection, not to hide the summary
// from statistics.
func (m *Adapter) CompactSummary(ctx context.Context) (string, error) {
	if m.direct != nil {
		return "", nil
	}
	return m.provider.GetSummary(ctx)
}

// ClearSummary drops the compaction summary while keeping stored messages.
// The transcript source-of-truth path has no summary channel, so it is a no-op.
func (m *Adapter) ClearSummary(ctx context.Context) error {
	if m.direct != nil {
		return nil
	}
	if c, ok := m.provider.(interface {
		ClearSummary(context.Context) error
	}); ok {
		return c.ClearSummary(ctx)
	}
	return nil
}

// LastCompactUsedLLM forwards Hybrid's "LLM vs deterministic fallback" report.
// Non-Hybrid providers and the transcript backend cannot report it, so it stays
// false there.
func (m *Adapter) LastCompactUsedLLM() bool {
	if m.direct != nil {
		return false
	}
	if r, ok := m.provider.(interface{ LastCompactUsedLLM() bool }); ok {
		return r.LastCompactUsedLLM()
	}
	return false
}

func (m *Adapter) GetChatHistory(ctx context.Context) ([]types.Message, error) {
	if m.direct != nil {
		return m.direct.GetChatHistory(ctx)
	}
	msgs, err := m.provider.GetMessages(ctx, 0)
	if err != nil {
		return nil, err
	}
	result := make([]types.Message, len(msgs))
	for i, msg := range msgs {
		result[i] = types.Message{
			Role:       msg.Role,
			Content:    msg.Content,
			Name:       msg.Name,
			Parts:      msg.Parts,
			ToolCalls:  msg.ToolCalls,
			ToolCallID: msg.ToolCallID,
		}
	}
	return result, nil
}

func (m *Adapter) StoredMessageCount(ctx context.Context) (int, error) {
	if m.direct != nil {
		if c, ok := m.direct.(interface {
			StoredMessageCount(context.Context) (int, error)
		}); ok {
			return c.StoredMessageCount(ctx)
		}
		history, err := m.direct.GetChatHistory(ctx)
		if err != nil {
			return 0, err
		}
		return len(history), nil
	}
	return m.provider.StoredMessageCount(ctx)
}

func (m *Adapter) CompressMemory(ctx context.Context, llm types.LLMProvider, maxMessages int) error {
	if m.direct != nil {
		return m.direct.CompressMemory(ctx, llm, maxMessages)
	}
	// llm 已由 engine 传入（agent_execution.go ae.model）；Hybrid 在 factory 构造时已
	// 注入 LLMSummaryAdapter，无需在此二次传递（避免双源）。maxMessages（keepWindow）
	// 留作尾部预算上限的提示——本版沿用 provider 内部 Config + LLMSummaryAdapter 输入
	// 条数上限（评审 R3），不强耦合。
	return m.provider.Compress(ctx)
}

func (m *Adapter) ReplayMessages(ctx context.Context, messages []types.Message) error {
	if m.direct != nil {
		// Prefer the provider's own replay so a transcript rewrite is atomic
		// with respect to its log (Clear + ordered appends).
		if r, ok := m.direct.(types.MemoryReplay); ok {
			return r.ReplayMessages(ctx, messages)
		}
		if err := m.direct.Clear(ctx); err != nil {
			return err
		}
		for _, msg := range messages {
			if err := m.addMessage(ctx, msg); err != nil {
				return err
			}
		}
		return nil
	}
	if err := m.provider.Clear(ctx); err != nil {
		return err
	}
	for _, msg := range messages {
		if err := m.addMessage(ctx, msg); err != nil {
			return err
		}
	}
	return nil
}
