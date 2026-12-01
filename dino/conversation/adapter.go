// Package conversation maps dino protocol messages to the neutral view used by
// agent/conversation. It is the L3 adapter that keeps L2 free of protocol DTOs:
// hosts that persist or stream sessionproto.AgentMessage call these helpers
// before rendering exports or building context snapshots.
package conversation

import (
	agentconv "github.com/xichan96/cortex/agent/conversation"
	sessionproto "github.com/xichan96/cortex/dino/session/proto"
)

// Message maps one protocol message to the neutral export view.
func Message(msg sessionproto.AgentMessage) agentconv.Message {
	out := agentconv.Message{
		ID:           msg.ID,
		ConvID:       msg.ConvID,
		Seq:          msg.Seq,
		Sender:       agentconv.Principal{Type: msg.Sender.Type, ID: msg.Sender.ID},
		ClientMsgID:  msg.ClientMsgID,
		Parts:        Parts(msg.Parts),
		State:        msg.State,
		ReplyTo:      msg.ReplyTo,
		RegenerateOf: msg.RegenerateOf,
		Reason:       msg.Reason,
		CreatedAt:    msg.CreatedAt,
		UpdatedAt:    msg.UpdatedAt,
	}
	if msg.Usage != nil {
		out.Usage = &agentconv.MessageUsage{
			Tokens:           msg.Usage.Tokens,
			PromptTokens:     msg.Usage.PromptTokens,
			CompletionTokens: msg.Usage.CompletionTokens,
			CachedTokens:     msg.Usage.CachedTokens,
			CacheWriteTokens: msg.Usage.CacheWriteTokens,
			Cost:             msg.Usage.Cost,
			Currency:         msg.Usage.Currency,
		}
	}
	return out
}

// Messages maps a slice of protocol messages.
func Messages(msgs []sessionproto.AgentMessage) []agentconv.Message {
	if msgs == nil {
		return nil
	}
	out := make([]agentconv.Message, len(msgs))
	for i, msg := range msgs {
		out[i] = Message(msg)
	}
	return out
}

// Parts maps protocol parts, preserving every field the neutral view exposes.
func Parts(parts []sessionproto.AgentMessagePart) []agentconv.MessagePart {
	if parts == nil {
		return nil
	}
	out := make([]agentconv.MessagePart, len(parts))
	for i, part := range parts {
		out[i] = agentconv.MessagePart{
			Idx:     part.Idx,
			Type:    part.Type,
			Content: part.Content,
			Args:    part.Args,
			Result:  part.Result,
			Status:  part.Status,
		}
	}
	return out
}

// SnapshotMessage maps one protocol message to the snapshot input view.
func SnapshotMessage(msg sessionproto.AgentMessage) agentconv.ContextSnapshotMessage {
	return agentconv.ContextSnapshotMessage{
		ID:        msg.ID,
		Role:      roleOf(msg.Sender),
		CreatedAt: msg.CreatedAt,
		Parts:     Parts(msg.Parts),
	}
}

// SnapshotMessages maps protocol messages for BuildContextSnapshot.
func SnapshotMessages(msgs []sessionproto.AgentMessage) []agentconv.ContextSnapshotMessage {
	if msgs == nil {
		return nil
	}
	out := make([]agentconv.ContextSnapshotMessage, len(msgs))
	for i, msg := range msgs {
		out[i] = SnapshotMessage(msg)
	}
	return out
}

// roleOf maps the protocol principal to the display role snapshot logic
// understands: only "user" is special (explicit /skill: commands), everything
// else is an assistant turn.
func roleOf(sender sessionproto.AgentPrincipal) string {
	if sender.Type == sessionproto.AgentPrincipalUser {
		return "user"
	}
	return "assistant"
}
