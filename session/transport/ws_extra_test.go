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

// extraWSHost is a programmable WSHost for the frame-handler tests.
type extraWSHost struct {
	mu sync.Mutex

	convIDs []string
	convErr error

	subErr      error
	subscribeFn func()
	subs        []chan sessionproto.AgentEnvelope
	cancels     int

	snapshot []sessionproto.AgentEnvelope

	sendErr     error
	readErr     error
	cancelErr   error
	regenErr    error
	recallErr   error
	questionErr error
	listErr     error
	approve     bool

	sendCalls     int
	readCalls     int
	cancelCalls   int
	regenCalls    int
	recallCalls   int
	questionCalls int
	listCalls     int

	lastSend       *sessionproto.MessageSendData
	lastReadSeq    int64
	lastConv       string
	lastRegenerate string
	lastRecall     string
	lastApproval   string
	lastApproved   bool
	lastQuestion   *sessionproto.QuestionRespondData
}

func (h *extraWSHost) ConversationIDs(context.Context, string) ([]string, error) {
	return h.convIDs, h.convErr
}

func (h *extraWSHost) Subscribe(context.Context, string, string) (<-chan sessionproto.AgentEnvelope, func(), error) {
	h.mu.Lock()
	if h.subErr != nil {
		err := h.subErr
		h.mu.Unlock()
		return nil, nil, err
	}
	ch := make(chan sessionproto.AgentEnvelope)
	h.subs = append(h.subs, ch)
	fn := h.subscribeFn
	h.mu.Unlock()
	if fn != nil {
		fn()
	}
	var once sync.Once
	cancel := func() {
		once.Do(func() {
			h.mu.Lock()
			h.cancels++
			for i, candidate := range h.subs {
				if candidate == ch {
					h.subs = append(h.subs[:i], h.subs[i+1:]...)
					break
				}
			}
			h.mu.Unlock()
			close(ch)
		})
	}
	return ch, cancel, nil
}

func (h *extraWSHost) SnapshotAll(context.Context, string) []sessionproto.AgentEnvelope {
	return h.snapshot
}

func (h *extraWSHost) SendMessage(_ context.Context, _ string, convID string, req *sessionproto.MessageSendData) (*sessionproto.AckData, error) {
	h.mu.Lock()
	h.sendCalls++
	h.lastSend = req
	h.lastConv = convID
	err := h.sendErr
	h.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return &sessionproto.AckData{ClientMsgID: req.ClientMsgID, Seq: 1, MessageID: "m1"}, nil
}

func (h *extraWSHost) MarkRead(_ context.Context, _ string, convID string, seq int64) error {
	h.mu.Lock()
	h.readCalls++
	h.lastConv, h.lastReadSeq = convID, seq
	err := h.readErr
	h.mu.Unlock()
	return err
}

func (h *extraWSHost) CancelTurn(_ context.Context, _ string, convID string) error {
	h.mu.Lock()
	h.cancelCalls++
	h.lastConv = convID
	err := h.cancelErr
	h.mu.Unlock()
	return err
}

func (h *extraWSHost) Regenerate(_ context.Context, _ string, convID, messageID string) error {
	h.mu.Lock()
	h.regenCalls++
	h.lastConv, h.lastRegenerate = convID, messageID
	err := h.regenErr
	h.mu.Unlock()
	return err
}

func (h *extraWSHost) RecallMessage(_ context.Context, _ string, convID, messageID string) error {
	h.mu.Lock()
	h.recallCalls++
	h.lastConv, h.lastRecall = convID, messageID
	err := h.recallErr
	h.mu.Unlock()
	return err
}

func (h *extraWSHost) RespondApproval(requestID string, approved bool) bool {
	h.mu.Lock()
	h.lastApproval, h.lastApproved = requestID, approved
	ok := h.approve
	h.mu.Unlock()
	return ok
}

func (h *extraWSHost) RespondQuestion(_ context.Context, _ string, convID string, req *sessionproto.QuestionRespondData) error {
	h.mu.Lock()
	h.questionCalls++
	h.lastConv, h.lastQuestion = convID, req
	err := h.questionErr
	h.mu.Unlock()
	return err
}

func (h *extraWSHost) ListMessagesPage(_ context.Context, _ string, convID string, sinceSeq, _ *int64, limit int) (*sessionproto.AgentMessagesPage, error) {
	h.mu.Lock()
	h.listCalls++
	h.lastConv = convID
	err := h.listErr
	h.mu.Unlock()
	if err != nil {
		return nil, err
	}
	var seq int64
	if sinceSeq != nil {
		seq = *sinceSeq + 1
	}
	return &sessionproto.AgentMessagesPage{
		Messages: []sessionproto.AgentMessage{{ID: "m", ConvID: convID, Seq: seq}},
		NextSeq:  seq + 1,
		HasMore:  limit == 42,
	}, nil
}

func (h *extraWSHost) ErrorFrame(convID *string, err error, ref *string) sessionproto.AgentEnvelope {
	return sessionproto.ErrorEnvelope(convID, 500, err.Error(), ref)
}

func (h *extraWSHost) closeSubs() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, ch := range h.subs {
		close(ch)
	}
	h.subs = nil
}

func (h *extraWSHost) subCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs)
}

func newTestWSConn(t *testing.T, host WSHost) *wsConn {
	t.Helper()
	w := &wsConn{
		host:       host,
		userID:     "u1",
		out:        make(chan []byte, 64),
		subs:       make(map[string]func()),
		done:       make(chan struct{}),
		writerDone: make(chan struct{}),
	}
	t.Cleanup(w.close)
	return w
}

func drainFrames(t *testing.T, w *wsConn) []sessionproto.AgentEnvelope {
	t.Helper()
	var out []sessionproto.AgentEnvelope
	for {
		select {
		case raw := <-w.out:
			var env sessionproto.AgentEnvelope
			if err := json.Unmarshal(raw, &env); err != nil {
				t.Fatalf("decode outbound frame: %v", err)
			}
			out = append(out, env)
		case <-time.After(50 * time.Millisecond):
			return out
		}
	}
}

func frameWithData(t *testing.T, typ string, convID *string, data any) []byte {
	t.Helper()
	payload, err := json.Marshal(data)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	raw, err := json.Marshal(sessionproto.AgentEnvelope{Type: typ, ConvID: convID, Data: payload})
	if err != nil {
		t.Fatalf("marshal envelope: %v", err)
	}
	return raw
}

func errorCode(t *testing.T, env sessionproto.AgentEnvelope) int {
	t.Helper()
	if env.Type != sessionproto.AgentEventError {
		t.Fatalf("frame type = %s, want error", env.Type)
	}
	var data sessionproto.ErrorData
	if err := json.Unmarshal(env.Data, &data); err != nil {
		t.Fatalf("decode error data: %v", err)
	}
	return data.Code
}

func TestHandleFrameBadJSON(t *testing.T) {
	host := &extraWSHost{}
	w := newTestWSConn(t, host)
	w.handleFrame([]byte("{not json"))
	frames := drainFrames(t, w)
	if len(frames) != 1 || errorCode(t, frames[0]) != WSCodeBadParams {
		t.Fatalf("frames = %+v", frames)
	}
}

func TestHandleFrameMessageSend(t *testing.T) {
	cases := []struct {
		name    string
		data    any
		sendErr error
		wantErr bool
	}{
		{"missing client id", map[string]any{"conv_id": "c1", "parts": []any{map[string]any{"type": "text"}}}, nil, true},
		{"missing conv", map[string]any{"client_msg_id": "x", "parts": []any{map[string]any{"type": "text"}}}, nil, true},
		{"missing parts", map[string]any{"client_msg_id": "x", "conv_id": "c1"}, nil, true},
		{"host error", map[string]any{"client_msg_id": "x", "conv_id": "c1", "parts": []any{map[string]any{"type": "text"}}}, errors.New("boom"), true},
		{"ok", map[string]any{"client_msg_id": "x", "conv_id": "c1", "parts": []any{map[string]any{"type": "text"}}}, nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			host := &extraWSHost{sendErr: tc.sendErr}
			t.Cleanup(host.closeSubs)
			w := newTestWSConn(t, host)
			w.handleFrame(frameWithData(t, sessionproto.AgentEventMessageSend, sessionproto.StringPtr("c1"), tc.data))
			frames := drainFrames(t, w)
			if tc.wantErr {
				if len(frames) != 1 || errorCode(t, frames[0]) != 500 && errorCode(t, frames[0]) != WSCodeBadParams {
					t.Fatalf("frames = %+v", frames)
				}
			} else if len(frames) != 0 {
				t.Fatalf("unexpected frames = %+v", frames)
			}
		})
	}
}

func TestHandleFrameRead(t *testing.T) {
	host := &extraWSHost{}
	t.Cleanup(host.closeSubs)
	w := newTestWSConn(t, host)
	w.handleFrame(frameWithData(t, sessionproto.AgentEventRead, sessionproto.StringPtr("c1"), map[string]any{}))
	if frames := drainFrames(t, w); len(frames) != 1 || errorCode(t, frames[0]) != WSCodeBadParams {
		t.Fatalf("invalid read frames = %+v", frames)
	}

	w.handleFrame(frameWithData(t, sessionproto.AgentEventRead, sessionproto.StringPtr("c1"), sessionproto.ReadData{ConvID: "c1", Seq: 9}))
	if host.readCalls != 1 || host.lastReadSeq != 9 {
		t.Fatalf("read calls = %d seq = %d", host.readCalls, host.lastReadSeq)
	}

	host.readErr = errors.New("read failed")
	w.handleFrame(frameWithData(t, sessionproto.AgentEventRead, sessionproto.StringPtr("c1"), sessionproto.ReadData{ConvID: "c1"}))
	if frames := drainFrames(t, w); len(frames) != 1 || errorCode(t, frames[0]) != 500 {
		t.Fatalf("read error frames = %+v", frames)
	}
}

func TestHandleFrameSyncGap(t *testing.T) {
	host := &extraWSHost{}
	t.Cleanup(host.closeSubs)
	w := newTestWSConn(t, host)
	w.handleFrame(frameWithData(t, sessionproto.AgentEventSyncGap, sessionproto.StringPtr("c1"), map[string]any{}))
	if frames := drainFrames(t, w); len(frames) != 1 || errorCode(t, frames[0]) != WSCodeBadParams {
		t.Fatalf("invalid gap frames = %+v", frames)
	}

	w.handleFrame(frameWithData(t, sessionproto.AgentEventSyncGap, sessionproto.StringPtr("c1"),
		sessionproto.SyncGapData{ConvID: "c1", SinceSeq: 4, Limit: 42}))
	frames := drainFrames(t, w)
	if len(frames) != 2 || frames[0].Type != sessionproto.AgentEventMessageNew || frames[1].Type != sessionproto.AgentEventSyncGapDone {
		t.Fatalf("gap frames = %+v", frames)
	}

	host.listErr = errors.New("page failed")
	w.handleFrame(frameWithData(t, sessionproto.AgentEventSyncGap, sessionproto.StringPtr("c1"),
		sessionproto.SyncGapData{ConvID: "c1"}))
	frames = drainFrames(t, w)
	if len(frames) != 2 || errorCode(t, frames[0]) != 500 || frames[1].Type != sessionproto.AgentEventSyncGapDone {
		t.Fatalf("gap error frames = %+v", frames)
	}
}

func TestHandleFrameRefEvents(t *testing.T) {
	cases := []struct {
		typ   string
		field *int
	}{
		{sessionproto.AgentEventMessageCancel, nil},
		{sessionproto.AgentEventMessageRegenerate, nil},
		{sessionproto.AgentEventMessageRecall, nil},
	}
	for _, tc := range cases {
		t.Run(tc.typ, func(t *testing.T) {
			host := &extraWSHost{}
			t.Cleanup(host.closeSubs)
			w := newTestWSConn(t, host)

			// Missing message_id.
			w.handleFrame(frameWithData(t, tc.typ, sessionproto.StringPtr("c1"), map[string]any{}))
			if frames := drainFrames(t, w); len(frames) != 1 || errorCode(t, frames[0]) != WSCodeBadParams {
				t.Fatalf("missing id frames = %+v", frames)
			}
			// Missing conv_id.
			w.handleFrame(frameWithData(t, tc.typ, nil, sessionproto.MessageRefData{MessageID: "m1"}))
			if frames := drainFrames(t, w); len(frames) != 1 || errorCode(t, frames[0]) != WSCodeBadParams {
				t.Fatalf("missing conv frames = %+v", frames)
			}
			// Valid.
			w.handleFrame(frameWithData(t, tc.typ, sessionproto.StringPtr("c1"), sessionproto.MessageRefData{MessageID: "m1"}))
			if frames := drainFrames(t, w); len(frames) != 0 {
				t.Fatalf("valid frames = %+v", frames)
			}
		})
	}

	host := &extraWSHost{cancelErr: errors.New("cancel"), regenErr: errors.New("regen"), recallErr: errors.New("recall")}
	t.Cleanup(host.closeSubs)
	w := newTestWSConn(t, host)
	for _, typ := range []string{sessionproto.AgentEventMessageCancel, sessionproto.AgentEventMessageRegenerate, sessionproto.AgentEventMessageRecall} {
		w.handleFrame(frameWithData(t, typ, sessionproto.StringPtr("c1"), sessionproto.MessageRefData{MessageID: "m1"}))
		if frames := drainFrames(t, w); len(frames) != 1 || errorCode(t, frames[0]) != 500 {
			t.Fatalf("%s error frames = %+v", typ, frames)
		}
	}
	if host.lastRegenerate != "m1" || host.lastRecall != "m1" {
		t.Fatalf("last regen/recall = %q/%q", host.lastRegenerate, host.lastRecall)
	}
}

func TestHandleFrameApprovalRespond(t *testing.T) {
	host := &extraWSHost{approve: true}
	t.Cleanup(host.closeSubs)
	w := newTestWSConn(t, host)

	w.handleFrame(frameWithData(t, sessionproto.AgentEventApprovalRespond, sessionproto.StringPtr("c1"), map[string]any{}))
	if frames := drainFrames(t, w); len(frames) != 1 || errorCode(t, frames[0]) != WSCodeBadParams {
		t.Fatalf("missing approval frames = %+v", frames)
	}

	w.handleFrame(frameWithData(t, sessionproto.AgentEventApprovalRespond, sessionproto.StringPtr("c1"),
		sessionproto.ApprovalRespondData{ApprovalID: "a1", Decision: sessionproto.AgentApprovalDecisionAllow}))
	if host.lastApproval != "a1" || !host.lastApproved {
		t.Fatalf("approval = %q/%v", host.lastApproval, host.lastApproved)
	}
	if frames := drainFrames(t, w); len(frames) != 0 {
		t.Fatalf("allow frames = %+v", frames)
	}

	w.handleFrame(frameWithData(t, sessionproto.AgentEventApprovalRespond, sessionproto.StringPtr("c1"),
		sessionproto.ApprovalRespondData{ApprovalID: "a2", Decision: sessionproto.AgentApprovalDecisionDeny}))
	if host.lastApproved {
		t.Fatal("deny decision mapped to allow")
	}

	host.approve = false
	w.handleFrame(frameWithData(t, sessionproto.AgentEventApprovalRespond, sessionproto.StringPtr("c1"),
		sessionproto.ApprovalRespondData{ApprovalID: "a3", Decision: sessionproto.AgentApprovalDecisionAllow}))
	frames := drainFrames(t, w)
	if len(frames) != 1 || errorCode(t, frames[0]) != WSCodeBadParams {
		t.Fatalf("stale approval frames = %+v", frames)
	}
}

func TestHandleFrameQuestionRespond(t *testing.T) {
	host := &extraWSHost{}
	t.Cleanup(host.closeSubs)
	w := newTestWSConn(t, host)

	w.handleFrame(frameWithData(t, sessionproto.AgentEventQuestionRespond, sessionproto.StringPtr("c1"), map[string]any{}))
	if frames := drainFrames(t, w); len(frames) != 1 || errorCode(t, frames[0]) != WSCodeBadParams {
		t.Fatalf("invalid question frames = %+v", frames)
	}

	w.handleFrame(frameWithData(t, sessionproto.AgentEventQuestionRespond, nil,
		sessionproto.QuestionRespondData{QuestionID: "q1", Answers: map[string][]string{"q": {"a"}}}))
	if frames := drainFrames(t, w); len(frames) != 1 || errorCode(t, frames[0]) != WSCodeBadParams {
		t.Fatalf("missing conv frames = %+v", frames)
	}

	w.handleFrame(frameWithData(t, sessionproto.AgentEventQuestionRespond, sessionproto.StringPtr("c1"),
		sessionproto.QuestionRespondData{QuestionID: "q1", Answers: map[string][]string{"q": {"a"}}}))
	if host.questionCalls != 1 || host.lastQuestion == nil || host.lastQuestion.QuestionID != "q1" {
		t.Fatalf("question calls = %d", host.questionCalls)
	}

	// Declined with no answers is still valid.
	w.handleFrame(frameWithData(t, sessionproto.AgentEventQuestionRespond, sessionproto.StringPtr("c1"),
		sessionproto.QuestionRespondData{QuestionID: "q2", Declined: true}))
	if host.questionCalls != 2 {
		t.Fatalf("declined question calls = %d", host.questionCalls)
	}

	host.questionErr = errors.New("question failed")
	w.handleFrame(frameWithData(t, sessionproto.AgentEventQuestionRespond, sessionproto.StringPtr("c1"),
		sessionproto.QuestionRespondData{QuestionID: "q3", Answers: map[string][]string{"q": {"a"}}}))
	if frames := drainFrames(t, w); len(frames) != 1 || errorCode(t, frames[0]) != 500 {
		t.Fatalf("question error frames = %+v", frames)
	}
}

func TestHandleFrameUnknown(t *testing.T) {
	host := &extraWSHost{}
	w := newTestWSConn(t, host)
	w.handleFrame(frameWithData(t, "unknown.event", sessionproto.StringPtr("c1"), map[string]any{}))
	frames := drainFrames(t, w)
	if len(frames) != 1 || errorCode(t, frames[0]) != WSCodeBadParams {
		t.Fatalf("unknown frames = %+v", frames)
	}
	var data sessionproto.ErrorData
	_ = json.Unmarshal(frames[0].Data, &data)
	if !strings.Contains(data.Message, "unknown.event") {
		t.Fatalf("message = %q", data.Message)
	}
}

func TestPushEnvelopeMarshalFailureAndClosed(t *testing.T) {
	w := &wsConn{
		host: &extraWSHost{},
		out:  make(chan []byte, 8),
		subs: make(map[string]func()),
		done: make(chan struct{}),
	}
	bad := sessionproto.AgentEnvelope{Type: sessionproto.AgentEventError, Data: json.RawMessage("{bad")}
	w.pushEnvelope(bad)
	if frames := drainFrames(t, w); len(frames) != 0 {
		t.Fatalf("marshal failure pushed = %+v", frames)
	}
}

func TestSubscribePaths(t *testing.T) {
	t.Run("empty conv", func(t *testing.T) {
		host := &extraWSHost{}
		w := newTestWSConn(t, host)
		w.subscribe("")
		if len(host.subs) != 0 {
			t.Fatal("empty conv must not subscribe")
		}
	})

	t.Run("duplicate", func(t *testing.T) {
		host := &extraWSHost{}
		t.Cleanup(host.closeSubs)
		w := newTestWSConn(t, host)
		w.subscribe("c1")
		w.subscribe("c1")
		host.mu.Lock()
		n := len(host.subs)
		host.mu.Unlock()
		if n != 1 {
			t.Fatalf("subscribes = %d, want 1", n)
		}
	})

	t.Run("host error", func(t *testing.T) {
		host := &extraWSHost{subErr: errors.New("no")}
		w := newTestWSConn(t, host)
		w.subscribe("c1")
		w.mu.Lock()
		_, exists := w.subs["c1"]
		w.mu.Unlock()
		if exists {
			t.Fatal("failed subscribe left an entry")
		}
	})

	t.Run("cancelled while subscribing", func(t *testing.T) {
		host := &extraWSHost{}
		t.Cleanup(host.closeSubs)
		w := newTestWSConn(t, host)
		host.subscribeFn = func() { w.close() }
		w.subscribe("c1")
		host.mu.Lock()
		cancels := host.cancels
		host.mu.Unlock()
		if cancels != 1 {
			t.Fatalf("cancels = %d, want 1 for a subscription that lost its want", cancels)
		}
	})

	t.Run("channel close drops subscription", func(t *testing.T) {
		host := &extraWSHost{}
		w := newTestWSConn(t, host)
		w.subscribe("c1")
		host.closeSubs()
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			w.mu.Lock()
			_, exists := w.subs["c1"]
			w.mu.Unlock()
			if !exists {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatal("closed broker channel did not drop the subscription")
	})
}

func TestWriteAndWriteLoop(t *testing.T) {
	client, server := newWebSocketPair(t)
	w := &wsConn{
		conn:       server,
		host:       &extraWSHost{},
		userID:     "u1",
		out:        make(chan []byte, 8),
		subs:       make(map[string]func()),
		done:       make(chan struct{}),
		writerDone: make(chan struct{}),
	}
	go w.writeLoop()

	w.out <- []byte("one")
	w.out <- []byte("two")
	w.close()

	for _, want := range []string{"one", "two"} {
		_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
		_, raw, err := client.ReadMessage()
		if err != nil {
			t.Fatalf("read %q: %v", want, err)
		}
		if string(raw) != want {
			t.Fatalf("read = %q, want %q", raw, want)
		}
	}
	select {
	case <-w.writerDone:
	case <-time.After(2 * time.Second):
		t.Fatal("writeLoop did not stop after close")
	}

	// Writing on a closed socket reports failure and closes the conn.
	dead := &wsConn{
		conn:       server,
		userID:     "u",
		out:        make(chan []byte, 1),
		subs:       make(map[string]func()),
		done:       make(chan struct{}),
		writerDone: make(chan struct{}),
	}
	_ = server.Close()
	if dead.write([]byte("x")) {
		t.Fatal("write on a closed socket must fail")
	}
	select {
	case <-dead.done:
	default:
		t.Fatal("failed write must close the connection")
	}
}

func newWebSocketPair(t *testing.T) (*websocket.Conn, *websocket.Conn) {
	t.Helper()
	up := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	srvCh := make(chan *websocket.Conn, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		conn, err := up.Upgrade(rw, r, nil)
		if err != nil {
			return
		}
		srvCh <- conn
	}))
	t.Cleanup(srv.Close)
	client, httpResp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	if httpResp != nil {
		_ = httpResp.Body.Close()
	}
	t.Cleanup(func() { _ = client.Close() })
	select {
	case server := <-srvCh:
		t.Cleanup(func() { _ = server.Close() })
		return client, server
	case <-time.After(2 * time.Second):
		t.Fatal("server connection not established")
	}
	return nil, nil
}
