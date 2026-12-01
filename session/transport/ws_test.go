package transport

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/xichan96/cortex/session/proto"
)

type fakeWSHost struct {
	ch        chan sessionproto.AgentEnvelope
	sends     int
	reads     int
	unknown   int
	convErr   error
	closeOnce sync.Once
}

func newFakeWSHost() *fakeWSHost { return &fakeWSHost{ch: make(chan sessionproto.AgentEnvelope, 16)} }

func (h *fakeWSHost) ConversationIDs(context.Context, string) ([]string, error) {
	if h.convErr != nil {
		return nil, h.convErr
	}
	return []string{"c1"}, nil
}
func (h *fakeWSHost) Subscribe(context.Context, string, string) (<-chan sessionproto.AgentEnvelope, func(), error) {
	// Mirror sessionproto.Broker.Unsubscribe, which closes the subscriber
	// channel: ServeWS's forwarding goroutine ranges over ch and only exits
	// when the host ends the subscription. A no-op cancel would leave that
	// goroutine behind after the client disconnects (caught by goleak).
	return h.ch, func() { h.closeOnce.Do(func() { close(h.ch) }) }, nil
}
func (h *fakeWSHost) SnapshotAll(context.Context, string) []sessionproto.AgentEnvelope {
	return []sessionproto.AgentEnvelope{sessionproto.SnapshotFrame("c1", 1)}
}
func (h *fakeWSHost) SendMessage(_ context.Context, _ string, convID string, req *sessionproto.MessageSendData) (*sessionproto.AckData, error) {
	h.sends++
	h.ch <- sessionproto.AckEnvelope(convID, sessionproto.AckData{ClientMsgID: req.ClientMsgID, Seq: 2, MessageID: "m2"})
	return nil, nil
}
func (h *fakeWSHost) MarkRead(context.Context, string, string, int64) error { return nil }
func (h *fakeWSHost) CancelTurn(context.Context, string, string) error      { return nil }
func (h *fakeWSHost) Regenerate(context.Context, string, string, string) error {
	return nil
}
func (h *fakeWSHost) RecallMessage(context.Context, string, string, string) error { return nil }
func (h *fakeWSHost) RespondApproval(string, bool) bool                           { return true }
func (h *fakeWSHost) RespondQuestion(context.Context, string, string, *sessionproto.QuestionRespondData) error {
	return nil
}
func (h *fakeWSHost) ListMessagesPage(context.Context, string, string, *int64, *int64, int) (*sessionproto.AgentMessagesPage, error) {
	h.reads++
	return &sessionproto.AgentMessagesPage{Messages: []sessionproto.AgentMessage{{ID: "m2", ConvID: "c1", Seq: 2}}, NextSeq: 3}, nil
}
func (h *fakeWSHost) ErrorFrame(convID *string, err error, ref *string) sessionproto.AgentEnvelope {
	return sessionproto.ErrorEnvelope(convID, 500, err.Error(), ref)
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

	read := func() sessionproto.AgentEnvelope {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		var env sessionproto.AgentEnvelope
		if err := json.Unmarshal(raw, &env); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return env
	}
	if env := read(); env.Type != sessionproto.AgentEventSyncGapDone {
		t.Fatalf("snapshot = %s", env.Type)
	}

	send := func(typ string, data any) {
		raw, _ := json.Marshal(map[string]any{"v": 1, "type": typ, "data": data})
		if err := conn.WriteMessage(websocket.TextMessage, raw); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	send(sessionproto.AgentEventMessageSend, map[string]any{
		"client_msg_id": "cm1", "conv_id": "c1",
		"parts": []map[string]any{{"idx": 0, "type": "text", "content": "hi"}},
	})
	if env := read(); env.Type != sessionproto.AgentEventAck {
		t.Fatalf("ack = %s", env.Type)
	}
	if host.sends != 1 {
		t.Fatalf("sends = %d", host.sends)
	}

	send(sessionproto.AgentEventSyncGap, map[string]any{"conv_id": "c1", "since_seq": 0, "limit": 10})
	if env := read(); env.Type != sessionproto.AgentEventMessageNew {
		t.Fatalf("gap message = %s", env.Type)
	}
	if env := read(); env.Type != sessionproto.AgentEventSyncGapDone {
		t.Fatalf("gap done = %s", env.Type)
	}

	send("nope", map[string]any{})
	if env := read(); env.Type != sessionproto.AgentEventError {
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
	var env sessionproto.AgentEnvelope
	_, raw, _ := conn.ReadMessage()
	_ = json.Unmarshal(raw, &env)
	if env.Type != sessionproto.AgentEventError {
		t.Fatalf("version response = %s", env.Type)
	}
	var data sessionproto.ErrorData
	_ = json.Unmarshal(env.Data, &data)
	if data.Code != WSCodeUnsupportedVersion {
		t.Fatalf("code = %d", data.Code)
	}
}

func TestServeWSMalformedFrame(t *testing.T) {
	host := newFakeWSHost()
	up := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		ServeWS(conn, host, "u1", "1")
	}))
	defer srv.Close()

	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))

	// Drain the initial snapshot frame.
	if _, _, err := conn.ReadMessage(); err != nil {
		t.Fatalf("read snapshot: %v", err)
	}
	if err := conn.WriteMessage(websocket.TextMessage, []byte("{not json")); err != nil {
		t.Fatalf("write malformed frame: %v", err)
	}
	_, raw, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("read error frame: %v", err)
	}
	var env sessionproto.AgentEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if env.Type != sessionproto.AgentEventError {
		t.Fatalf("response type = %s, want error", env.Type)
	}
	var data sessionproto.ErrorData
	_ = json.Unmarshal(env.Data, &data)
	if data.Code != WSCodeBadParams {
		t.Fatalf("code = %d, want %d", data.Code, WSCodeBadParams)
	}
}

func TestServeWSHostConnectError(t *testing.T) {
	host := newFakeWSHost()
	host.convErr = errors.New("lookup failed")
	up := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		ServeWS(conn, host, "u1", "1")
	}))
	defer srv.Close()

	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, raw, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	var env sessionproto.AgentEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if env.Type != sessionproto.AgentEventError {
		t.Fatalf("response = %s, want error", env.Type)
	}
}

func TestServeWSStopsWhenClientCloses(t *testing.T) {
	host := newFakeWSHost()
	up := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	done := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		ServeWS(conn, host, "u1", "1")
		close(done)
	}))
	defer srv.Close()

	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	_ = conn.Close()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("ServeWS did not return after client close")
	}
}

func TestServeWSNilArguments(t *testing.T) {
	ServeWS(nil, newFakeWSHost(), "u1", "1")
	ServeWS(nil, nil, "", "")
}
