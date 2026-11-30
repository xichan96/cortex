package sessionproto

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

type fakeWSHost struct {
	ch      chan AgentEnvelope
	sends   int
	reads   int
	unknown int
}

func newFakeWSHost() *fakeWSHost { return &fakeWSHost{ch: make(chan AgentEnvelope, 16)} }

func (h *fakeWSHost) ConversationIDs(context.Context, string) ([]string, error) {
	return []string{"c1"}, nil
}
func (h *fakeWSHost) Subscribe(context.Context, string, string) (<-chan AgentEnvelope, func(), error) {
	return h.ch, func() {}, nil
}
func (h *fakeWSHost) SnapshotAll(context.Context, string) []AgentEnvelope {
	return []AgentEnvelope{SnapshotFrame("c1", 1)}
}
func (h *fakeWSHost) SendMessage(_ context.Context, _ string, convID string, req *MessageSendData) (*AckData, error) {
	h.sends++
	h.ch <- AckEnvelope(convID, AckData{ClientMsgID: req.ClientMsgID, Seq: 2, MessageID: "m2"})
	return nil, nil
}
func (h *fakeWSHost) MarkRead(context.Context, string, string, int64) error { return nil }
func (h *fakeWSHost) CancelTurn(context.Context, string, string) error      { return nil }
func (h *fakeWSHost) Regenerate(context.Context, string, string, string) error {
	return nil
}
func (h *fakeWSHost) RecallMessage(context.Context, string, string, string) error { return nil }
func (h *fakeWSHost) RespondApproval(string, bool) bool                           { return true }
func (h *fakeWSHost) RespondQuestion(context.Context, string, string, *QuestionRespondData) error {
	return nil
}
func (h *fakeWSHost) ListMessagesPage(context.Context, string, string, *int64, *int64, int) (*AgentMessagesPage, error) {
	h.reads++
	return &AgentMessagesPage{Messages: []AgentMessage{{ID: "m2", ConvID: "c1", Seq: 2}}, NextSeq: 3}, nil
}
func (h *fakeWSHost) ErrorFrame(convID *string, err error, ref *string) AgentEnvelope {
	return ErrorEnvelope(convID, 500, err.Error(), ref)
}

func TestServeWSProtocolRoundTrip(t *testing.T) {
	host := newFakeWSHost()
	up := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		ServeWS(conn, host, "u1", r.URL.Query().Get("v"))
	}))
	defer srv.Close()

	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"?v=1", nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))

	read := func() AgentEnvelope {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		var env AgentEnvelope
		if err := json.Unmarshal(raw, &env); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return env
	}
	if env := read(); env.Type != AgentEventSyncGapDone {
		t.Fatalf("snapshot = %s", env.Type)
	}

	send := func(typ string, data any) {
		raw, _ := json.Marshal(map[string]any{"v": 1, "type": typ, "data": data})
		if err := conn.WriteMessage(websocket.TextMessage, raw); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	send(AgentEventMessageSend, map[string]any{
		"client_msg_id": "cm1", "conv_id": "c1",
		"parts": []map[string]any{{"idx": 0, "type": "text", "content": "hi"}},
	})
	if env := read(); env.Type != AgentEventAck {
		t.Fatalf("ack = %s", env.Type)
	}
	if host.sends != 1 {
		t.Fatalf("sends = %d", host.sends)
	}

	send(AgentEventSyncGap, map[string]any{"conv_id": "c1", "since_seq": 0, "limit": 10})
	if env := read(); env.Type != AgentEventMessageNew {
		t.Fatalf("gap message = %s", env.Type)
	}
	if env := read(); env.Type != AgentEventSyncGapDone {
		t.Fatalf("gap done = %s", env.Type)
	}

	send("nope", map[string]any{})
	if env := read(); env.Type != AgentEventError {
		t.Fatalf("unknown event response = %s", env.Type)
	}
}

func TestServeWSRejectsVersion(t *testing.T) {
	host := newFakeWSHost()
	up := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		ServeWS(conn, host, "u1", "2")
	}))
	defer srv.Close()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	var env AgentEnvelope
	_, raw, _ := conn.ReadMessage()
	_ = json.Unmarshal(raw, &env)
	if env.Type != AgentEventError {
		t.Fatalf("version response = %s", env.Type)
	}
	var data ErrorData
	_ = json.Unmarshal(env.Data, &data)
	if data.Code != WSCodeUnsupportedVersion {
		t.Fatalf("code = %d", data.Code)
	}
}
