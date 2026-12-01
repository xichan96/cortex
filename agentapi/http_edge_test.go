package agentapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/xichan96/cortex/session/proto"
)

type httpErrStore struct {
	*fakeStore
	listErr   error
	createErr error
	getErr    error
	updateErr error
	deleteErr error
	pageErr   error
	markErr   error
}

func (s *httpErrStore) ListConversations(context.Context, string) ([]*Conversation, error) {
	if s.listErr != nil {
		return nil, s.listErr
	}
	return s.fakeStore.ListConversations(context.Background(), "")
}
func (s *httpErrStore) CreateConversation(ctx context.Context, owner string, req CreateConversation) (*Conversation, error) {
	if s.createErr != nil {
		return nil, s.createErr
	}
	return s.fakeStore.CreateConversation(ctx, owner, req)
}
func (s *httpErrStore) GetConversation(ctx context.Context, user, id string) (*Conversation, error) {
	if s.getErr != nil {
		return nil, s.getErr
	}
	return s.fakeStore.GetConversation(ctx, user, id)
}
func (s *httpErrStore) UpdateConversation(ctx context.Context, user, id string, p UpdateConversation) (*Conversation, error) {
	if s.updateErr != nil {
		return nil, s.updateErr
	}
	return s.fakeStore.UpdateConversation(ctx, user, id, p)
}
func (s *httpErrStore) DeleteConversation(ctx context.Context, user, id string) error {
	if s.deleteErr != nil {
		return s.deleteErr
	}
	return s.fakeStore.DeleteConversation(ctx, user, id)
}
func (s *httpErrStore) GetPage(ctx context.Context, conv string, since, before *int64, limit int) ([]*sessionproto.Message, bool, error) {
	if s.pageErr != nil {
		return nil, false, s.pageErr
	}
	return s.fakeStore.GetPage(ctx, conv, since, before, limit)
}
func (s *httpErrStore) MarkRead(ctx context.Context, user, conv string, seq int64) error {
	if s.markErr != nil {
		return s.markErr
	}
	return s.fakeStore.MarkRead(ctx, user, conv, seq)
}

func authedHandler(t *testing.T, opts Options) *Handler {
	t.Helper()
	if opts.Authorize == nil {
		opts.Authorize = AuthorizerFunc(func(context.Context, *http.Request) (string, error) { return "u1", nil })
	}
	h, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return h
}

func serve(h *Handler, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func decodeEnvelope(t *testing.T, rec *httptest.ResponseRecorder) envelope {
	t.Helper()
	var env envelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode envelope: %v (%s)", err, rec.Body.String())
	}
	return env
}

func TestHandlerConstructionAndIntrospection(t *testing.T) {
	if _, err := New(Options{}); err == nil {
		t.Fatal("missing Store accepted")
	}
	plain := authedHandler(t, Options{Store: newFakeStore()})
	if plain.manager != nil || plain.Debug() != nil {
		t.Fatal("no runtime should mean no manager")
	}

	var nilHandler *Handler
	if nilHandler.Debug() != nil {
		t.Fatal("nil handler Debug")
	}
	nilHandler.Close(context.Background())
	if nilHandler.Handles(nil) {
		t.Fatal("nil handler must not handle")
	}
	if plain.Handles(nil) {
		t.Fatal("nil request must not be handled")
	}

	req := httptest.NewRequest(http.MethodGet, "/conversations", nil)
	if !plain.Handles(req) {
		t.Fatal("conversations route not owned")
	}
	if plain.Handles(httptest.NewRequest(http.MethodPost, "/nope", nil)) {
		t.Fatal("unknown route claimed")
	}

	wrapped, err := NewHandler(Options{Store: newFakeStore()})
	if err != nil || wrapped == nil {
		t.Fatalf("NewHandler = %v, %v", wrapped, err)
	}

	mgrHandler := authedHandler(t, Options{Store: newRuntimeStore(), Runtime: rtFactory{rt: newBareRuntime()}})
	if mgrHandler.manager == nil || mgrHandler.Debug() == nil {
		t.Fatal("runtime should build a manager")
	}
	mgrHandler.Close(context.Background())
}

func TestHandlerUnauthorizedAndStoreErrors(t *testing.T) {
	unauth := authedHandler(t, Options{
		Store: newFakeStore(),
		Authorize: AuthorizerFunc(func(context.Context, *http.Request) (string, error) {
			return "", ErrUnauthorized
		}),
	})
	rec := serve(unauth, http.MethodGet, "/conversations", "")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d", rec.Code)
	}
	if env := decodeEnvelope(t, rec); env.Code != 401 {
		t.Fatalf("envelope = %+v", env)
	}

	// No authorizer and no context user is unauthorized too.
	h, err := New(Options{Store: newFakeStore()})
	if err != nil {
		t.Fatal(err)
	}
	rec = serve(h, http.MethodGet, "/conversations", "")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("missing user status = %d", rec.Code)
	}

	// An authorizer may legitimately resolve an empty id; the store decides.
	h = authedHandler(t, Options{Store: newFakeStore(), Authorize: AuthorizerFunc(func(context.Context, *http.Request) (string, error) {
		return "", nil
	})})
	rec = serve(h, http.MethodGet, "/conversations", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("empty user status = %d", rec.Code)
	}

	base := newFakeStore()
	created, _ := base.CreateConversation(context.Background(), "u1", CreateConversation{Title: "t"})
	store := &httpErrStore{fakeStore: base,
		listErr: ErrConflict, createErr: ErrForbidden,
		updateErr: ErrConflict, deleteErr: ErrForbidden,
		markErr: ErrConflict,
	}
	h = authedHandler(t, Options{Store: store})
	cases := []struct {
		method, path, body string
		status             int
	}{
		{http.MethodGet, "/conversations", "", http.StatusConflict},
		{http.MethodPost, "/conversations", `{}`, http.StatusForbidden},
		{http.MethodPut, "/conversations/" + created.ID, `{}`, http.StatusConflict},
		{http.MethodDelete, "/conversations/" + created.ID, "", http.StatusForbidden},
		{http.MethodPost, "/conversations/" + created.ID + "/read", `{"seq":1}`, http.StatusConflict},
	}
	for _, tc := range cases {
		rec := serve(h, tc.method, tc.path, tc.body)
		if rec.Code != tc.status {
			t.Errorf("%s %s status = %d, want %d (%s)", tc.method, tc.path, rec.Code, tc.status, rec.Body.String())
		}
	}

	// A generic store failure maps to 500.
	store.listErr = errors.New("boom")
	if rec := serve(h, http.MethodGet, "/conversations", ""); rec.Code != http.StatusInternalServerError {
		t.Fatalf("generic error status = %d", rec.Code)
	}
}

func TestHandlerValidationErrors(t *testing.T) {
	store := newFakeStore()
	h := authedHandler(t, Options{Store: store})
	conv, err := store.CreateConversation(context.Background(), "u1", CreateConversation{Title: "t"})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct{ method, path, body string }{
		{http.MethodPost, "/conversations", `{bad`},
		{http.MethodPost, "/conversations", `{"unknown":1}`},
		{http.MethodPut, "/conversations/" + conv.ID, `{bad`},
		{http.MethodGet, "/conversations/" + conv.ID + "/messages?since_seq=abc", ""},
		{http.MethodGet, "/conversations/" + conv.ID + "/messages?before_seq=-2", ""},
		{http.MethodGet, "/conversations/" + conv.ID + "/messages?limit=0", ""},
		{http.MethodGet, "/conversations/" + conv.ID + "/messages?limit=abc", ""},
		{http.MethodPost, "/conversations/" + conv.ID + "/read", `{bad`},
		{http.MethodPost, "/conversations/" + conv.ID + "/read", `{"seq":-1}`},
	}
	for _, tc := range cases {
		rec := serve(h, tc.method, tc.path, tc.body)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s %s status = %d, want 400 (%s)", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
}

func TestHandlerMessagesPageEdges(t *testing.T) {
	store := newFakeStore()
	h := authedHandler(t, Options{Store: store})
	conv, _ := store.CreateConversation(context.Background(), "u1", CreateConversation{Title: "t"})

	// Empty page with since_seq continues from since+1.
	rec := serve(h, http.MethodGet, "/conversations/"+conv.ID+"/messages?since_seq=4", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (%s)", rec.Code, rec.Body.String())
	}
	env := decodeEnvelope(t, rec)
	var page MessagePage
	raw, _ := json.Marshal(env.Data)
	if err := json.Unmarshal(raw, &page); err != nil {
		t.Fatal(err)
	}
	if page.NextSeq != 5 || page.Messages == nil {
		t.Fatalf("page = %+v", page)
	}

	// Rows produce next = last.Seq+1 and a nil result is normalized.
	store.msgs[conv.ID] = []*sessionproto.Message{{ID: "m1", Seq: 3}}
	rec = serve(h, http.MethodGet, "/conversations/"+conv.ID+"/messages?limit=1", "")
	env = decodeEnvelope(t, rec)
	raw, _ = json.Marshal(env.Data)
	if err := json.Unmarshal(raw, &page); err != nil {
		t.Fatal(err)
	}
	if page.NextSeq != 4 || len(page.Messages) != 1 {
		t.Fatalf("page = %+v", page)
	}

	// Store failures.
	failing := authedHandler(t, Options{Store: &httpErrStore{fakeStore: store, getErr: ErrNotFound, pageErr: ErrConflict}})
	if rec := serve(failing, http.MethodGet, "/conversations/"+conv.ID+"/messages", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("conversation lookup status = %d", rec.Code)
	}
	failing.opts.Store.(*httpErrStore).getErr = nil
	if rec := serve(failing, http.MethodGet, "/conversations/"+conv.ID+"/messages", ""); rec.Code != http.StatusConflict {
		t.Fatalf("page status = %d", rec.Code)
	}

	// A list returning nil is normalized to an empty array.
	empty := authedHandler(t, Options{Store: &httpErrStore{fakeStore: store}})
	if rec := serve(empty, http.MethodGet, "/conversations", ""); rec.Code != http.StatusOK {
		t.Fatalf("list status = %d", rec.Code)
	}
}

func TestHandlerFailMappings(t *testing.T) {
	h := authedHandler(t, Options{Store: newFakeStore()})
	cases := []struct {
		err    error
		status int
		code   int
		msg    string
	}{
		{ErrUnauthorized, http.StatusUnauthorized, 401, "未登录"},
		{ErrForbidden, http.StatusForbidden, 403, "无权访问"},
		{ErrNotFound, http.StatusNotFound, 404, "资源不存在"},
		{ErrInvalid, http.StatusBadRequest, 400, "参数不合法"},
		{ErrConflict, http.StatusConflict, 409, "冲突"},
		{ErrNotImplemented, http.StatusNotImplemented, 501, "未实现"},
		{errors.New("boom"), http.StatusInternalServerError, 500, "服务端内部错误"},
	}
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		h.fail(rec, tc.err)
		if rec.Code != tc.status {
			t.Errorf("%v status = %d, want %d", tc.err, rec.Code, tc.status)
		}
		env := decodeEnvelope(t, rec)
		if env.Code != tc.code || env.Msg != tc.msg {
			t.Errorf("%v envelope = %+v", tc.err, env)
		}
	}
}

func TestSameOrigin(t *testing.T) {
	cases := []struct {
		name   string
		origin string
		host   string
		want   bool
	}{
		{"absent", "", "example.com", true},
		{"same", "https://example.com", "example.com", true},
		{"case-insensitive", "https://EXAMPLE.com", "example.com", true},
		{"different", "https://evil.com", "example.com", false},
		{"invalid", "://bad", "example.com", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/ws", nil)
			req.Host = tc.host
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			if got := sameOrigin(req); got != tc.want {
				t.Fatalf("sameOrigin = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestHandlerStopFallback(t *testing.T) {
	if rec := serve(authedHandler(t, Options{Store: newFakeStore()}), http.MethodPost, "/conversations/c1/stop", ""); rec.Code != http.StatusNotImplemented {
		t.Fatalf("no host status = %d", rec.Code)
	}

	noAuth := authedHandler(t, Options{Store: newRuntimeStore(), Runtime: rtFactory{rt: newBareRuntime()},
		Authorize: AuthorizerFunc(func(context.Context, *http.Request) (string, error) { return "nobody", nil })})
	if rec := serve(noAuth, http.MethodPost, "/conversations/c1/stop", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown conversation status = %d", rec.Code)
	}
	noAuth.Close(context.Background())

	h := authedHandler(t, Options{Store: newRuntimeStore(), Runtime: rtFactory{rt: newBareRuntime()}})
	rec := serve(h, http.MethodPost, "/conversations/c1/stop", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("stop status = %d (%s)", rec.Code, rec.Body.String())
	}
	h.Close(context.Background())
}

func TestHandlerAnswerQuestionFallback(t *testing.T) {
	if rec := serve(authedHandler(t, Options{Store: newFakeStore()}), http.MethodPost, "/conversations/c1/questions/q1/answer", `{}`); rec.Code != http.StatusNotImplemented {
		t.Fatalf("no host status = %d", rec.Code)
	}

	store := newRuntimeStore()
	rt := &respondRuntime{bareRuntime: newBareRuntime()}
	h := authedHandler(t, Options{Store: store, Runtime: rtFactory{rt: rt}})
	mgr := h.manager
	if _, err := mgr.SendMessage(context.Background(), "u1", "c1", &sessionproto.MessageSendData{
		Parts: textParts("hi"),
	}); err != nil {
		t.Fatal(err)
	}

	// Explicit question id in the body.
	rec := serve(h, http.MethodPost, "/conversations/c1/questions/q1/answer", `{"question_id":"q9"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("answer status = %d (%s)", rec.Code, rec.Body.String())
	}
	if rt.questionReq == nil || rt.questionReq.QuestionID != "q9" {
		t.Fatalf("question = %+v", rt.questionReq)
	}

	// Missing id from both body and path.
	req := httptest.NewRequest(http.MethodPost, "/conversations/c1/questions//answer", strings.NewReader(`{}`))
	req = req.WithContext(WithUserID(req.Context(), "u1"))
	w := httptest.NewRecorder()
	h.handleAnswerQuestion(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("missing id status = %d", w.Code)
	}

	// Invalid JSON.
	if rec := serve(h, http.MethodPost, "/conversations/c1/questions/q1/answer", `{bad`); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid json status = %d", rec.Code)
	}

	h.Close(context.Background())

	h2 := authedHandler(t, Options{Store: store, Runtime: rtFactory{rt: newBareRuntime()}})
	if rec := serve(h2, http.MethodPost, "/conversations/c1/questions/q1/answer", `{}`); rec.Code != http.StatusNotFound {
		t.Fatalf("no live status = %d", rec.Code)
	}
	h2.Close(context.Background())

	// Live runtime without question support → 501.
	h3 := authedHandler(t, Options{Store: store, Runtime: rtFactory{rt: newBareRuntime()}})
	if _, err := h3.manager.SendMessage(context.Background(), "u1", "c1", &sessionproto.MessageSendData{Parts: textParts("hi")}); err != nil {
		t.Fatal(err)
	}
	if rec := serve(h3, http.MethodPost, "/conversations/c1/questions/q1/answer", `{}`); rec.Code != http.StatusNotImplemented {
		t.Fatalf("not implemented status = %d", rec.Code)
	}
	h3.Close(context.Background())
}

func TestHandlerWebSocket(t *testing.T) {
	if rec := serve(authedHandler(t, Options{Store: newFakeStore()}), http.MethodGet, "/ws?v=1", ""); rec.Code != http.StatusNotImplemented {
		t.Fatalf("no host status = %d", rec.Code)
	}
	unauth := authedHandler(t, Options{Store: newRuntimeStore(), Runtime: rtFactory{rt: newBareRuntime()},
		Authorize: AuthorizerFunc(func(context.Context, *http.Request) (string, error) { return "", ErrUnauthorized })})
	if rec := serve(unauth, http.MethodGet, "/ws?v=1", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth status = %d", rec.Code)
	}
	unauth.Close(context.Background())

	h := authedHandler(t, Options{Store: newRuntimeStore(), Runtime: rtFactory{rt: newBareRuntime()}})
	srv := httptest.NewServer(h)
	t.Cleanup(func() { srv.Close(); h.Close(context.Background()) })
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws?v=1"
	conn, httpResp, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	if httpResp != nil {
		_ = httpResp.Body.Close()
	}
	_ = conn.Close()

	badURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws?v=2"
	conn, badResp, err := websocket.DefaultDialer.Dial(badURL, nil)
	if err != nil {
		t.Fatalf("dial bad version: %v", err)
	}
	if badResp != nil {
		_ = badResp.Body.Close()
	}
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, payload, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("read version error: %v", err)
	}
	var env sessionproto.AgentEnvelope
	if err := json.Unmarshal(payload, &env); err != nil {
		t.Fatal(err)
	}
	var data sessionproto.ErrorData
	if err := json.Unmarshal(env.Data, &data); err != nil {
		t.Fatal(err)
	}
	if data.Code != 1001 {
		t.Fatalf("version error code = %d", data.Code)
	}
	_ = conn.Close()

	// A mismatched Origin is rejected by the default upgrader.
	header := http.Header{"Origin": []string{"https://evil.example"}}
	if conn, crossResp, err := websocket.DefaultDialer.Dial(wsURL, header); err == nil {
		if crossResp != nil {
			_ = crossResp.Body.Close()
		}
		_ = conn.Close()
		t.Fatal("cross-origin upgrade accepted")
	}
}
