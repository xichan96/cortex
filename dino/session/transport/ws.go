// Package transport serves the session protocol frames over WebSocket
// connections. It owns connection lifecycle only; authentication, persistence
// and runtime behaviour stay with the host implementing WSHost.
package transport

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	sessionproto "github.com/xichan96/cortex/dino/session/proto"
	"github.com/xichan96/cortex/pkg/logger"
)

const (
	wsWriteWait      = 10 * time.Second
	wsPingInterval   = 30 * time.Second
	wsOutboundBuffer = 64
	wsGapLimit       = 200
	wsReadLimit      = 16 << 20
)

// WS error codes (protocol §8.1). Host business codes pass through unchanged.
const (
	WSCodeUnsupportedVersion = 1001
	WSCodeBadParams          = 400
)

// WSHost is the narrow host surface required by the generic WebSocket
// connection. Authentication, conversation persistence, runtime and approval
// policy stay in the host; this package only owns framing and connection
// lifecycle.
type WSHost interface {
	ConversationIDs(ctx context.Context, userID string) ([]string, error)
	Subscribe(ctx context.Context, userID, convID string) (<-chan sessionproto.AgentEnvelope, func(), error)
	SnapshotAll(ctx context.Context, userID string) []sessionproto.AgentEnvelope

	SendMessage(ctx context.Context, userID, convID string, req *sessionproto.MessageSendData) (*sessionproto.AckData, error)
	MarkRead(ctx context.Context, userID, convID string, seq int64) error
	CancelTurn(ctx context.Context, userID, convID string) error
	Regenerate(ctx context.Context, userID, convID, messageID string) error
	RecallMessage(ctx context.Context, userID, convID, messageID string) error
	RespondApproval(requestID string, approved bool) bool
	RespondQuestion(ctx context.Context, userID, convID string, req *sessionproto.QuestionRespondData) error
	ListMessagesPage(ctx context.Context, userID, convID string, sinceSeq, beforeSeq *int64, limit int) (*sessionproto.AgentMessagesPage, error)

	// ErrorFrame maps a host error to an error envelope (host owns business
	// error codes and user-facing text).
	ErrorFrame(convID *string, err error, ref *string) sessionproto.AgentEnvelope
}

// ServeWS runs one protocol WebSocket connection. The caller upgrades the HTTP
// request, authenticates the user and passes the resolved userID/version. It
// returns when the client disconnects or the version is unsupported.
func ServeWS(conn *websocket.Conn, host WSHost, userID, version string) {
	if conn == nil || host == nil {
		return
	}
	conn.SetReadLimit(wsReadLimit)
	w := &wsConn{
		conn: conn, host: host, userID: userID,
		out:        make(chan []byte, wsOutboundBuffer),
		subs:       make(map[string]func()),
		done:       make(chan struct{}),
		writerDone: make(chan struct{}),
	}
	go w.writeLoop()
	defer func() {
		w.close()
		timer := time.NewTimer(2 * time.Second)
		defer timer.Stop()
		select {
		case <-w.writerDone:
		case <-timer.C:
		}
		_ = conn.Close()
	}()

	if version != "1" {
		w.pushEnvelope(sessionproto.ErrorEnvelope(nil, WSCodeUnsupportedVersion, "不支持的协议版本", nil))
		return
	}

	// Subscribe before the snapshot: a message created between the two calls
	// must be either in the snapshot or delivered by the subscription.
	convs, err := host.ConversationIDs(context.Background(), userID)
	if err != nil {
		w.pushEnvelope(host.ErrorFrame(nil, err, nil))
		return
	}
	for _, convID := range convs {
		w.subscribe(convID)
	}
	for _, env := range host.SnapshotAll(context.Background(), userID) {
		w.pushEnvelope(env)
	}

	for {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			return
		}
		w.handleFrame(raw)
		select {
		case <-w.done:
			return
		default:
		}
	}
}

type wsConn struct {
	conn   *websocket.Conn
	host   WSHost
	userID string
	out    chan []byte

	mu         sync.Mutex
	subs       map[string]func()
	done       chan struct{}
	once       sync.Once
	writerDone chan struct{}
}

func (w *wsConn) close() {
	w.once.Do(func() {
		close(w.done)
		w.mu.Lock()
		for convID, cancel := range w.subs {
			if cancel != nil {
				cancel()
			}
			delete(w.subs, convID)
		}
		w.mu.Unlock()
	})
}

func (w *wsConn) writeLoop() {
	defer func() {
		_ = w.conn.Close()
		close(w.writerDone)
	}()
	ticker := time.NewTicker(wsPingInterval)
	defer ticker.Stop()
	for {
		select {
		case <-w.done:
			for {
				select {
				case msg := <-w.out:
					if !w.write(msg) {
						return
					}
				default:
					return
				}
			}
		case <-ticker.C:
			_ = w.conn.SetWriteDeadline(time.Now().Add(wsWriteWait))
			if err := w.conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(wsWriteWait)); err != nil {
				w.close()
				return
			}
		case msg := <-w.out:
			if !w.write(msg) {
				return
			}
		}
	}
}

func (w *wsConn) write(msg []byte) bool {
	_ = w.conn.SetWriteDeadline(time.Now().Add(wsWriteWait))
	if err := w.conn.WriteMessage(websocket.TextMessage, msg); err != nil {
		w.close()
		return false
	}
	return true
}

func (w *wsConn) pushEnvelope(env sessionproto.AgentEnvelope) {
	raw, err := json.Marshal(env)
	if err != nil {
		logger.Warn("transport ws: marshal failed", slog.String("type", env.Type), slog.Any("error", err))
		return
	}
	select {
	case <-w.done:
	case w.out <- raw:
	default:
		logger.Warn("transport ws: outbound buffer full", slog.String("user", w.userID))
	}
}

func (w *wsConn) subscribe(convID string) {
	if convID == "" {
		return
	}
	w.mu.Lock()
	if _, ok := w.subs[convID]; ok {
		w.mu.Unlock()
		return
	}
	w.subs[convID] = nil
	w.mu.Unlock()

	ch, cancel, err := w.host.Subscribe(context.Background(), w.userID, convID)
	if err != nil {
		logger.Warn("transport ws: subscribe failed", slog.String("conv_id", convID), slog.Any("error", err))
		w.mu.Lock()
		delete(w.subs, convID)
		w.mu.Unlock()
		return
	}

	w.mu.Lock()
	if _, stillWanted := w.subs[convID]; !stillWanted {
		w.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		return
	}
	w.subs[convID] = cancel
	w.mu.Unlock()

	go func() {
		for env := range ch {
			w.pushEnvelope(env)
		}
		// A closed broker means the session/runtime stopped, not that auth
		// expired. Drop only this subscription; the client re-discovers the
		// missing conversation through the next snapshot/gap.
		w.mu.Lock()
		delete(w.subs, convID)
		w.mu.Unlock()
	}()
}

func (w *wsConn) handleFrame(raw []byte) {
	var env sessionproto.AgentEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		w.pushEnvelope(sessionproto.ErrorEnvelope(nil, WSCodeBadParams, "帧不是合法的 JSON", nil))
		return
	}
	ctx := context.Background()

	switch env.Type {
	case sessionproto.AgentEventMessageSend:
		var data sessionproto.MessageSendData
		if err := json.Unmarshal(env.Data, &data); err != nil || data.ClientMsgID == "" || data.ConvID == "" || len(data.Parts) == 0 {
			w.pushEnvelope(sessionproto.ErrorEnvelope(env.ConvID, WSCodeBadParams, "message.send 参数不合法", nil))
			return
		}
		w.subscribe(data.ConvID)
		if _, err := w.host.SendMessage(ctx, w.userID, data.ConvID, &data); err != nil {
			ref := data.ClientMsgID
			w.pushEnvelope(w.host.ErrorFrame(&data.ConvID, err, &ref))
		}

	case sessionproto.AgentEventRead:
		var data sessionproto.ReadData
		if err := json.Unmarshal(env.Data, &data); err != nil || data.ConvID == "" {
			w.pushEnvelope(sessionproto.ErrorEnvelope(env.ConvID, WSCodeBadParams, "read 参数不合法", nil))
			return
		}
		w.subscribe(data.ConvID)
		if err := w.host.MarkRead(ctx, w.userID, data.ConvID, data.Seq); err != nil {
			w.pushEnvelope(w.host.ErrorFrame(&data.ConvID, err, nil))
		}

	case sessionproto.AgentEventSyncGap:
		var data sessionproto.SyncGapData
		if err := json.Unmarshal(env.Data, &data); err != nil || data.ConvID == "" {
			w.pushEnvelope(sessionproto.ErrorEnvelope(env.ConvID, WSCodeBadParams, "sync.gap 参数不合法", nil))
			return
		}
		w.subscribe(data.ConvID)
		w.serveGap(ctx, data)

	case sessionproto.AgentEventMessageCancel:
		convID, _, ok := w.refTarget(env)
		if !ok {
			return
		}
		if err := w.host.CancelTurn(ctx, w.userID, convID); err != nil {
			w.pushEnvelope(w.host.ErrorFrame(&convID, err, nil))
		}

	case sessionproto.AgentEventMessageRegenerate:
		convID, data, ok := w.refTarget(env)
		if !ok {
			return
		}
		if err := w.host.Regenerate(ctx, w.userID, convID, data.MessageID); err != nil {
			w.pushEnvelope(w.host.ErrorFrame(&convID, err, nil))
		}

	case sessionproto.AgentEventApprovalRespond:
		var data sessionproto.ApprovalRespondData
		if err := json.Unmarshal(env.Data, &data); err != nil || data.ApprovalID == "" {
			w.pushEnvelope(sessionproto.ErrorEnvelope(env.ConvID, WSCodeBadParams, "缺少 approval_id", nil))
			return
		}
		approved := data.Decision == sessionproto.AgentApprovalDecisionAllow
		if !w.host.RespondApproval(data.ApprovalID, approved) {
			w.pushEnvelope(sessionproto.ErrorEnvelope(env.ConvID, WSCodeBadParams, "该审批请求已失效", nil))
		}

	case sessionproto.AgentEventQuestionRespond:
		var data sessionproto.QuestionRespondData
		if err := json.Unmarshal(env.Data, &data); err != nil || data.QuestionID == "" ||
			(len(data.Answers) == 0 && !data.Declined) {
			w.pushEnvelope(sessionproto.ErrorEnvelope(env.ConvID, WSCodeBadParams, "question.respond 参数不合法", nil))
			return
		}
		if env.ConvID == nil || *env.ConvID == "" {
			w.pushEnvelope(sessionproto.ErrorEnvelope(nil, WSCodeBadParams, "缺少 conv_id", nil))
			return
		}
		w.subscribe(*env.ConvID)
		if err := w.host.RespondQuestion(ctx, w.userID, *env.ConvID, &data); err != nil {
			ref := data.QuestionID
			w.pushEnvelope(w.host.ErrorFrame(env.ConvID, err, &ref))
		}

	case sessionproto.AgentEventMessageRecall:
		convID, data, ok := w.refTarget(env)
		if !ok {
			return
		}
		if err := w.host.RecallMessage(ctx, w.userID, convID, data.MessageID); err != nil {
			w.pushEnvelope(w.host.ErrorFrame(&convID, err, nil))
		}

	default:
		w.pushEnvelope(sessionproto.ErrorEnvelope(env.ConvID, WSCodeBadParams, fmt.Sprintf("不支持的事件：%s", env.Type), nil))
	}
}

func (w *wsConn) refTarget(env sessionproto.AgentEnvelope) (string, sessionproto.MessageRefData, bool) {
	var data sessionproto.MessageRefData
	if err := json.Unmarshal(env.Data, &data); err != nil || data.MessageID == "" {
		w.pushEnvelope(sessionproto.ErrorEnvelope(env.ConvID, WSCodeBadParams, "缺少 message_id", nil))
		return "", data, false
	}
	if env.ConvID == nil || *env.ConvID == "" {
		w.pushEnvelope(sessionproto.ErrorEnvelope(nil, WSCodeBadParams, "缺少 conv_id", nil))
		return "", data, false
	}
	return *env.ConvID, data, true
}

func (w *wsConn) serveGap(ctx context.Context, data sessionproto.SyncGapData) {
	limit := int(data.Limit)
	if limit <= 0 {
		limit = wsGapLimit
	}
	page, err := w.host.ListMessagesPage(ctx, w.userID, data.ConvID, &data.SinceSeq, nil, limit)
	if err != nil {
		w.pushEnvelope(w.host.ErrorFrame(&data.ConvID, err, nil))
		w.pushEnvelope(sessionproto.Transient(sessionproto.AgentEventSyncGapDone, data.ConvID, sessionproto.SyncGapDoneData{
			ConvID: data.ConvID, NextSeq: data.SinceSeq + 1, HasMore: false,
		}))
		return
	}
	for _, msg := range page.Messages {
		seq := msg.Seq
		convID := msg.ConvID
		w.pushEnvelope(sessionproto.NewEnvelope(sessionproto.AgentEventMessageNew, &convID, &seq, sessionproto.MessageNewData{Message: msg}))
	}
	w.pushEnvelope(sessionproto.Transient(sessionproto.AgentEventSyncGapDone, data.ConvID, sessionproto.SyncGapDoneData{
		ConvID: data.ConvID, NextSeq: page.NextSeq, HasMore: page.HasMore,
	}))
}
