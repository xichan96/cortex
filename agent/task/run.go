// Package task runs one unattended agent turn against a conversation runtime
// and collects the final content, usage and stop reason. Session creation,
// quota and cleanup remain host concerns.
//
// The package is L2: it owns the narrow Manager interface, the neutral event
// and outbound-message DTOs, and never imports session or agentapi. Adapters such
// as agentapi.TaskManager implement Manager by translating their protocol DTOs.
package task

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/xichan96/cortex/agent/types"
)

// Event types understood by Run. They mirror the session protocol event names
// but are declared here so L2 does not depend on the protocol package.
const (
	EventMessageNew      = "message.new"
	EventUsage           = "agent.usage"
	EventMessageFinalize = "message.finalize"

	// PrincipalAgent is the sender type of an assistant message.
	PrincipalAgent = "agent"
	// PartTypeText is the text part type.
	PartTypeText = "text"
	// MessageStateFailed is the failed terminal state of a message.
	MessageStateFailed = "failed"
	// FailReasonUnknown is used when a failure carries no explicit reason.
	FailReasonUnknown = "unknown"
)

// Manager is the narrow subset of the conversation runtime a task turn needs.
// Implementations translate their own protocol DTOs to the neutral types in
// this package (see agentapi.TaskManager).
type Manager interface {
	// Subscribe returns the conversation event stream and an unsubscribe
	// function. Events older than the caller's baseline are filtered by Run.
	Subscribe(ctx context.Context, userID, conversationID string) (<-chan Event, func(), error)
	// SendMessage submits one user turn. Implementations must be idempotent on
	// OutboundMessage.ClientMsgID.
	SendMessage(ctx context.Context, userID, conversationID string, msg OutboundMessage) error
	// CancelTurn cancels the server-side turn.
	CancelTurn(ctx context.Context, userID, conversationID string) error
}

// OutboundMessage is the neutral user message submitted by a task turn.
type OutboundMessage struct {
	ClientMsgID string
	Parts       []types.MessagePart
}

// Event is one conversation event. Data stays as raw JSON so L2 decodes only
// the fields it understands without importing protocol DTOs.
type Event struct {
	Type string
	Seq  *int64
	Data json.RawMessage
}

// Request describes one task turn. The manager must already have a
// conversation for ConversationID; ClientMsgID is used for idempotency.
type Request struct {
	Manager        Manager
	UserID         string
	ConversationID string
	Instruction    string
	ClientMsgID    string
	// BaselineSeq filters replayed broker frames. Hosts set it to the
	// conversation's MaxSeq before sending.
	BaselineSeq int64
	// Parts, when non-empty, replaces the single text part built from
	// Instruction.
	Parts []types.MessagePart
}

// Result is the terminal outcome of one task turn.
type Result struct {
	Content    string
	Tokens     int64
	StopReason string
}

// Run sends the task input and waits for message.finalize. Cancellation
// cancels the server-side turn and returns the error.
func Run(ctx context.Context, req Request) (*Result, error) {
	if req.Manager == nil {
		return nil, errors.New("task: nil manager")
	}
	if strings.TrimSpace(req.ConversationID) == "" {
		return nil, errors.New("task: conversation id required")
	}
	parts := req.Parts
	if len(parts) == 0 {
		parts = []types.MessagePart{types.TextPart{Text: req.Instruction}}
	}
	ch, unsubscribe, err := req.Manager.Subscribe(ctx, req.UserID, req.ConversationID)
	if err != nil {
		return nil, err
	}
	defer unsubscribe()

	if err := req.Manager.SendMessage(ctx, req.UserID, req.ConversationID, OutboundMessage{
		ClientMsgID: req.ClientMsgID,
		Parts:       parts,
	}); err != nil {
		return nil, err
	}

	result := &Result{}
	assistantID := ""
	for {
		select {
		case <-ctx.Done():
			_ = req.Manager.CancelTurn(context.Background(), req.UserID, req.ConversationID)
			return result, ctx.Err()
		case env, ok := <-ch:
			if !ok {
				return result, nil
			}
			if env.Seq != nil && *env.Seq <= req.BaselineSeq {
				continue
			}
			switch env.Type {
			case EventMessageNew:
				var data messageNewData
				if err := decode(env.Data, &data); err == nil && data.Message.Sender.Type == PrincipalAgent {
					assistantID = data.Message.ID
				}
			case EventUsage:
				var data usageData
				if err := decode(env.Data, &data); err != nil {
					continue
				}
				if assistantID == "" || data.MessageID == "" || data.MessageID == assistantID {
					result.Tokens += data.Tokens
				}
			case EventMessageFinalize:
				var data finalizeData
				if err := decode(env.Data, &data); err != nil {
					continue
				}
				result.StopReason = data.State
				if data.State == MessageStateFailed {
					if data.Reason != nil && *data.Reason != "" {
						result.StopReason = *data.Reason
					} else {
						result.StopReason = FailReasonUnknown
					}
				}
				var b strings.Builder
				for _, part := range data.Parts {
					if part.Type == PartTypeText {
						b.WriteString(part.Content)
					}
				}
				result.Content = b.String()
				return result, nil
			}
		}
	}
}

// Wire payloads. Only the fields Run needs are decoded; unknown fields are
// ignored, so the same structs tolerate protocol additions.
type messageNewData struct {
	Message struct {
		ID     string `json:"id"`
		Sender struct {
			Type string `json:"type"`
		} `json:"sender"`
	} `json:"message"`
}

type usageData struct {
	MessageID string `json:"message_id"`
	Tokens    int64  `json:"tokens"`
}

type finalizeData struct {
	State  string  `json:"state"`
	Reason *string `json:"reason,omitempty"`
	Parts  []struct {
		Type    string `json:"type"`
		Content string `json:"content"`
	} `json:"parts,omitempty"`
}

func decode(raw []byte, out any) error {
	if len(raw) == 0 {
		return errors.New("empty payload")
	}
	return json.Unmarshal(raw, out)
}
