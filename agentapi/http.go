package agentapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/websocket"

	"github.com/xichan96/cortex/dino/session/proto"
	"github.com/xichan96/cortex/dino/session/transport"
)

// Handler is the reusable HTTP surface. It is safe to mount under a host's
// router (for Gin: gin.WrapH(http.StripPrefix(prefix, api))).
type Handler struct {
	opts    Options
	mux     *http.ServeMux
	prefix  string
	now     func() time.Time
	manager *Manager
}

// New validates Options and builds the HTTP handler.
func New(opts Options) (*Handler, error) {
	if opts.Store == nil {
		return nil, fmt.Errorf("sessionapi: Store is required")
	}
	if opts.WSHost == nil && opts.Runtime != nil {
		mgr, err := NewManager(opts)
		if err != nil {
			return nil, err
		}
		opts.WSHost = mgr
	}
	h := &Handler{
		opts:   opts,
		mux:    http.NewServeMux(),
		prefix: strings.TrimRight(opts.BasePath, "/"),
		now:    time.Now,
	}
	if mgr, ok := opts.WSHost.(*Manager); ok {
		h.manager = mgr
	}
	h.routes()
	return h, nil
}

// Debug exposes the manager counters to a host's diagnostics endpoint.
func (h *Handler) Debug() map[string]any {
	if h == nil || h.manager == nil {
		return nil
	}
	return h.manager.Debug()
}

// Close releases live runtimes created by the built-in Manager.
func (h *Handler) Close(ctx context.Context) {
	if h != nil && h.manager != nil {
		h.manager.Close(ctx)
	}
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mux.ServeHTTP(w, r)
}

// Handles reports whether this request is owned by sessionapi. Hosts use it to
// intercept matching paths before falling through to product routes.
func (h *Handler) Handles(r *http.Request) bool {
	if h == nil || r == nil {
		return false
	}
	_, pattern := h.mux.Handler(r)
	return pattern != ""
}

func (h *Handler) p(path string) string { return h.prefix + path }

func (h *Handler) routes() {
	h.mux.HandleFunc("GET "+h.p("/conversations"), h.handleList)
	h.mux.HandleFunc("POST "+h.p("/conversations"), h.handleCreate)
	h.mux.HandleFunc("GET "+h.p("/conversations/{id}"), h.handleGet)
	h.mux.HandleFunc("PUT "+h.p("/conversations/{id}"), h.handleUpdate)
	h.mux.HandleFunc("DELETE "+h.p("/conversations/{id}"), h.handleDelete)
	h.mux.HandleFunc("GET "+h.p("/conversations/{id}/messages"), h.handleMessages)
	h.mux.HandleFunc("POST "+h.p("/conversations/{id}/read"), h.handleRead)
	h.mux.HandleFunc("POST "+h.p("/conversations/{id}/stop"), h.handleStop)
	h.mux.HandleFunc("POST "+h.p("/conversations/{id}/questions/{question_id}/answer"), h.handleAnswerQuestion)
	h.mux.HandleFunc("GET "+h.p("/ws"), h.handleWS)
}

// NewHandler is a convenience for hosts that only need the CRUD/message layer.
// It is identical to New.
func NewHandler(opts Options) (http.Handler, error) { return New(opts) }

func (h *Handler) userID(r *http.Request) (string, error) {
	if h.opts.Authorize != nil {
		return h.opts.Authorize.Authorize(r.Context(), r)
	}
	if id := UserIDFromContext(r.Context()); id != "" {
		return id, nil
	}
	return "", ErrUnauthorized
}

func (h *Handler) handleList(w http.ResponseWriter, r *http.Request) {
	user, err := h.userID(r)
	if err != nil {
		h.fail(w, err)
		return
	}
	items, err := h.opts.Store.ListConversations(r.Context(), user)
	if err != nil {
		h.fail(w, err)
		return
	}
	if items == nil {
		items = []*Conversation{}
	}
	h.ok(w, items)
}

func (h *Handler) handleCreate(w http.ResponseWriter, r *http.Request) {
	user, err := h.userID(r)
	if err != nil {
		h.fail(w, err)
		return
	}
	var req CreateConversation
	if err := decodeJSON(r, &req); err != nil {
		h.fail(w, fmt.Errorf("%w: %v", ErrInvalid, err))
		return
	}
	conv, err := h.opts.Store.CreateConversation(r.Context(), user, req)
	if err != nil {
		h.fail(w, err)
		return
	}
	h.ok(w, conv)
}

func (h *Handler) handleGet(w http.ResponseWriter, r *http.Request) {
	user, err := h.userID(r)
	if err != nil {
		h.fail(w, err)
		return
	}
	conv, err := h.opts.Store.GetConversation(r.Context(), user, r.PathValue("id"))
	if err != nil {
		h.fail(w, err)
		return
	}
	h.ok(w, conv)
}

func (h *Handler) handleUpdate(w http.ResponseWriter, r *http.Request) {
	user, err := h.userID(r)
	if err != nil {
		h.fail(w, err)
		return
	}
	var patch UpdateConversation
	if err := decodeJSON(r, &patch); err != nil {
		h.fail(w, fmt.Errorf("%w: %v", ErrInvalid, err))
		return
	}
	conv, err := h.opts.Store.UpdateConversation(r.Context(), user, r.PathValue("id"), patch)
	if err != nil {
		h.fail(w, err)
		return
	}
	h.ok(w, conv)
}

func (h *Handler) handleDelete(w http.ResponseWriter, r *http.Request) {
	user, err := h.userID(r)
	if err != nil {
		h.fail(w, err)
		return
	}
	if err := h.opts.Store.DeleteConversation(r.Context(), user, r.PathValue("id")); err != nil {
		h.fail(w, err)
		return
	}
	h.ok(w, map[string]any{"deleted": true})
}

func (h *Handler) handleMessages(w http.ResponseWriter, r *http.Request) {
	user, err := h.userID(r)
	if err != nil {
		h.fail(w, err)
		return
	}
	convID := r.PathValue("id")
	if _, err := h.opts.Store.GetConversation(r.Context(), user, convID); err != nil {
		h.fail(w, err)
		return
	}
	since, err := querySeq(r, "since_seq")
	if err != nil {
		h.fail(w, err)
		return
	}
	before, err := querySeq(r, "before_seq")
	if err != nil {
		h.fail(w, err)
		return
	}
	limit := 200
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			h.fail(w, fmt.Errorf("%w: limit", ErrInvalid))
			return
		}
		limit = n
	}
	rows, hasMore, err := h.opts.Store.GetPage(r.Context(), convID, since, before, limit)
	if err != nil {
		h.fail(w, err)
		return
	}
	if rows == nil {
		rows = []*sessionproto.Message{}
	}
	next := int64(1)
	if len(rows) > 0 {
		next = rows[len(rows)-1].Seq + 1
	} else if since != nil {
		next = *since + 1
	}
	h.ok(w, MessagePage{Messages: rows, HasMore: hasMore, NextSeq: next})
}

func (h *Handler) handleRead(w http.ResponseWriter, r *http.Request) {
	user, err := h.userID(r)
	if err != nil {
		h.fail(w, err)
		return
	}
	var req struct {
		Seq int64 `json:"seq"`
	}
	if err := decodeJSON(r, &req); err != nil || req.Seq < 0 {
		h.fail(w, fmt.Errorf("%w: seq", ErrInvalid))
		return
	}
	if err := h.opts.Store.MarkRead(r.Context(), user, r.PathValue("id"), req.Seq); err != nil {
		h.fail(w, err)
		return
	}
	h.ok(w, map[string]any{"seq": req.Seq})
}

func querySeq(r *http.Request, key string) (*int64, error) {
	raw := strings.TrimSpace(r.URL.Query().Get(key))
	if raw == "" {
		return nil, nil
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 0 {
		return nil, fmt.Errorf("%w: %s", ErrInvalid, key)
	}
	return &n, nil
}

func decodeJSON(r *http.Request, out any) error {
	defer r.Body.Close()
	dec := json.NewDecoder(io.LimitReader(r.Body, 8<<20))
	dec.DisallowUnknownFields()
	return dec.Decode(out)
}

type envelope struct {
	Code int    `json:"code"`
	Msg  string `json:"msg"`
	Data any    `json:"data,omitempty"`
}

func (h *Handler) ok(w http.ResponseWriter, data any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(envelope{Code: 0, Msg: "ok", Data: data})
}

func (h *Handler) fail(w http.ResponseWriter, err error) {
	status, code, msg := http.StatusInternalServerError, 500, "服务端内部错误"
	switch {
	case errors.Is(err, ErrUnauthorized):
		status, code, msg = http.StatusUnauthorized, 401, "未登录"
	case errors.Is(err, ErrForbidden):
		status, code, msg = http.StatusForbidden, 403, "无权访问"
	case errors.Is(err, ErrNotFound):
		status, code, msg = http.StatusNotFound, 404, "资源不存在"
	case errors.Is(err, ErrInvalid):
		status, code, msg = http.StatusBadRequest, 400, "参数不合法"
	case errors.Is(err, ErrConflict):
		status, code, msg = http.StatusConflict, 409, "冲突"
	case errors.Is(err, ErrNotImplemented):
		status, code, msg = http.StatusNotImplemented, 501, "未实现"
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(envelope{Code: code, Msg: msg})
}

var defaultWSUpgrader = websocket.Upgrader{
	ReadBufferSize:  4096,
	WriteBufferSize: 4096,
	Subprotocols:    []string{"dojo-agent"},
	CheckOrigin:     sameOrigin,
}

func sameOrigin(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

func (h *Handler) handleWS(w http.ResponseWriter, r *http.Request) {
	if h.opts.WSHost == nil {
		h.fail(w, ErrNotImplemented)
		return
	}
	user, err := h.userID(r)
	if err != nil {
		h.fail(w, err)
		return
	}
	upgrader := defaultWSUpgrader
	if h.opts.WSUpgrader != nil {
		upgrader = *h.opts.WSUpgrader
	}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	transport.ServeWS(conn, h.opts.WSHost, user, r.URL.Query().Get("v"))
}

// handleStop cancels the conversation's current turn. It is the HTTP fallback
// for clients that do not keep a WS connection; the WS message.cancel path is
// the primary one.
func (h *Handler) handleStop(w http.ResponseWriter, r *http.Request) {
	user, err := h.userID(r)
	if err != nil {
		h.fail(w, err)
		return
	}
	if h.opts.WSHost == nil {
		h.fail(w, ErrNotImplemented)
		return
	}
	if err := h.opts.WSHost.CancelTurn(r.Context(), user, r.PathValue("id")); err != nil {
		h.fail(w, err)
		return
	}
	h.ok(w, map[string]any{"stopped": true})
}

// handleAnswerQuestion is the HTTP fallback for question.respond. The path
// carries the question id; the body may repeat it (WS shape).
func (h *Handler) handleAnswerQuestion(w http.ResponseWriter, r *http.Request) {
	user, err := h.userID(r)
	if err != nil {
		h.fail(w, err)
		return
	}
	if h.opts.WSHost == nil {
		h.fail(w, ErrNotImplemented)
		return
	}
	var req sessionproto.QuestionRespondData
	if err := decodeJSON(r, &req); err != nil {
		h.fail(w, fmt.Errorf("%w: %v", ErrInvalid, err))
		return
	}
	if req.QuestionID == "" {
		req.QuestionID = r.PathValue("question_id")
	}
	if req.QuestionID == "" {
		h.fail(w, fmt.Errorf("%w: question_id", ErrInvalid))
		return
	}
	if err := h.opts.WSHost.RespondQuestion(r.Context(), user, r.PathValue("id"), &req); err != nil {
		h.fail(w, err)
		return
	}
	h.ok(w, map[string]any{"answered": true})
}
