package sessionapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/sessionproto"
)

type fakeStore struct {
	convs map[string]*Conversation
	msgs  map[string][]*sessionproto.Message
	read  map[string]int64
}

func newFakeStore() *fakeStore {
	return &fakeStore{convs: map[string]*Conversation{}, msgs: map[string][]*sessionproto.Message{}, read: map[string]int64{}}
}

func (f *fakeStore) CreateConversation(_ context.Context, owner string, req CreateConversation) (*Conversation, error) {
	c := &Conversation{ID: "c" + string(rune('1'+len(f.convs))), UserID: owner, Title: req.Title, Model: req.Model, SystemPrompt: req.SystemPrompt, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	f.convs[c.ID] = c
	return c, nil
}
func (f *fakeStore) GetConversation(_ context.Context, user, id string) (*Conversation, error) {
	c, ok := f.convs[id]
	if !ok || c.UserID != user {
		return nil, ErrNotFound
	}
	c.LastSeq = int64(len(f.msgs[id]))
	c.LastReadSeq = f.read[id]
	return c, nil
}
func (f *fakeStore) ListConversations(_ context.Context, user string) ([]*Conversation, error) {
	out := []*Conversation{}
	for _, c := range f.convs {
		if c.UserID == user {
			out = append(out, c)
		}
	}
	return out, nil
}
func (f *fakeStore) UpdateConversation(_ context.Context, user, id string, p UpdateConversation) (*Conversation, error) {
	c, err := f.GetConversation(context.Background(), user, id)
	if err != nil {
		return nil, err
	}
	if p.Title != nil {
		c.Title = *p.Title
	}
	return c, nil
}
func (f *fakeStore) DeleteConversation(_ context.Context, user, id string) error {
	if _, err := f.GetConversation(context.Background(), user, id); err != nil {
		return err
	}
	delete(f.convs, id)
	return nil
}
func (f *fakeStore) Append(_ context.Context, conv string, m *sessionproto.Message) error {
	f.msgs[conv] = append(f.msgs[conv], m)
	return nil
}
func (f *fakeStore) GetByID(_ context.Context, conv, id string) (*sessionproto.Message, error) {
	for _, m := range f.msgs[conv] {
		if m.ID == id {
			return m, nil
		}
	}
	return nil, ErrNotFound
}
func (f *fakeStore) GetByClientMsgID(_ context.Context, conv, cid string) (*sessionproto.Message, error) {
	for _, m := range f.msgs[conv] {
		if m.ClientMsgID == cid {
			return m, nil
		}
	}
	return nil, ErrNotFound
}
func (f *fakeStore) GetPage(_ context.Context, conv string, since, _ *int64, limit int) ([]*sessionproto.Message, bool, error) {
	rows := f.msgs[conv]
	out := []*sessionproto.Message{}
	for _, m := range rows {
		if since != nil && m.Seq <= *since {
			continue
		}
		out = append(out, m)
		if len(out) == limit {
			break
		}
	}
	return out, len(out) == limit && len(rows) > len(out), nil
}
func (f *fakeStore) UpdateContent(context.Context, string, string, string) error { return nil }
func (f *fakeStore) UpdateState(context.Context, string, string, string) error   { return nil }
func (f *fakeStore) UpdateUsage(context.Context, string, string) error           { return nil }
func (f *fakeStore) MarkRead(_ context.Context, user, conv string, seq int64) error {
	if _, err := f.GetConversation(context.Background(), user, conv); err != nil {
		return err
	}
	f.read[conv] = seq
	return nil
}
func (f *fakeStore) MaxSeq(_ context.Context, conv string) (int64, error) {
	return int64(len(f.msgs[conv])), nil
}
func (f *fakeStore) FailStaleStreamingBefore(context.Context, time.Time, []string, string) (int64, error) {
	return 0, nil
}

func TestHandlerCRUDAndPage(t *testing.T) {
	store := newFakeStore()
	h, err := New(Options{Store: store, Authorize: AuthorizerFunc(func(context.Context, *http.Request) (string, error) {
		return "u1", nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	defer srv.Close()

	do := func(method, path, body string) json.RawMessage {
		t.Helper()
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var env struct {
			Code int             `json:"code"`
			Data json.RawMessage `json:"data"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&env)
		if env.Code != 0 && resp.StatusCode/100 != 2 {
			t.Fatalf("%s %s: code=%d status=%d", method, path, env.Code, resp.StatusCode)
		}
		return env.Data
	}
	decode := func(raw json.RawMessage) map[string]any {
		t.Helper()
		var out map[string]any
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("decode data: %v (%s)", err, raw)
		}
		return out
	}

	created := decode(do("POST", "/conversations", `{"title":"hello","model":"m1"}`))
	id, _ := created["id"].(string)
	if id == "" || created["title"] != "hello" {
		t.Fatalf("created = %+v", created)
	}
	list := do("GET", "/conversations", "")
	if len(list) == 0 || list[0] != '[' {
		t.Fatalf("list = %s", list)
	}
	if got := decode(do("GET", "/conversations/"+id, "")); got["model"] != "m1" {
		t.Fatalf("get = %+v", got)
	}
	do("PUT", "/conversations/"+id, `{"title":"changed"}`)
	if got := decode(do("GET", "/conversations/"+id, "")); got["title"] != "changed" {
		t.Fatalf("updated = %+v", got)
	}
	store.msgs[id] = []*sessionproto.Message{{ID: "m1", Seq: 1}, {ID: "m2", Seq: 2}}
	page := decode(do("GET", "/conversations/"+id+"/messages?limit=10", ""))
	if page == nil {
		t.Fatalf("page = %+v", page)
	}
	do("POST", "/conversations/"+id+"/read", `{"seq":2}`)
	do("DELETE", "/conversations/"+id, "")
	if _, ok := store.convs[id]; ok {
		t.Fatal("conversation not deleted")
	}
}
