package sessionproto

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/question"
	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/session"
)

// ---------- frame.go ----------

func TestNewEnvelopeMarshalFallback(t *testing.T) {
	env := NewEnvelope(AgentEventError, nil, nil, make(chan int))
	if string(env.Data) != "{}" {
		t.Fatalf("data = %q, want {}", env.Data)
	}
	if env.V != AgentProtocolVersion || env.Type != AgentEventError || env.ID == "" || env.Ts == 0 {
		t.Fatalf("envelope = %+v", env)
	}
}

func TestEnvelopeConstructors(t *testing.T) {
	cases := []struct {
		name     string
		env      AgentEnvelope
		wantType string
		wantConv bool
		wantSeq  bool
	}{
		{"transient", Transient(AgentEventUsage, "c1", map[string]int{"tokens": 1}), AgentEventUsage, true, false},
		{"transient no conv", TransientNoConv(AgentEventAuthExpired, AuthExpiredData{Reason: "x"}), AgentEventAuthExpired, false, false},
		{"persistent", Persistent(AgentEventMessageNew, "c1", 9, map[string]int{"x": 1}), AgentEventMessageNew, true, true},
		{"ack", AckEnvelope("c1", AckData{Seq: 2}), AgentEventAck, true, false},
		{"error", ErrorEnvelope(StringPtr("c1"), 400, "bad", StringPtr("ref")), AgentEventError, true, false},
		{"auth expired", AuthExpiredEnvelope("expired"), AgentEventAuthExpired, false, false},
		{"snapshot", SnapshotFrame("c1", 41), AgentEventSyncGapDone, true, false},
		{"recall", RecallEnvelope("c1", "m1", 7), AgentEventMessageRecall, true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.env.Type != tc.wantType {
				t.Fatalf("type = %q, want %q", tc.env.Type, tc.wantType)
			}
			if (tc.env.ConvID != nil) != tc.wantConv {
				t.Fatalf("convID = %v, want presence %v", tc.env.ConvID, tc.wantConv)
			}
			if (tc.env.Seq != nil) != tc.wantSeq {
				t.Fatalf("seq = %v, want presence %v", tc.env.Seq, tc.wantSeq)
			}
			if tc.env.V != AgentProtocolVersion {
				t.Fatalf("v = %d", tc.env.V)
			}
		})
	}
}

func TestEnvelopePayloadDecoding(t *testing.T) {
	if data := decodeData[AckData](t, AckEnvelope("c1", AckData{Seq: 3, MessageID: "m"})); data.Seq != 3 {
		t.Fatalf("ack data = %+v", data)
	}
	errEnv := ErrorEnvelope(nil, 400, "bad", StringPtr("ref"))
	data := decodeData[ErrorData](t, errEnv)
	if data.Code != 400 || data.Message != "bad" || data.Ref == nil || *data.Ref != "ref" {
		t.Fatalf("error data = %+v", data)
	}
	auth := decodeData[AuthExpiredData](t, AuthExpiredEnvelope("gone"))
	if auth.Reason != "gone" {
		t.Fatalf("auth data = %+v", auth)
	}
	recall := decodeData[MessageRefData](t, RecallEnvelope("c1", "m1", 7))
	if recall.MessageID != "m1" {
		t.Fatalf("recall data = %+v", recall)
	}
}

func TestSyncGapFramesLayout(t *testing.T) {
	rows := []AgentMessage{{ID: "a", Seq: 3}, {ID: "b", Seq: 4}}
	frames := SyncGapFrames("c1", 2, rows, true)
	if len(frames) != 3 {
		t.Fatalf("frames = %d, want 3", len(frames))
	}
	for i, row := range rows {
		if frames[i].Type != AgentEventMessageNew || frames[i].Seq == nil || *frames[i].Seq != row.Seq {
			t.Fatalf("frame %d = %+v", i, frames[i])
		}
	}
	done := decodeData[SyncGapDoneData](t, frames[2])
	if done.ConvID != "c1" || done.NextSeq != 5 || !done.HasMore {
		t.Fatalf("done = %+v", done)
	}
	if frames[2].Seq != nil {
		t.Fatal("sync.gap.done must be transient")
	}

	empty := SyncGapFrames("c1", 8, nil, false)
	if len(empty) != 1 {
		t.Fatalf("empty frames = %d", len(empty))
	}
	if d := decodeData[SyncGapDoneData](t, empty[0]); d.NextSeq != 9 {
		t.Fatalf("empty next_seq = %d, want 9", d.NextSeq)
	}
}

func TestNewEventIDConcurrentUnique(t *testing.T) {
	const n = 200
	ids := make(chan string, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ids <- NewEventID()
		}()
	}
	wg.Wait()
	close(ids)
	seen := make(map[string]struct{}, n)
	for id := range ids {
		if _, dup := seen[id]; dup {
			t.Fatalf("duplicate event id %q", id)
		}
		seen[id] = struct{}{}
	}
}

// ---------- question.go ----------

func TestQuestionsFromEvent(t *testing.T) {
	cases := []struct {
		name string
		ev   *session.Event
		want []AgentQuestion
	}{
		{name: "nil event", ev: nil},
		{name: "empty event", ev: &session.Event{}},
		{name: "blank text", ev: &session.Event{Question: "   "}},
		{
			name: "synthesized text",
			ev:   &session.Event{Question: "  pick one  "},
			want: []AgentQuestion{{ID: SynthesizedQuestionID, Header: "问题", Question: "pick one"}},
		},
		{
			name: "structured",
			ev: &session.Event{Questions: []question.Spec{{
				ID: "  q1 ", Header: " H ", Question: " Q? ", MultiSelect: true, IsSecret: true,
				Options: []question.Option{{Label: " a ", Description: " d ", Preview: "p"}},
			}}},
			want: []AgentQuestion{{
				ID: "q1", Header: "H", Question: "Q?", MultiSelect: true, IsSecret: true,
				Options: []AgentQuestionOption{{Label: "a", Description: "d", Preview: "p"}},
			}},
		},
		{
			name: "structured empty id",
			ev:   &session.Event{Questions: []question.Spec{{Question: "Q?"}}},
			want: []AgentQuestion{{ID: SynthesizedQuestionID, Question: "Q?"}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := QuestionsFromEvent(tc.ev)
			if len(got) != len(tc.want) {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
			for i := range tc.want {
				if got[i].ID != tc.want[i].ID || got[i].Header != tc.want[i].Header ||
					got[i].Question != tc.want[i].Question || got[i].MultiSelect != tc.want[i].MultiSelect ||
					got[i].IsSecret != tc.want[i].IsSecret || len(got[i].Options) != len(tc.want[i].Options) {
					t.Fatalf("question %d = %+v, want %+v", i, got[i], tc.want[i])
				}
			}
		})
	}
}

func TestQuestionRequestID(t *testing.T) {
	cases := []struct {
		name string
		ev   *session.Event
		fb   string
		want string
	}{
		{"nil", nil, "fb", "fb"},
		{"question id wins", &session.Event{QuestionID: "q", ToolCallID: "tc"}, "fb", "q"},
		{"tool call fallback", &session.Event{ToolCallID: "tc"}, "fb", "tc"},
		{"fallback", &session.Event{}, "fb", "fb"},
	}
	for _, tc := range cases {
		if got := QuestionRequestID(tc.ev, tc.fb); got != tc.want {
			t.Fatalf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestQuestionResultHelpers(t *testing.T) {
	valid := `{"answers":{"q1":["a"]}}`
	invalid := `not json`
	if !QuestionResultHasAnswers(valid) || !QuestionResultHasAnswers([]byte(valid)) {
		t.Fatal("string/[]byte answers should be detected")
	}
	if !QuestionResultHasAnswers(map[string]any{"answers": map[string]any{}}) {
		t.Fatal("object answers should be detected")
	}
	if QuestionResultHasAnswers(nil) || QuestionResultHasAnswers(invalid) ||
		QuestionResultHasAnswers(map[string]any{"other": 1}) {
		t.Fatal("non-answer payloads must not report answers")
	}

	if !QuestionResultDeclined(`{"answers":{"q1":["` + QuestionDeclinedAnswer + `"]}}`) {
		t.Fatal("sentinel-only answers should count as declined")
	}
	for _, raw := range []string{
		``,
		`{"answers":{}}`,
		`{"answers":{"q1":["real"]}}`,
		`{"answers":{"q1":[]}}`,
		`bad json`,
	} {
		if QuestionResultDeclined(raw) {
			t.Fatalf("declined = true for %q", raw)
		}
	}
	if m := MarshalQuestionAnswers(map[string][]string{"q1": {"a"}}); !strings.Contains(m, `"q1":["a"]`) {
		t.Fatalf("marshal answers = %q", m)
	}
}

func TestValidQuestionAnswersLimits(t *testing.T) {
	many := make(map[string][]string, 11)
	for i := 0; i < 11; i++ {
		many[string(rune('a'+i))] = []string{"x"}
	}
	if ValidQuestionAnswers(many) {
		t.Fatal("more than 10 questions must be rejected")
	}
	manyValues := map[string][]string{"q": make([]string, 51)}
	if ValidQuestionAnswers(manyValues) {
		t.Fatal("more than 50 values must be rejected")
	}
	long := strings.Repeat("界", 4001)
	if ValidQuestionAnswers(map[string][]string{"q": {long}}) {
		t.Fatal("oversized answer must be rejected")
	}
	if !ValidQuestionAnswers(map[string][]string{"q": {"ok"}}) {
		t.Fatal("normal answers must pass")
	}
}

func TestDeclinedAndFormatQuestionAnswers(t *testing.T) {
	declined := DeclinedQuestionAnswers(nil)
	if len(declined) != 1 || declined[SynthesizedQuestionID][0] != QuestionDeclinedAnswer {
		t.Fatalf("empty declined = %+v", declined)
	}
	declined = DeclinedQuestionAnswers([]AgentQuestion{{ID: "a"}, {}})
	if declined["a"][0] != QuestionDeclinedAnswer || declined[SynthesizedQuestionID][0] != QuestionDeclinedAnswer {
		t.Fatalf("declined = %+v", declined)
	}

	formatted := FormatQuestionAnswer([]AgentQuestion{{ID: "q1", Question: "Q1"}, {ID: "q2", Question: "Q2"}},
		map[string][]string{"q1": {"a", "b"}, "q2": nil})
	if formatted != "Q1: a、b" {
		t.Fatalf("formatted = %q", formatted)
	}
	unstructured := FormatQuestionAnswer(nil, map[string][]string{"b": {"2"}, "a": {"1"}})
	if unstructured != "1\n2" {
		t.Fatalf("unstructured = %q", unstructured)
	}

	answers, result := QuestionAnswerPayload([]AgentQuestion{{ID: "q"}}, nil, true)
	if answers["q"][0] != QuestionDeclinedAnswer || result != MarshalQuestionDeclined() {
		t.Fatalf("declined payload = %+v %q", answers, result)
	}
	answers, result = QuestionAnswerPayload(nil, map[string][]string{"q": {"a"}}, false)
	if len(answers) != 1 || !strings.Contains(result, `"q"`) {
		t.Fatalf("answer payload = %+v %q", answers, result)
	}
}

// ---------- toolhook.go ----------

func TestPostToolHookDelivers(t *testing.T) {
	var (
		mu     sync.Mutex
		got    []byte
		gotCT  string
		called bool
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		got, gotCT, called = body, r.Header.Get("Content-Type"), true
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	PostToolHook(srv.URL, ToolHookPayload{SessionID: "s1", Tool: "Bash", State: "completed", ArgsHash: HashToolArgs("{}")})
	mu.Lock()
	defer mu.Unlock()
	if !called {
		t.Fatal("hook was not delivered")
	}
	if gotCT != "application/json" {
		t.Fatalf("content-type = %q", gotCT)
	}
	var payload ToolHookPayload
	if err := json.Unmarshal(got, &payload); err != nil {
		t.Fatalf("payload: %v", err)
	}
	if payload.SessionID != "s1" || payload.Tool != "Bash" || payload.ArgsHash == "" {
		t.Fatalf("payload = %+v", payload)
	}
}

func TestPostToolHookBadURLDoesNotPanic(t *testing.T) {
	PostToolHook("://not a url", ToolHookPayload{})
	PostToolHook("http://[::1]:namedport/x", ToolHookPayload{})
}

func TestHashToolArgsStable(t *testing.T) {
	a := HashToolArgs(`{"a":1}`)
	if a != HashToolArgs(`{"a":1}`) || a == HashToolArgs(`{"a":2}`) || len(a) != 64 {
		t.Fatalf("hash = %q", a)
	}
}

// ---------- syncgap.go ----------

func TestToAgentMessage(t *testing.T) {
	if got := ToAgentMessage(nil); got.ID != "" || len(got.Parts) != 0 {
		t.Fatalf("nil message = %+v", got)
	}
	msg := &Message{
		ID: "m1", ConversationID: "c1", Seq: 4, Role: "user", Content: "hello",
		Parts:     `[{"idx":0,"type":"text","content":"hi"}]`,
		Usage:     `{"tokens":12,"prompt_tokens":10}`,
		Reason:    "r",
		State:     AgentMessageStateFinal,
		CreatedAt: time.UnixMilli(1000), UpdatedAt: time.UnixMilli(2000),
	}
	got := ToAgentMessage(msg)
	if got.Sender.Type != AgentPrincipalUser || got.Parts[0].Content != "hi" {
		t.Fatalf("message = %+v", got)
	}
	if got.Usage == nil || got.Usage.Tokens != 12 {
		t.Fatalf("usage = %+v", got.Usage)
	}
	if got.Reason == nil || *got.Reason != "r" || got.CreatedAt != 1000 || got.UpdatedAt != 2000 {
		t.Fatalf("message = %+v", got)
	}

	broken := ToAgentMessage(&Message{ID: "m2", Content: "fallback", Parts: `{bad`, Usage: `{bad`, Role: "assistant"})
	if len(broken.Parts) != 1 || broken.Parts[0].Content != "fallback" || broken.Usage != nil {
		t.Fatalf("fallback = %+v", broken)
	}
	if broken.Sender.Type != AgentPrincipalAgent {
		t.Fatalf("sender = %+v", broken.Sender)
	}
}

type fakeStore struct {
	rows  []*Message
	err   error
	limit int
}

func (s *fakeStore) Append(context.Context, *Message) error                      { return nil }
func (s *fakeStore) UpdateContent(context.Context, string, string, string) error { return nil }
func (s *fakeStore) UpdateState(context.Context, string, string, string) error   { return nil }
func (s *fakeStore) UpdateUsage(context.Context, string, string) error           { return nil }
func (s *fakeStore) GetByID(context.Context, string) (*Message, error)           { return nil, ErrNotFound }
func (s *fakeStore) GetByClientMsgID(context.Context, string, string) (*Message, error) {
	return nil, ErrNotFound
}
func (s *fakeStore) Since(_ context.Context, _ string, _ int64, limit int) ([]*Message, error) {
	s.limit = limit
	return s.rows, s.err
}
func (s *fakeStore) NextSeq(context.Context, string) (int64, error) { return 1, nil }
func (s *fakeStore) SoftDeleteAll(context.Context, string) error    { return nil }
func (s *fakeStore) Close() error                                   { return nil }

func TestSyncGapStore(t *testing.T) {
	store := &fakeStore{rows: []*Message{{ID: "m1", Seq: 2, Content: "x"}}}
	frames := SyncGap(context.Background(), store, "c1", 1, 0)
	if store.limit != 200 {
		t.Fatalf("default limit = %d, want 200", store.limit)
	}
	if len(frames) != 2 || frames[0].Type != AgentEventMessageNew {
		t.Fatalf("frames = %+v", frames)
	}
	if done := decodeData[SyncGapDoneData](t, frames[1]); done.HasMore {
		t.Fatal("has_more must be false for a short page")
	}

	store = &fakeStore{rows: []*Message{{ID: "m1", Seq: 2}}, err: errors.New("boom")}
	frames = SyncGap(context.Background(), store, "c1", 1, 5)
	if len(frames) != 1 {
		t.Fatalf("error frames = %+v", frames)
	}
	if done := decodeData[SyncGapDoneData](t, frames[0]); done.NextSeq != 2 {
		t.Fatalf("error next_seq = %d", done.NextSeq)
	}

	store = &fakeStore{rows: []*Message{{ID: "m1", Seq: 2}}}
	frames = SyncGap(context.Background(), store, "c1", 1, 1)
	if len(frames) != 2 {
		t.Fatalf("frames = %+v", frames)
	}
	if done := decodeData[SyncGapDoneData](t, frames[1]); !done.HasMore {
		t.Fatal("has_more must be true when the page is full")
	}
}

func TestNowMillisAndOptional(t *testing.T) {
	if NowMillis() == 0 {
		t.Fatal("NowMillis returned 0")
	}
	if optional("") != nil || optional("x") == nil {
		t.Fatal("optional mapping wrong")
	}
}

// ---------- parts.go ----------

func TestFailurePlaceholderBranches(t *testing.T) {
	cases := []struct {
		reason, tool, cause, want string
	}{
		{"timeout", "", "", "超时"},
		{"disconnected", "", "", "连接中断"},
		{"rate_limited", "", "", "限流"},
		{"context_overflow", "", "", "上下文"},
		{"tool_error", "", "", "工具执行出错"},
		{"refused", "", "", "拒绝"},
		{"other", "", "", "执行失败"},
		{"", "Bash", "", "最后工具：Bash"},
		{"", "", "doom_loop", "重复同一工具调用"},
		{"", "", "max_iterations", "最大工具迭代次数"},
		{"", "", "custom_cause", "停止原因：custom_cause"},
	}
	for _, tc := range cases {
		got := FailurePlaceholder(tc.reason, tc.tool, tc.cause)
		if !strings.Contains(got, tc.want) {
			t.Fatalf("FailurePlaceholder(%q,%q,%q) = %q, want %q", tc.reason, tc.tool, tc.cause, got, tc.want)
		}
	}
}

func TestFailReasonBranches(t *testing.T) {
	cases := []struct {
		ev   *session.Event
		want string
	}{
		{nil, AgentFailReasonUnknown},
		{&session.Event{Error: "rate limit hit"}, AgentFailReasonRateLimited},
		{&session.Event{Error: "HTTP 429"}, AgentFailReasonRateLimited},
		{&session.Event{Error: "request timeout"}, AgentFailReasonTimeout},
		{&session.Event{Error: "deadline exceeded"}, AgentFailReasonTimeout},
		{&session.Event{Error: "context canceled"}, AgentFailReasonDisconnected},
		{&session.Event{Error: "context length exceeded"}, AgentFailReasonContextOverflow},
		{&session.Event{Error: "context window"}, AgentFailReasonContextOverflow},
		{&session.Event{Error: "budget tokens exhausted"}, AgentFailReasonContextOverflow},
		{&session.Event{Error: "tool exploded"}, AgentFailReasonToolError},
		{&session.Event{Error: "model refused"}, AgentFailReasonRefused},
		{&session.Event{Error: "mystery"}, AgentFailReasonUnknown},
	}
	for _, tc := range cases {
		if got := FailReason(tc.ev); got != tc.want {
			t.Fatalf("FailReason(%+v) = %q, want %q", tc.ev, got, tc.want)
		}
	}
}

func TestProtocolPartsConversions(t *testing.T) {
	img := encodeDataURLForTest("image/png", []byte("png"))
	parts := []AgentMessagePart{
		{Type: AgentPartTypeText, Content: "hello"},
		{Type: AgentPartTypeText, Content: ""},
		{Type: AgentPartTypeImage, Content: img},
		{Type: AgentPartTypeImage, Content: "https://example.com/x.png"},
		{Type: AgentPartTypeCard, Content: `{}`},
	}
	out := ProtocolPartsToCortex(parts)
	if len(out) != 2 {
		t.Fatalf("converted parts = %#v, want text+image", out)
	}
	if _, ok := out[0].(types.TextPart); !ok {
		t.Fatalf("part 0 = %T", out[0])
	}
	if _, ok := out[1].(types.ImageDataPart); !ok {
		t.Fatalf("part 1 = %T", out[1])
	}
}

func encodeDataURLForTest(mime string, data []byte) string {
	return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)
}

func TestParseImageDataURL(t *testing.T) {
	if _, mime, ok := ParseImageDataURL(encodeDataURLForTest("image/jpeg", []byte("abc"))); !ok || mime != "image/jpeg" {
		t.Fatalf("valid data URL failed")
	}
	for _, raw := range []string{
		"",
		"https://example.com/x.png",
		"data:image/png;base64",
		"data:image/png;base64,",
		"data:text/plain;base64,YWJj",
		"data:image/png,YWJj",
		"data:image/png;base64,!!!",
	} {
		if _, _, ok := ParseImageDataURL(raw); ok {
			t.Fatalf("ParseImageDataURL(%q) = ok", raw)
		}
	}
}

func TestPartsHelpersCoverage(t *testing.T) {
	if MustMarshalParts(nil) != "[]" {
		t.Fatal("empty parts must marshal to []")
	}
	encoded := MustMarshalParts([]AgentMessagePart{{Idx: 0, Type: AgentPartTypeText, Content: "x"}})
	if encoded == "[]" || encoded == "" {
		t.Fatalf("encoded = %q", encoded)
	}
	if got := UnrollParts(""); len(got) != 0 {
		t.Fatalf("empty raw = %+v", got)
	}
	if got := UnrollParts("{bad"); len(got) != 0 {
		t.Fatalf("bad raw = %+v", got)
	}
	if got := UnrollParts("null"); len(got) != 0 {
		t.Fatalf("null raw = %+v", got)
	}
	thinking := ThinkingPrefix + "secret"
	unrolled := UnrollParts(MustMarshalParts([]AgentMessagePart{
		{Idx: 0, Type: AgentPartTypeText, Content: thinking},
		{Idx: 1, Type: AgentPartTypeText, Content: "answer"},
	}))
	if len(unrolled) != 1 || unrolled[0].Content != "answer" || unrolled[0].Idx != 0 {
		t.Fatalf("thinking not stripped: %+v", unrolled)
	}
	blanked := BlankThinkingParts([]AgentMessagePart{
		{Type: AgentPartTypeText, Content: thinking},
		{Type: AgentPartTypeText, Content: "keep"},
	})
	if blanked[0].Content != "" || blanked[0].Idx != 0 || blanked[1].Idx != 1 {
		t.Fatalf("blanked = %+v", blanked)
	}
	if got := ContentOfParts([]AgentMessagePart{{Type: AgentPartTypeText, Content: "a"}, {Type: AgentPartTypeToolCall, Content: "b"}}); got != "a" {
		t.Fatalf("content = %q", got)
	}
	if IsEmptyRound([]AgentMessagePart{{Type: AgentPartTypeToolCall}}) {
		t.Fatal("tool call round must not be empty")
	}
	if !IsEmptyRound([]AgentMessagePart{{Type: AgentPartTypeText, Content: "  "}}) {
		t.Fatal("whitespace-only round must be empty")
	}
	if IsThinkingPart(AgentMessagePart{Type: AgentPartTypeToolCall, Content: ThinkingPrefix}) {
		t.Fatal("non-text part must not be thinking")
	}
	long := strings.Repeat("x", MaxToolOutputRunes+10)
	truncated := TruncateToolOutput(long)
	if !strings.HasSuffix(truncated, "(truncated)") || len([]rune(truncated)) <= MaxToolOutputRunes {
		t.Fatalf("truncate = %d runes", len([]rune(truncated)))
	}
	if TruncateToolOutput("short") != "short" {
		t.Fatal("short output changed")
	}
}

// ---------- broker.go ----------

func TestBrokerPublishSubscribeAndReplay(t *testing.T) {
	b := NewBroker()
	b.Publish(Transient(AgentEventUsage, "c1", map[string]int{"n": 1}))
	b.Publish(Persistent(AgentEventMessageNew, "c1", 1, map[string]int{"n": 2}))
	b.Publish(Persistent(AgentEventMessageNew, "c1", 2, map[string]int{"n": 3}))

	ch, unsub := b.Subscribe()
	var replayed []AgentEnvelope
	for i := 0; i < 2; i++ { // only persistent frames are replayed
		select {
		case env := <-ch:
			replayed = append(replayed, env)
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for replay")
		}
	}
	if *replayed[0].Seq != 1 || *replayed[1].Seq != 2 {
		t.Fatalf("replay = %+v", replayed)
	}
	select {
	case env := <-ch:
		t.Fatalf("unexpected extra replay frame %+v", env)
	default:
	}

	b.Publish(Transient(AgentEventUsage, "c1", map[string]int{"n": 4}))
	select {
	case env := <-ch:
		if env.Type != AgentEventUsage {
			t.Fatalf("live frame = %+v", env)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for live frame")
	}
	unsub()
	unsub() // idempotent
	if _, ok := <-ch; ok {
		t.Fatal("channel must be closed after unsubscribe")
	}
}

func TestBrokerRingWrapsAndKeepsOrder(t *testing.T) {
	b := NewBroker()
	const total = BrokerRingSize + 44
	for i := 0; i < total; i++ {
		b.Publish(Persistent(AgentEventMessageNew, "c1", int64(i+1), map[string]int{"i": i}))
	}
	ch, unsub := b.Subscribe()
	defer unsub()
	for want := int64(total - BrokerRingSize + 1); want <= total; want++ {
		select {
		case env := <-ch:
			if env.Seq == nil || *env.Seq != want {
				t.Fatalf("seq = %v, want %d", env.Seq, want)
			}
		case <-time.After(time.Second):
			t.Fatalf("timed out at seq %d", want)
		}
	}
}

func TestBrokerCloseIsIdempotent(t *testing.T) {
	b := NewBroker()
	ch, _ := b.Subscribe()
	b.Close()
	b.Close()
	if _, ok := <-ch; ok {
		t.Fatal("close must close subscriber channels")
	}
	b.Publish(Transient(AgentEventUsage, "c", nil)) // must not panic after close
	late, unsub := b.Subscribe()
	defer unsub()
	if _, ok := <-late; ok {
		t.Fatal("subscribe after close must yield a closed channel")
	}
}

func TestBrokerConcurrentPublishSubscribe(t *testing.T) {
	b := NewBroker()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				b.Publish(Persistent(AgentEventMessageNew, "c", int64(n*100+j), nil))
				ch, unsub := b.Subscribe()
				select {
				case <-ch:
				default:
				}
				unsub()
			}
		}(i)
	}
	wg.Wait()
	b.Close()
}

// ---------- questionregistry.go ----------

func TestQuestionRegistryLifecycle(t *testing.T) {
	r := NewQuestionRegistry()
	now := time.Unix(100, 0)
	r.SetClock(func() time.Time { return now })

	q := &PendingQuestion{QuestionID: "q1", ConvID: "c1", UserID: "u1", ExpiresAt: now.Add(time.Minute)}
	r.Register(q)
	if r.PendingCount() != 1 {
		t.Fatalf("pending = %d", r.PendingCount())
	}
	// Same ID rewrites a pending entry.
	r.Register(&PendingQuestion{QuestionID: "q1", ConvID: "c1", UserID: "u1", ExpiresAt: now.Add(time.Minute)})
	if r.PendingCount() != 1 {
		t.Fatalf("pending after rewrite = %d", r.PendingCount())
	}
	if _, ok := r.Get("q1"); !ok {
		t.Fatal("Get after register")
	}

	if _, err := r.Take("q1", "c1", "other-user"); !errors.Is(err, ErrQuestionExpired) {
		t.Fatalf("owner mismatch err = %v", err)
	}
	got, err := r.Take("q1", "c1", "u1")
	if err != nil || got != nil && got.State != QuestionStateAnswering {
		t.Fatalf("Take = %+v, %v", got, err)
	}
	if _, err := r.Take("q1", "c1", "u1"); !errors.Is(err, ErrQuestionExpired) {
		t.Fatalf("second Take err = %v", err)
	}
	// A replay must not downgrade an answering entry.
	r.Register(&PendingQuestion{QuestionID: "q1", ConvID: "c1", UserID: "u1"})
	if cur, _ := r.Get("q1"); cur.State != QuestionStateAnswering {
		t.Fatalf("state downgraded to %q", cur.State)
	}
	r.Restore(got)
	if cur, _ := r.Get("q1"); cur.State != QuestionStatePending {
		t.Fatalf("restore state = %q", cur.State)
	}
	// Restore with a different pointer is a no-op.
	r.Restore(&PendingQuestion{QuestionID: "q1"})
	if cur, _ := r.Get("q1"); cur.State != QuestionStatePending {
		t.Fatalf("foreign restore changed state to %q", cur.State)
	}

	r.Resolve("q1")
	if _, ok := r.Get("q1"); ok {
		t.Fatal("Resolve must delete")
	}
	if _, err := r.Take("q1", "c1", "u1"); !errors.Is(err, ErrQuestionExpired) {
		t.Fatalf("Take after resolve err = %v", err)
	}
}

func TestQuestionRegistryExpiryClock(t *testing.T) {
	r := NewQuestionRegistry()
	now := time.Unix(1000, 0)
	r.SetClock(func() time.Time { return now })
	r.Register(&PendingQuestion{QuestionID: "q1", ConvID: "c1", UserID: "u1", ExpiresAt: now.Add(time.Second)})
	now = now.Add(2 * time.Second)
	if _, err := r.Take("q1", "c1", "u1"); !errors.Is(err, ErrQuestionExpired) {
		t.Fatalf("expired Take err = %v", err)
	}
	if _, ok := r.Get("q1"); ok {
		t.Fatal("expired question must be dropped")
	}

	// Zero expiry never expires.
	r.Register(&PendingQuestion{QuestionID: "q2", ConvID: "c1", UserID: "u1"})
	if _, err := r.Take("q2", "c1", "u1"); err != nil {
		t.Fatalf("zero-expiry Take: %v", err)
	}
}

func TestQuestionRegistryClearAndNilSafety(t *testing.T) {
	r := NewQuestionRegistry()
	r.Register(&PendingQuestion{QuestionID: "a", ConvID: "s1", MessageID: "m1"})
	r.Register(&PendingQuestion{QuestionID: "b", ConvID: "s1", MessageID: "m2"})
	r.Register(&PendingQuestion{QuestionID: "c", ConvID: "s2", MessageID: "m2"})
	r.ClearMessage("m2")
	if _, ok := r.Get("b"); ok {
		t.Fatal("ClearMessage left b")
	}
	if _, ok := r.Get("c"); ok {
		t.Fatal("ClearMessage left c")
	}
	if _, ok := r.Get("a"); !ok {
		t.Fatal("ClearMessage removed unrelated a")
	}
	r.ClearSession("s1")
	if _, ok := r.Get("a"); ok {
		t.Fatal("ClearSession left a")
	}

	// Invalid registrations are ignored.
	r.Register(nil)
	r.Register(&PendingQuestion{})
	r.ClearMessage("")

	var nilReg *QuestionRegistry
	nilReg.Register(&PendingQuestion{QuestionID: "x"})
	if nilReg.PendingCount() != 0 {
		t.Fatal("nil registry pending")
	}
	if _, err := nilReg.Take("x", "c", "u"); !errors.Is(err, ErrQuestionExpired) {
		t.Fatalf("nil Take err = %v", err)
	}
	if _, ok := nilReg.Get("x"); ok {
		t.Fatal("nil Get")
	}
	nilReg.Resolve("x")
	nilReg.ClearSession("s")
	nilReg.ClearMessage("m")
	nilReg.Restore(&PendingQuestion{QuestionID: "x"})
	nilReg.SetClock(time.Now)
}
