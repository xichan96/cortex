package sessionproto

import (
	"encoding/json"
	"fmt"
	"sync"
	"time"
)

// NewEnvelope builds one protocol frame. Marshaling failures degrade to an
// empty object instead of dropping the frame.
func NewEnvelope(eventType string, convID *string, seq *int64, data any) AgentEnvelope {
	payload, err := json.Marshal(data)
	if err != nil {
		payload = []byte("{}")
	}
	return AgentEnvelope{
		V:      AgentProtocolVersion,
		Type:   eventType,
		ID:     NewEventID(),
		Ts:     time.Now().UnixMilli(),
		ConvID: convID,
		Seq:    seq,
		Data:   payload,
	}
}

// Transient builds a non-persistent frame (seq is explicitly null).
func Transient(eventType, convID string, data any) AgentEnvelope {
	return NewEnvelope(eventType, StringPtr(convID), nil, data)
}

// TransientNoConv builds a non-conversation transient frame (auth.expired).
func TransientNoConv(eventType string, data any) AgentEnvelope {
	return NewEnvelope(eventType, nil, nil, data)
}

// Persistent builds a persistent frame (seq is always non-nil).
func Persistent(eventType string, convID string, seq int64, data any) AgentEnvelope {
	return NewEnvelope(eventType, StringPtr(convID), &seq, data)
}

// StringPtr returns a pointer to s; useful for envelope ConvID fields.
func StringPtr(s string) *string { return &s }

var eventIDCounter struct {
	sync.Mutex
	n uint64
}

// NewEventID returns a frame id for logs/deduplication (not a business key).
func NewEventID() string {
	eventIDCounter.Lock()
	eventIDCounter.n++
	n := eventIDCounter.n
	eventIDCounter.Unlock()
	return fmt.Sprintf("ev_%x_%x", time.Now().UnixMilli(), n)
}

// AckEnvelope builds an ack frame.
func AckEnvelope(convID string, data AckData) AgentEnvelope {
	return Transient(AgentEventAck, convID, data)
}

// ErrorEnvelope builds an error frame.
func ErrorEnvelope(convID *string, code int, message string, ref *string) AgentEnvelope {
	return NewEnvelope(AgentEventError, convID, nil, ErrorData{Code: code, Message: message, Ref: ref})
}

// AuthExpiredEnvelope builds the final frame before the server closes a stale
// connection.
func AuthExpiredEnvelope(reason string) AgentEnvelope {
	return TransientNoConv(AgentEventAuthExpired, AuthExpiredData{Reason: reason})
}

// SyncGapFrames answers one sync.gap: message.new xN ascending, then
// sync.gap.done. next_seq is the last returned seq + 1 (since_seq + 1 when the
// page is empty).
func SyncGapFrames(convID string, sinceSeq int64, rows []AgentMessage, hasMore bool) []AgentEnvelope {
	frames := make([]AgentEnvelope, 0, len(rows)+1)
	nextSeq := sinceSeq + 1
	for _, row := range rows {
		frames = append(frames, Persistent(AgentEventMessageNew, convID, row.Seq, MessageNewData{Message: row}))
		nextSeq = row.Seq + 1
	}
	frames = append(frames, Transient(AgentEventSyncGapDone, convID, SyncGapDoneData{
		ConvID: convID, NextSeq: nextSeq, HasMore: hasMore,
	}))
	return frames
}

// SnapshotFrame is the per-conversation sync.gap.done sent when a connection
// opens. next_seq is last_seq + 1, never last_seq.
func SnapshotFrame(convID string, lastSeq int64) AgentEnvelope {
	return Transient(AgentEventSyncGapDone, convID, SyncGapDoneData{
		ConvID: convID, NextSeq: lastSeq + 1, HasMore: false,
	})
}

// RecallEnvelope broadcasts a recall while keeping the original message seq.
func RecallEnvelope(convID, messageID string, seq int64) AgentEnvelope {
	return Persistent(AgentEventMessageRecall, convID, seq, MessageRefData{MessageID: messageID})
}
