package sessionproto

import (
	"context"
	"encoding/json"
	"time"
)

// ToAgentMessage converts a stored protocol row into the wire message shape.
// Parts/tools/usage are JSON documents written by the event mapper; malformed
// parts fall back to one text part so a damaged row cannot break reconnect.
func ToAgentMessage(m *Message) AgentMessage {
	if m == nil {
		return AgentMessage{}
	}
	parts := make([]AgentMessagePart, 0)
	if m.Parts != "" {
		_ = json.Unmarshal([]byte(m.Parts), &parts)
	}
	if len(parts) == 0 {
		parts = []AgentMessagePart{{Idx: 0, Type: AgentPartTypeText, Content: m.Content}}
	}
	senderType := AgentPrincipalAgent
	if m.Role == "user" {
		senderType = AgentPrincipalUser
	}
	var usage *AgentMessageUsage
	if m.Usage != "" {
		var u AgentMessageUsage
		if err := json.Unmarshal([]byte(m.Usage), &u); err == nil {
			usage = &u
		}
	}
	return AgentMessage{
		ID:          m.ID,
		ConvID:      m.ConversationID,
		Seq:         m.Seq,
		Sender:      AgentPrincipal{Type: senderType, ID: senderType},
		ClientMsgID: m.ClientMsgID,
		Parts:       parts,
		State:       m.State,
		Reason:      optional(m.Reason),
		Usage:       usage,
		CreatedAt:   m.CreatedAt.UnixMilli(),
		UpdatedAt:   m.UpdatedAt.UnixMilli(),
	}
}

// SyncGap reads one page from the store and returns message.new frames followed
// by sync.gap.done. Errors are swallowed into an empty done frame so the client
// never stays in backfilling.
func SyncGap(ctx context.Context, store Store, convID string, sinceSeq int64, limit int) []AgentEnvelope {
	if limit <= 0 {
		limit = 200
	}
	rows, err := store.Since(ctx, convID, sinceSeq, limit)
	if err != nil {
		return SyncGapFrames(convID, sinceSeq, nil, false)
	}
	msgs := make([]AgentMessage, 0, len(rows))
	for _, row := range rows {
		msgs = append(msgs, ToAgentMessage(row))
	}
	return SyncGapFrames(convID, sinceSeq, msgs, len(rows) == limit)
}

// NowMillis is a small helper for hosts that fill CreatedAt/UpdatedAt.
func NowMillis() int64 { return time.Now().UnixMilli() }

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
