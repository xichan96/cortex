// Package task runs one unattended agent turn against an agentapi.Manager and
// collects the final content, usage and stop reason. Session creation, quota
// and cleanup remain host concerns.
package task

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/xichan96/cortex/agentapi"
	proto "github.com/xichan96/cortex/dino/session/proto"
)

// Request describes one task turn. The manager must already have a
// conversation for ConversationID; ClientMsgID is used for idempotency.
type Request struct {
	Manager        *agentapi.Manager
	UserID         string
	ConversationID string
	Instruction    string
	ClientMsgID    string
	// BaselineSeq filters replayed broker frames. Hosts set it to the
	// conversation's MaxSeq before sending.
	BaselineSeq int64
	// Parts, when non-empty, replaces the single text part built from
	// Instruction.
	Parts []proto.AgentMessagePart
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
		parts = []proto.AgentMessagePart{{
			Idx: 0, Type: proto.AgentPartTypeText, Content: req.Instruction,
		}}
	}
	ch, unsubscribe, err := req.Manager.Subscribe(ctx, req.UserID, req.ConversationID)
	if err != nil {
		return nil, err
	}
	defer unsubscribe()

	if _, err := req.Manager.SendMessage(ctx, req.UserID, req.ConversationID, &proto.MessageSendData{
		ClientMsgID: req.ClientMsgID,
		ConvID:      req.ConversationID,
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
			case proto.AgentEventMessageNew:
				var data proto.MessageNewData
				if err := decode(env.Data, &data); err == nil && data.Message.Sender.Type == proto.AgentPrincipalAgent {
					assistantID = data.Message.ID
				}
			case proto.AgentEventUsage:
				var data proto.AgentUsageData
				if err := decode(env.Data, &data); err != nil {
					continue
				}
				if assistantID == "" || data.MessageID == "" || data.MessageID == assistantID {
					result.Tokens += data.Tokens
				}
			case proto.AgentEventMessageFinalize:
				var data proto.MessageFinalizeData
				if err := decode(env.Data, &data); err != nil {
					continue
				}
				result.StopReason = data.State
				if data.State == proto.AgentMessageStateFailed {
					if data.Reason != nil && *data.Reason != "" {
						result.StopReason = *data.Reason
					} else {
						result.StopReason = proto.AgentFailReasonUnknown
					}
				}
				var b strings.Builder
				for _, part := range data.Parts {
					if part.Type == proto.AgentPartTypeText {
						b.WriteString(part.Content)
					}
				}
				result.Content = b.String()
				return result, nil
			}
		}
	}
}

func decode(raw []byte, out any) error {
	if len(raw) == 0 {
		return errors.New("empty payload")
	}
	return json.Unmarshal(raw, out)
}
