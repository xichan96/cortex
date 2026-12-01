package agentapi

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/task"
	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/session"
	"github.com/xichan96/cortex/session/proto"
)

// bareRuntime is a minimal SessionRuntime whose Send emits no events, so the
// manager stays busy until Cancel or Close. It lets the manager's conflict and
// cancellation branches be tested deterministically.
type bareRuntime struct {
	events   chan *session.Event
	sendErr  error
	sent     []sessionproto.AgentMessagePart
	canceled bool
	closed   bool
	closeOne sync.Once
}

func newBareRuntime() *bareRuntime {
	return &bareRuntime{events: make(chan *session.Event, 8)}
}

func (r *bareRuntime) ID() string { return "bare" }
func (r *bareRuntime) Send(_ context.Context, parts []sessionproto.AgentMessagePart) (string, error) {
	r.sent = parts
	if r.sendErr != nil {
		return "", r.sendErr
	}
	return "", nil
}
func (r *bareRuntime) Cancel(context.Context) error  { r.canceled = true; return nil }
func (r *bareRuntime) Events() <-chan *session.Event { return r.events }
func (r *bareRuntime) Close(context.Context) error {
	r.closed = true
	r.closeOne.Do(func() { close(r.events) })
	return nil
}

type compactRuntime struct {
	*bareRuntime
	result       *session.CompactResult
	err          error
	instructions string
}

func (r *compactRuntime) Compact(_ context.Context, instructions string) (*session.CompactResult, error) {
	r.instructions = instructions
	return r.result, r.err
}

type clearRuntime struct {
	*bareRuntime
	cleared bool
}

func (r *clearRuntime) ClearMemory(context.Context) error {
	r.cleared = true
	return nil
}

type respondRuntime struct {
	*bareRuntime
	approvalID  string
	questionReq *sessionproto.QuestionRespondData
}

func (r *respondRuntime) RespondApproval(id string, _ bool) bool { return id == r.approvalID }
func (r *respondRuntime) RespondQuestion(_ context.Context, req *sessionproto.QuestionRespondData) error {
	r.questionReq = req
	return nil
}

type rtFactory struct {
	rt  SessionRuntime
	err error
}

func (f rtFactory) NewSession(context.Context, SessionConfig) (SessionRuntime, error) {
	return f.rt, f.err
}

func newManagerForTest(t *testing.T, store ConversationStore, rt SessionRuntime) *Manager {
	t.Helper()
	mgr, err := NewManager(Options{Store: store, Runtime: rtFactory{rt: rt}})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	t.Cleanup(func() { mgr.Close(context.Background()) })
	return mgr
}

func textParts(s string) []sessionproto.AgentMessagePart {
	return []sessionproto.AgentMessagePart{{Idx: 0, Type: sessionproto.AgentPartTypeText, Content: s}}
}

func TestNewManagerRequiresDependencies(t *testing.T) {
	if _, err := NewManager(Options{Runtime: rtFactory{rt: newBareRuntime()}}); err == nil {
		t.Fatal("missing Store must fail")
	}
	if _, err := NewManager(Options{Store: newRuntimeStore()}); err == nil {
		t.Fatal("missing Runtime must fail")
	}
}

func TestSendMessageValidationAndNotFound(t *testing.T) {
	mgr := newManagerForTest(t, newRuntimeStore(), newBareRuntime())
	ctx := context.Background()

	if _, err := mgr.SendMessage(ctx, "u1", "c1", nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("nil request err = %v", err)
	}
	if _, err := mgr.SendMessage(ctx, "u1", "c1", &sessionproto.MessageSendData{ConvID: "c1"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty parts err = %v", err)
	}
	if _, err := mgr.SendMessage(ctx, "other", "c1", &sessionproto.MessageSendData{Parts: textParts("hi")}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown conversation err = %v", err)
	}
}

func TestSendMessageRuntimeErrorStillAcks(t *testing.T) {
	want := errors.New("send failed")
	rt := newBareRuntime()
	rt.sendErr = want
	mgr := newManagerForTest(t, newRuntimeStore(), rt)

	ack, err := mgr.SendMessage(context.Background(), "u1", "c1", &sessionproto.MessageSendData{
		ClientMsgID: "cm-fail", Parts: textParts("hi"),
	})
	if !errors.Is(err, want) {
		t.Fatalf("err = %v, want %v", err, want)
	}
	if ack == nil || ack.Seq == 0 || ack.MessageID == "" {
		t.Fatalf("ack = %+v", ack)
	}
}

type replayStore struct {
	*runtimeStore
	existing  *sessionproto.Message
	lookupErr error
}

func (s *replayStore) GetByClientMsgID(context.Context, string, string) (*sessionproto.Message, error) {
	if s.lookupErr != nil {
		return nil, s.lookupErr
	}
	return s.existing, nil
}

func TestSendMessageClientMsgIDReplay(t *testing.T) {
	existing := &sessionproto.Message{ID: "prior", ClientMsgID: "cm-1", Seq: 9, CreatedAt: time.Unix(100, 0)}
	rt := newBareRuntime()
	mgr := newManagerForTest(t, &replayStore{runtimeStore: newRuntimeStore(), existing: existing}, rt)

	ack, err := mgr.SendMessage(context.Background(), "u1", "c1", &sessionproto.MessageSendData{
		ClientMsgID: "cm-1", Parts: textParts("duplicate"),
	})
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	if ack.MessageID != "prior" || ack.Seq != 9 || ack.ClientMsgID != "cm-1" {
		t.Fatalf("ack = %+v", ack)
	}
	if rt.sent != nil {
		t.Fatal("replayed message must not reach the runtime")
	}
}

func TestSendMessageClientMsgIDLookupError(t *testing.T) {
	want := errors.New("lookup failed")
	mgr := newManagerForTest(t, &replayStore{runtimeStore: newRuntimeStore(), lookupErr: want}, newBareRuntime())
	_, err := mgr.SendMessage(context.Background(), "u1", "c1", &sessionproto.MessageSendData{
		ClientMsgID: "cm-err", Parts: textParts("hi"),
	})
	if !errors.Is(err, want) {
		t.Fatalf("err = %v, want %v", err, want)
	}
}

func TestManagerBusyConflictAndCancel(t *testing.T) {
	rt := newBareRuntime()
	mgr := newManagerForTest(t, newRuntimeStore(), rt)
	ctx := context.Background()

	if _, err := mgr.SendMessage(ctx, "u1", "c1", &sessionproto.MessageSendData{Parts: textParts("one")}); err != nil {
		t.Fatalf("first send: %v", err)
	}
	if !mgr.Busy("c1") {
		t.Fatal("round should be busy")
	}
	if _, err := mgr.SendMessage(ctx, "u1", "c1", &sessionproto.MessageSendData{Parts: textParts("two")}); !errors.Is(err, ErrConflict) {
		t.Fatalf("second send err = %v, want ErrConflict", err)
	}
	if err := mgr.CancelTurn(ctx, "u1", "c1"); err != nil {
		t.Fatalf("CancelTurn: %v", err)
	}
	if !rt.canceled {
		t.Fatal("runtime Cancel was not called")
	}
	if err := mgr.CancelTurn(ctx, "u1", "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown conversation err = %v", err)
	}
}

func TestCancelTurnWithoutLiveRuntime(t *testing.T) {
	rt := newBareRuntime()
	mgr := newManagerForTest(t, newRuntimeStore(), rt)
	if err := mgr.CancelTurn(context.Background(), "u1", "c1"); err != nil {
		t.Fatalf("CancelTurn: %v", err)
	}
	if rt.canceled {
		t.Fatal("no live round: runtime must not be cancelled")
	}
}

func TestCompactConversation(t *testing.T) {
	ctx := context.Background()

	t.Run("not implemented", func(t *testing.T) {
		mgr := newManagerForTest(t, newRuntimeStore(), newBareRuntime())
		if _, err := mgr.CompactConversation(ctx, "u1", "c1", ""); !errors.Is(err, ErrNotImplemented) {
			t.Fatalf("err = %v, want ErrNotImplemented", err)
		}
	})

	t.Run("success", func(t *testing.T) {
		want := &session.CompactResult{Compacted: 3, Kept: 2}
		rt := &compactRuntime{bareRuntime: newBareRuntime(), result: want}
		mgr := newManagerForTest(t, newRuntimeStore(), rt)
		got, err := mgr.CompactConversation(ctx, "u1", "c1", "focus here")
		if err != nil {
			t.Fatalf("CompactConversation: %v", err)
		}
		if got != want || rt.instructions != "focus here" {
			t.Fatalf("result = %+v instructions = %q", got, rt.instructions)
		}
	})

	t.Run("compact error", func(t *testing.T) {
		want := errors.New("compact failed")
		rt := &compactRuntime{bareRuntime: newBareRuntime(), err: want}
		mgr := newManagerForTest(t, newRuntimeStore(), rt)
		if _, err := mgr.CompactConversation(ctx, "u1", "c1", ""); !errors.Is(err, want) {
			t.Fatalf("err = %v, want %v", err, want)
		}
	})

	t.Run("busy", func(t *testing.T) {
		rt := &compactRuntime{bareRuntime: newBareRuntime(), result: &session.CompactResult{}}
		mgr := newManagerForTest(t, newRuntimeStore(), rt)
		if _, err := mgr.SendMessage(ctx, "u1", "c1", &sessionproto.MessageSendData{Parts: textParts("hi")}); err != nil {
			t.Fatal(err)
		}
		if _, err := mgr.CompactConversation(ctx, "u1", "c1", ""); !errors.Is(err, ErrConflict) {
			t.Fatalf("err = %v, want ErrConflict", err)
		}
	})

	t.Run("unknown conversation", func(t *testing.T) {
		mgr := newManagerForTest(t, newRuntimeStore(), &compactRuntime{bareRuntime: newBareRuntime()})
		if _, err := mgr.CompactConversation(ctx, "other", "c1", ""); !errors.Is(err, ErrNotFound) {
			t.Fatalf("err = %v, want ErrNotFound", err)
		}
	})

	t.Run("factory error", func(t *testing.T) {
		want := errors.New("open failed")
		mgr, err := NewManager(Options{Store: newRuntimeStore(), Runtime: rtFactory{err: want}})
		if err != nil {
			t.Fatal(err)
		}
		defer mgr.Close(ctx)
		if _, err := mgr.CompactConversation(ctx, "u1", "c1", ""); !errors.Is(err, want) {
			t.Fatalf("err = %v, want %v", err, want)
		}
	})
}

func TestClearMemory(t *testing.T) {
	ctx := context.Background()

	t.Run("unknown conversation", func(t *testing.T) {
		mgr := newManagerForTest(t, newRuntimeStore(), newBareRuntime())
		if err := mgr.ClearMemory(ctx, "other", "c1"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("no live runtime", func(t *testing.T) {
		mgr := newManagerForTest(t, newRuntimeStore(), newBareRuntime())
		if err := mgr.ClearMemory(ctx, "u1", "c1"); err != nil {
			t.Fatalf("ClearMemory: %v", err)
		}
	})

	t.Run("runtime without ClearMemory", func(t *testing.T) {
		mgr := newManagerForTest(t, newRuntimeStore(), newBareRuntime())
		if _, err := mgr.SendMessage(ctx, "u1", "c1", &sessionproto.MessageSendData{Parts: textParts("hi")}); err != nil {
			t.Fatal(err)
		}
		if err := mgr.ClearMemory(ctx, "u1", "c1"); err != nil {
			t.Fatalf("ClearMemory: %v", err)
		}
	})

	t.Run("runtime with ClearMemory", func(t *testing.T) {
		rt := &clearRuntime{bareRuntime: newBareRuntime()}
		mgr := newManagerForTest(t, newRuntimeStore(), rt)
		if _, err := mgr.SendMessage(ctx, "u1", "c1", &sessionproto.MessageSendData{Parts: textParts("hi")}); err != nil {
			t.Fatal(err)
		}
		if err := mgr.ClearMemory(ctx, "u1", "c1"); err != nil {
			t.Fatalf("ClearMemory: %v", err)
		}
		if !rt.cleared {
			t.Fatal("runtime ClearMemory was not called")
		}
	})
}

func TestRecallMessageBranches(t *testing.T) {
	store := newRuntimeStore()
	row := &sessionproto.Message{
		ConversationID: "c1", Role: "user", State: sessionproto.AgentMessageStateFinal,
		Parts: sessionproto.MustMarshalParts(textParts("secret")),
	}
	if err := store.Append(context.Background(), "c1", row); err != nil {
		t.Fatal(err)
	}
	mgr := newManagerForTest(t, store, newBareRuntime())
	ctx := context.Background()

	if err := mgr.RecallMessage(ctx, "other", "c1", row.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown conversation err = %v", err)
	}
	if err := mgr.RecallMessage(ctx, "u1", "c1", "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown message err = %v", err)
	}
	if err := mgr.RecallMessage(ctx, "u1", "c1", row.ID); err != nil {
		t.Fatalf("recall: %v", err)
	}
	// Already recalled is a no-op success.
	if err := mgr.RecallMessage(ctx, "u1", "c1", row.ID); err != nil {
		t.Fatalf("recall twice: %v", err)
	}
}

func TestRegenerateBranches(t *testing.T) {
	ctx := context.Background()

	t.Run("unknown message", func(t *testing.T) {
		mgr := newManagerForTest(t, newRuntimeStore(), newBareRuntime())
		if err := mgr.Regenerate(ctx, "u1", "c1", "missing"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("unknown conversation", func(t *testing.T) {
		mgr := newManagerForTest(t, newRuntimeStore(), newBareRuntime())
		if err := mgr.Regenerate(ctx, "other", "c1", "x"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("user message replays itself", func(t *testing.T) {
		store := newRuntimeStore()
		row := &sessionproto.Message{
			ConversationID: "c1", Role: "user", State: sessionproto.AgentMessageStateFinal,
			Parts: sessionproto.MustMarshalParts(textParts("original prompt")),
		}
		if err := store.Append(ctx, "c1", row); err != nil {
			t.Fatal(err)
		}
		rt := &fakeRuntime{events: make(chan *session.Event, 8)}
		mgr := newManagerForTest(t, store, rt)
		if err := mgr.Regenerate(ctx, "u1", "c1", row.ID); err != nil {
			t.Fatalf("Regenerate: %v", err)
		}
		if len(rt.sent) != 1 || rt.sent[0].Content != "original prompt" {
			t.Fatalf("sent = %+v", rt.sent)
		}
	})

	t.Run("assistant falls back to content", func(t *testing.T) {
		store := newRuntimeStore()
		row := &sessionproto.Message{
			ConversationID: "c1", Role: "assistant", State: sessionproto.AgentMessageStateFailed,
			Content: "legacy content",
		}
		if err := store.Append(ctx, "c1", row); err != nil {
			t.Fatal(err)
		}
		rt := &fakeRuntime{events: make(chan *session.Event, 8)}
		mgr := newManagerForTest(t, store, rt)
		if err := mgr.Regenerate(ctx, "u1", "c1", row.ID); err != nil {
			t.Fatalf("Regenerate: %v", err)
		}
		if len(rt.sent) != 1 || rt.sent[0].Content != "legacy content" {
			t.Fatalf("sent = %+v", rt.sent)
		}
	})

	t.Run("assistant without content is invalid", func(t *testing.T) {
		store := newRuntimeStore()
		row := &sessionproto.Message{
			ConversationID: "c1", Role: "assistant", State: sessionproto.AgentMessageStateFailed,
		}
		if err := store.Append(ctx, "c1", row); err != nil {
			t.Fatal(err)
		}
		mgr := newManagerForTest(t, store, newBareRuntime())
		if err := mgr.Regenerate(ctx, "u1", "c1", row.ID); !errors.Is(err, ErrInvalid) {
			t.Fatalf("err = %v, want ErrInvalid", err)
		}
	})
}

func TestRespondApprovalAndQuestion(t *testing.T) {
	ctx := context.Background()

	t.Run("approval", func(t *testing.T) {
		rt := &respondRuntime{bareRuntime: newBareRuntime(), approvalID: "req-1"}
		mgr := newManagerForTest(t, newRuntimeStore(), rt)
		if mgr.RespondApproval("req-1", true) {
			t.Fatal("no live session yet: approval must not be accepted")
		}
		if _, err := mgr.SendMessage(ctx, "u1", "c1", &sessionproto.MessageSendData{Parts: textParts("hi")}); err != nil {
			t.Fatal(err)
		}
		if !mgr.RespondApproval("req-1", true) {
			t.Fatal("live runtime should accept the approval")
		}
		if mgr.RespondApproval("other", true) {
			t.Fatal("unknown request id must not be accepted")
		}
	})

	t.Run("question validation", func(t *testing.T) {
		mgr := newManagerForTest(t, newRuntimeStore(), newBareRuntime())
		if err := mgr.RespondQuestion(ctx, "u1", "c1", nil); !errors.Is(err, ErrInvalid) {
			t.Fatalf("nil request err = %v", err)
		}
		if err := mgr.RespondQuestion(ctx, "other", "c1", &sessionproto.QuestionRespondData{}); !errors.Is(err, ErrNotFound) {
			t.Fatalf("unknown conversation err = %v", err)
		}
		if err := mgr.RespondQuestion(ctx, "u1", "c1", &sessionproto.QuestionRespondData{}); !errors.Is(err, ErrNotFound) {
			t.Fatalf("no live runtime err = %v", err)
		}
	})

	t.Run("question not implemented", func(t *testing.T) {
		mgr := newManagerForTest(t, newRuntimeStore(), newBareRuntime())
		if _, err := mgr.SendMessage(ctx, "u1", "c1", &sessionproto.MessageSendData{Parts: textParts("hi")}); err != nil {
			t.Fatal(err)
		}
		if err := mgr.RespondQuestion(ctx, "u1", "c1", &sessionproto.QuestionRespondData{}); !errors.Is(err, ErrNotImplemented) {
			t.Fatalf("err = %v, want ErrNotImplemented", err)
		}
	})

	t.Run("question forwarded", func(t *testing.T) {
		rt := &respondRuntime{bareRuntime: newBareRuntime()}
		mgr := newManagerForTest(t, newRuntimeStore(), rt)
		if _, err := mgr.SendMessage(ctx, "u1", "c1", &sessionproto.MessageSendData{Parts: textParts("hi")}); err != nil {
			t.Fatal(err)
		}
		req := &sessionproto.QuestionRespondData{QuestionID: "q1", Answers: map[string][]string{"a": {"b"}}}
		if err := mgr.RespondQuestion(ctx, "u1", "c1", req); err != nil {
			t.Fatalf("RespondQuestion: %v", err)
		}
		if rt.questionReq != req {
			t.Fatalf("forwarded request = %+v", rt.questionReq)
		}
	})
}

func TestErrorFrameMapping(t *testing.T) {
	mgr := &Manager{}
	conv := "c1"
	ref := "client-1"
	tests := []struct {
		name string
		err  error
		code int
		msg  string
	}{
		{name: "unauthorized", err: ErrUnauthorized, code: 401, msg: "未登录"},
		{name: "forbidden", err: ErrForbidden, code: 403, msg: "无权访问"},
		{name: "not found", err: ErrNotFound, code: 404, msg: "资源不存在"},
		{name: "invalid", err: ErrInvalid, code: 400, msg: "参数不合法"},
		{name: "conflict", err: ErrConflict, code: 409, msg: "会话正在生成"},
		{name: "internal", err: errors.New("boom"), code: 500, msg: "boom"},
		{name: "nil", err: nil, code: 500, msg: "服务端内部错误"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env := mgr.ErrorFrame(&conv, tc.err, &ref)
			if env.Type != sessionproto.AgentEventError {
				t.Fatalf("type = %q", env.Type)
			}
			var data sessionproto.ErrorData
			if err := json.Unmarshal(env.Data, &data); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if data.Code != tc.code || data.Message != tc.msg {
				t.Fatalf("data = %+v, want code=%d msg=%q", data, tc.code, tc.msg)
			}
			if data.Ref == nil || *data.Ref != ref {
				t.Fatalf("ref = %v", data.Ref)
			}
		})
	}
}

func TestManagerQueriesAndBroker(t *testing.T) {
	store := newRuntimeStore()
	mgr := newManagerForTest(t, store, newBareRuntime())
	ctx := context.Background()

	b1 := mgr.BrokerFor("c1")
	b2 := mgr.BrokerFor("c1")
	if b1 == nil || b1 != b2 {
		t.Fatal("BrokerFor must return one broker per conversation")
	}
	mgr.Publish("c1", "custom.event", map[string]string{"k": "v"})
	if mgr.Stats().LiveSessions != 0 {
		t.Fatalf("stats = %+v", mgr.Stats())
	}
	if dbg := mgr.Debug(); dbg == nil || dbg["live"] != 0 {
		t.Fatalf("debug = %+v", dbg)
	}
	ids, err := mgr.ConversationIDs(ctx, "u1")
	if err != nil || len(ids) != 1 || ids[0] != "c1" {
		t.Fatalf("ConversationIDs = (%v, %v)", ids, err)
	}
	if err := mgr.MarkRead(ctx, "u1", "c1", 4); err != nil {
		t.Fatalf("MarkRead: %v", err)
	}
	if store.read != 4 {
		t.Fatalf("read seq = %d", store.read)
	}
	frames := mgr.SnapshotAll(ctx, "u1")
	if len(frames) != 1 || frames[0].Type != sessionproto.AgentEventSyncGapDone {
		t.Fatalf("snapshots = %+v", frames)
	}
	if _, _, err := mgr.Subscribe(ctx, "other", "c1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("subscribe err = %v", err)
	}

	row := &sessionproto.Message{
		ConversationID: "c1", Role: "user", State: sessionproto.AgentMessageStateFinal,
		Parts: sessionproto.MustMarshalParts(textParts("page me")),
	}
	if err := store.Append(ctx, "c1", row); err != nil {
		t.Fatal(err)
	}
	page, err := mgr.ListMessagesPage(ctx, "u1", "c1", nil, nil, 10)
	if err != nil {
		t.Fatalf("ListMessagesPage: %v", err)
	}
	if len(page.Messages) != 1 || page.NextSeq != row.Seq+1 {
		t.Fatalf("page = %+v", page)
	}
	if _, err := mgr.ListMessagesPage(ctx, "other", "c1", nil, nil, 10); !errors.Is(err, ErrNotFound) {
		t.Fatalf("page unknown conv err = %v", err)
	}
}

func TestCloseConversation(t *testing.T) {
	rt := newBareRuntime()
	mgr := newManagerForTest(t, newRuntimeStore(), rt)
	if _, err := mgr.SendMessage(context.Background(), "u1", "c1", &sessionproto.MessageSendData{Parts: textParts("hi")}); err != nil {
		t.Fatal(err)
	}
	if err := mgr.CloseConversation(context.Background(), "c1"); err != nil {
		t.Fatalf("CloseConversation: %v", err)
	}
	if mgr.Busy("c1") {
		t.Fatal("conversation should no longer be live")
	}
	if !rt.closed {
		t.Fatal("runtime Close was not called")
	}
	if err := mgr.CloseConversation(context.Background(), "missing"); err != nil {
		t.Fatalf("close missing: %v", err)
	}
}

func TestNilManagerIsSafe(t *testing.T) {
	var mgr *Manager
	if mgr.Stats() != (Stats{}) {
		t.Fatal("nil Stats must be zero")
	}
	if mgr.Debug() != nil {
		t.Fatal("nil Debug must be nil")
	}
	mgr.Publish("c1", "x", nil)
	mgr.Close(context.Background())
}

func TestConversationStoreFuncs(t *testing.T) {
	f := &ConversationStoreFuncs{}
	ctx := context.Background()
	calls := map[string]func() error{
		"create":  func() error { _, err := f.CreateConversation(ctx, "u", CreateConversation{}); return err },
		"get":     func() error { _, err := f.GetConversation(ctx, "u", "c"); return err },
		"list":    func() error { _, err := f.ListConversations(ctx, "u"); return err },
		"update":  func() error { _, err := f.UpdateConversation(ctx, "u", "c", UpdateConversation{}); return err },
		"delete":  func() error { return f.DeleteConversation(ctx, "u", "c") },
		"append":  func() error { return f.Append(ctx, "c", &sessionproto.Message{}) },
		"byid":    func() error { _, err := f.GetByID(ctx, "c", "m"); return err },
		"bycid":   func() error { _, err := f.GetByClientMsgID(ctx, "c", "x"); return err },
		"page":    func() error { _, _, err := f.GetPage(ctx, "c", nil, nil, 1); return err },
		"content": func() error { return f.UpdateContent(ctx, "m", "", "") },
		"state":   func() error { return f.UpdateState(ctx, "m", "", "") },
		"usage":   func() error { return f.UpdateUsage(ctx, "m", "") },
		"read":    func() error { return f.MarkRead(ctx, "u", "c", 1) },
		"maxseq":  func() error { _, err := f.MaxSeq(ctx, "c"); return err },
		"stale":   func() error { _, err := f.FailStaleStreamingBefore(ctx, time.Time{}, nil, ""); return err },
	}
	for name, call := range calls {
		if err := call(); !errors.Is(err, ErrNotImplemented) {
			t.Errorf("%s err = %v, want ErrNotImplemented", name, err)
		}
	}

	// A wired callback is invoked.
	called := false
	f.GetConversationFn = func(context.Context, string, string) (*Conversation, error) {
		called = true
		return &Conversation{ID: "c"}, nil
	}
	conv, err := f.GetConversation(ctx, "u", "c")
	if err != nil || !called || conv.ID != "c" {
		t.Fatalf("wired GetConversation = (%+v, %v)", conv, err)
	}
}

func TestUserIDContext(t *testing.T) {
	if got := UserIDFromContext(context.Background()); got != "" {
		t.Fatalf("empty context = %q", got)
	}
	ctx := WithUserID(context.Background(), "u9")
	if got := UserIDFromContext(ctx); got != "u9" {
		t.Fatalf("user id = %q", got)
	}
}

type errTaskRuntime struct {
	*fakeTaskRuntime
	sendErr   error
	cancelErr error
}

func (r *errTaskRuntime) SendMessage(context.Context, string, string, *sessionproto.MessageSendData) (*sessionproto.AckData, error) {
	return nil, r.sendErr
}

func (r *errTaskRuntime) CancelTurn(context.Context, string, string) error {
	return r.cancelErr
}

func TestTaskManagerPropagatesErrorsAndContext(t *testing.T) {
	sendErr := errors.New("send failed")
	cancelErr := errors.New("cancel failed")
	base := &fakeTaskRuntime{}
	adapter := &TaskManager{inner: &errTaskRuntime{fakeTaskRuntime: base, sendErr: sendErr, cancelErr: cancelErr}}

	if err := adapter.SendMessage(context.Background(), "u", "c", task.OutboundMessage{
		Parts: []types.MessagePart{types.TextPart{Text: "hi"}},
	}); !errors.Is(err, sendErr) {
		t.Fatalf("SendMessage err = %v, want %v", err, sendErr)
	}
	if err := adapter.CancelTurn(context.Background(), "u", "c"); !errors.Is(err, cancelErr) {
		t.Fatalf("CancelTurn err = %v, want %v", err, cancelErr)
	}
}

func TestTaskManagerSubscribeStopsOnContextCancel(t *testing.T) {
	stream := make(chan sessionproto.AgentEnvelope)
	base := &fakeTaskRuntime{stream: stream}
	adapter := &TaskManager{inner: base}

	ctx, cancel := context.WithCancel(context.Background())
	ch, stop, err := adapter.Subscribe(ctx, "u1", "c1")
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	cancel()
	select {
	case _, ok := <-ch:
		if ok {
			t.Fatal("channel should close after context cancellation")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("event channel did not close after context cancellation")
	}
	stop()
}
