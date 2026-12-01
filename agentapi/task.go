package agentapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/xichan96/cortex/agent/task"
	"github.com/xichan96/cortex/agent/types"
	sessionproto "github.com/xichan96/cortex/dino/session/proto"
)

// ErrUnsupportedTaskPart is returned when a task message part cannot be
// represented on the session protocol (only text and inline images are).
var ErrUnsupportedTaskPart = errors.New("agentapi: unsupported task message part")

// taskRuntime is the subset of Manager that TaskManager needs. It exists so
// the adapter can be tested without constructing a full conversation runtime.
type taskRuntime interface {
	Subscribe(ctx context.Context, userID, convID string) (<-chan sessionproto.AgentEnvelope, func(), error)
	SendMessage(ctx context.Context, userID, convID string, req *sessionproto.MessageSendData) (*sessionproto.AckData, error)
	CancelTurn(ctx context.Context, userID, convID string) error
}

// TaskManager adapts a conversation runtime to task.Manager. It is the L4
// boundary that converts protocol DTOs into the neutral types L2 understands,
// keeping agent/task free of dino and agentapi imports.
type TaskManager struct {
	inner taskRuntime
}

// NewTaskManager wraps m for use with agent/task. A nil m yields an adapter
// whose methods fail instead of panicking.
func NewTaskManager(m *Manager) *TaskManager {
	if m == nil {
		// Avoid storing a typed nil in the interface: (*Manager)(nil) is not a
		// nil taskRuntime and would pass the guard below.
		return &TaskManager{}
	}
	return &TaskManager{inner: m}
}

// Subscribe streams conversation events as neutral task events. The returned
// unsubscribe is idempotent and stops the conversion goroutine.
func (t *TaskManager) Subscribe(
	ctx context.Context, userID, conversationID string,
) (<-chan task.Event, func(), error) {
	if t == nil || t.inner == nil {
		return nil, nil, errors.New("agentapi: nil task manager")
	}
	src, unsubscribe, err := t.inner.Subscribe(ctx, userID, conversationID)
	if err != nil {
		return nil, nil, err
	}

	out := make(chan task.Event, 16)
	done := make(chan struct{})
	var once sync.Once
	stop := func() {
		once.Do(func() {
			close(done)
			if unsubscribe != nil {
				unsubscribe()
			}
		})
	}

	go func() {
		defer close(out)
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case env, ok := <-src:
				if !ok {
					return
				}
				ev := task.Event{
					Type: env.Type,
					Seq:  env.Seq,
					Data: append(json.RawMessage(nil), env.Data...),
				}
				select {
				case out <- ev:
				case <-done:
					return
				}
			}
		}
	}()
	return out, stop, nil
}

// SendMessage converts neutral parts to protocol parts and submits the turn.
func (t *TaskManager) SendMessage(
	ctx context.Context, userID, conversationID string, msg task.OutboundMessage,
) error {
	if t == nil || t.inner == nil {
		return errors.New("agentapi: nil task manager")
	}
	parts, err := protocolPartsFromCortex(msg.Parts)
	if err != nil {
		return err
	}
	_, err = t.inner.SendMessage(ctx, userID, conversationID, &sessionproto.MessageSendData{
		ClientMsgID: msg.ClientMsgID,
		ConvID:      conversationID,
		Parts:       parts,
	})
	return err
}

// CancelTurn forwards the cancellation to the conversation runtime.
func (t *TaskManager) CancelTurn(ctx context.Context, userID, conversationID string) error {
	if t == nil || t.inner == nil {
		return errors.New("agentapi: nil task manager")
	}
	return t.inner.CancelTurn(ctx, userID, conversationID)
}

// protocolPartsFromCortex maps L2 message parts to the wire parts accepted by
// message.send. Inline image data is encoded as a data URL, mirroring
// sessionproto.ProtocolPartsToCortex.
func protocolPartsFromCortex(parts []types.MessagePart) ([]sessionproto.AgentMessagePart, error) {
	out := make([]sessionproto.AgentMessagePart, 0, len(parts))
	for idx, part := range parts {
		switch p := part.(type) {
		case types.TextPart:
			out = append(out, sessionproto.AgentMessagePart{
				Idx: idx, Type: sessionproto.AgentPartTypeText, Content: p.Text,
			})
		case types.ImageDataPart:
			if p.MIMEType == "" || len(p.Data) == 0 {
				return nil, fmt.Errorf("%w: empty image data", ErrUnsupportedTaskPart)
			}
			out = append(out, sessionproto.AgentMessagePart{
				Idx:     idx,
				Type:    sessionproto.AgentPartTypeImage,
				Content: "data:" + p.MIMEType + ";base64," + base64.StdEncoding.EncodeToString(p.Data),
			})
		default:
			return nil, fmt.Errorf("%w: %T", ErrUnsupportedTaskPart, part)
		}
	}
	return out, nil
}

// compile-time contract check.
var _ task.Manager = (*TaskManager)(nil)
