package agentapi

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/task"
	"github.com/xichan96/cortex/agent/types"
	sessionproto "github.com/xichan96/cortex/dino/session/proto"
)

type fakeTaskRuntime struct {
	stream       chan sessionproto.AgentEnvelope
	sendReq      *sessionproto.MessageSendData
	sendUser     string
	sendConv     string
	cancelUser   string
	cancelConv   string
	unsubbed     bool
	subscribeErr error
}

func (f *fakeTaskRuntime) Subscribe(
	context.Context, string, string,
) (<-chan sessionproto.AgentEnvelope, func(), error) {
	if f.subscribeErr != nil {
		return nil, nil, f.subscribeErr
	}
	return f.stream, func() { f.unsubbed = true }, nil
}

func (f *fakeTaskRuntime) SendMessage(
	_ context.Context, userID, convID string, req *sessionproto.MessageSendData,
) (*sessionproto.AckData, error) {
	f.sendReq = req
	f.sendUser, f.sendConv = userID, convID
	return &sessionproto.AckData{}, nil
}

func (f *fakeTaskRuntime) CancelTurn(_ context.Context, userID, convID string) error {
	f.cancelUser, f.cancelConv = userID, convID
	return nil
}

func TestTaskManagerSubscribeConvertsEvents(t *testing.T) {
	seq := int64(7)
	stream := make(chan sessionproto.AgentEnvelope, 1)
	stream <- sessionproto.AgentEnvelope{
		Type: sessionproto.AgentEventMessageFinalize,
		Seq:  &seq,
		Data: json.RawMessage(`{"state":"final"}`),
	}
	runtime := &fakeTaskRuntime{stream: stream}
	adapter := &TaskManager{inner: runtime}

	ch, stop, err := adapter.Subscribe(context.Background(), "u1", "c1")
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	if stop == nil {
		t.Fatal("Subscribe returned nil unsubscribe")
	}

	select {
	case ev, ok := <-ch:
		if !ok {
			t.Fatal("event channel closed early")
		}
		if ev.Type != sessionproto.AgentEventMessageFinalize || ev.Seq == nil || *ev.Seq != 7 {
			t.Fatalf("event = %+v", ev)
		}
		if string(ev.Data) != `{"state":"final"}` {
			t.Fatalf("data = %s", ev.Data)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for event")
	}

	stop()
	stop() // idempotent
	if !runtime.unsubbed {
		t.Fatal("runtime unsubscribe was not called")
	}
	select {
	case _, ok := <-ch:
		if ok {
			t.Fatal("event channel should close after unsubscribe")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("event channel did not close after unsubscribe")
	}
}

func TestTaskManagerSubscribeError(t *testing.T) {
	want := errors.New("no stream")
	adapter := &TaskManager{inner: &fakeTaskRuntime{subscribeErr: want}}
	if _, _, err := adapter.Subscribe(context.Background(), "u", "c"); !errors.Is(err, want) {
		t.Fatalf("err = %v, want %v", err, want)
	}
}

func TestTaskManagerSendMessageConvertsParts(t *testing.T) {
	runtime := &fakeTaskRuntime{}
	adapter := &TaskManager{inner: runtime}
	msg := task.OutboundMessage{
		ClientMsgID: "cm1",
		Parts: []types.MessagePart{
			types.TextPart{Text: "hello"},
			types.ImageDataPart{Data: []byte("png"), MIMEType: "image/png"},
		},
	}
	if err := adapter.SendMessage(context.Background(), "u1", "c1", msg); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	req := runtime.sendReq
	if runtime.sendUser != "u1" || runtime.sendConv != "c1" || req == nil {
		t.Fatalf("routing user=%q conv=%q req=%+v", runtime.sendUser, runtime.sendConv, req)
	}
	if req.ClientMsgID != "cm1" || req.ConvID != "c1" {
		t.Fatalf("req = %+v", req)
	}
	if len(req.Parts) != 2 {
		t.Fatalf("parts = %+v", req.Parts)
	}
	if req.Parts[0].Idx != 0 || req.Parts[0].Type != sessionproto.AgentPartTypeText || req.Parts[0].Content != "hello" {
		t.Fatalf("text part = %+v", req.Parts[0])
	}
	const wantImage = "data:image/png;base64,cG5n"
	if req.Parts[1].Idx != 1 || req.Parts[1].Type != sessionproto.AgentPartTypeImage || req.Parts[1].Content != wantImage {
		t.Fatalf("image part = %+v, want content %q", req.Parts[1], wantImage)
	}
}

func TestTaskManagerSendMessageRejectsUnsupportedParts(t *testing.T) {
	tests := []struct {
		name string
		part types.MessagePart
	}{
		{name: "image url", part: types.ImageURLPart{URL: "https://example.com/x.png"}},
		{name: "empty image", part: types.ImageDataPart{MIMEType: "image/png"}},
		{name: "missing mime", part: types.ImageDataPart{Data: []byte("x")}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			adapter := &TaskManager{inner: &fakeTaskRuntime{}}
			err := adapter.SendMessage(context.Background(), "u", "c", task.OutboundMessage{
				Parts: []types.MessagePart{tc.part},
			})
			if !errors.Is(err, ErrUnsupportedTaskPart) {
				t.Fatalf("err = %v, want ErrUnsupportedTaskPart", err)
			}
		})
	}
}

func TestTaskManagerCancelTurnForwards(t *testing.T) {
	runtime := &fakeTaskRuntime{}
	adapter := &TaskManager{inner: runtime}
	if err := adapter.CancelTurn(context.Background(), "u1", "c1"); err != nil {
		t.Fatalf("CancelTurn: %v", err)
	}
	if runtime.cancelUser != "u1" || runtime.cancelConv != "c1" {
		t.Fatalf("cancel = %q/%q", runtime.cancelUser, runtime.cancelConv)
	}
}

func TestTaskManagerNilRuntimeIsSafe(t *testing.T) {
	adapter := NewTaskManager(nil)
	if _, _, err := adapter.Subscribe(context.Background(), "u", "c"); err == nil {
		t.Fatal("Subscribe on nil runtime must fail")
	}
	if err := adapter.SendMessage(context.Background(), "u", "c", task.OutboundMessage{}); err == nil {
		t.Fatal("SendMessage on nil runtime must fail")
	}
	if err := adapter.CancelTurn(context.Background(), "u", "c"); err == nil {
		t.Fatal("CancelTurn on nil runtime must fail")
	}
}
