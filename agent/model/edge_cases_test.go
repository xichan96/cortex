package model

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/types"
)

// ---- Small value-type helpers -------------------------------------------

func TestExtraThinkingAndCacheValidity(t *testing.T) {
	levels := AllThinkingLevels()
	if len(levels) != 7 || levels[0] != ThinkingOff || levels[len(levels)-1] != ThinkingMax {
		t.Fatalf("AllThinkingLevels = %v", levels)
	}
	if !ThinkingLevel("").IsValid() || !ThinkingMedium.IsValid() {
		t.Fatal("declared levels must be valid")
	}
	if ThinkingLevel("ultra").IsValid() {
		t.Fatal("unknown level accepted")
	}
	if !CacheRetention("").IsValid() || !CacheRetentionLong.IsValid() {
		t.Fatal("declared retentions must be valid")
	}
	if CacheRetention("forever").IsValid() {
		t.Fatal("unknown retention accepted")
	}
}

func TestExtraStopReasonPredicates(t *testing.T) {
	tests := []struct {
		reason   StopReason
		terminal bool
		isError  bool
	}{
		{"", false, false},
		{StopReasonPending, false, false},
		{StopReasonStop, true, false},
		{StopReasonError, true, true},
		{StopReasonAborted, true, true},
	}
	for _, tc := range tests {
		if got := tc.reason.IsTerminal(); got != tc.terminal {
			t.Errorf("%q IsTerminal = %v", tc.reason, got)
		}
		if got := tc.reason.IsError(); got != tc.isError {
			t.Errorf("%q IsError = %v", tc.reason, got)
		}
	}
}

func TestExtraNilMessageAccessors(t *testing.T) {
	var msg *AssistantMessage
	if msg.Text() != "" || msg.ToolCalls() != nil {
		t.Fatal("nil message accessors must be empty")
	}
}

func TestExtraErrorValues(t *testing.T) {
	var streamErr *StreamErrorInfo
	if streamErr.Error() != "" || streamErr.Unwrap() != nil {
		t.Fatal("nil stream error accessors")
	}
	plain := &StreamErrorInfo{Message: "boom"}
	if plain.Error() != "boom" {
		t.Fatalf("Error = %q", plain.Error())
	}
	withCode := &StreamErrorInfo{Code: "x", Message: "boom", Cause: context.Canceled}
	if withCode.Error() != "x: boom" || !errors.Is(withCode.Unwrap(), context.Canceled) {
		t.Fatalf("coded error = %q / %v", withCode.Error(), withCode.Unwrap())
	}

	var argErr *ToolArgumentError
	if argErr.Error() != "" {
		t.Fatal("nil tool argument error")
	}
	if (&ToolArgumentError{Message: "bad"}).Error() != "bad" {
		t.Fatal("tool argument error message")
	}

	var transportErr *TransportError
	if transportErr.Error() != "" || transportErr.Unwrap() != nil {
		t.Fatal("nil transport error accessors")
	}
	cases := []struct {
		err  *TransportError
		want string
	}{
		{&TransportError{Message: "msg", Err: errors.New("inner"), StatusCode: 500}, "msg"},
		{&TransportError{Err: errors.New("inner")}, "inner"},
		{&TransportError{StatusCode: 503}, "transport error: HTTP 503"},
		{&TransportError{}, "transport error"},
	}
	for _, tc := range cases {
		if got := tc.err.Error(); got != tc.want {
			t.Errorf("Error = %q, want %q", got, tc.want)
		}
	}
}

// ---- Engine adapter edges -----------------------------------------------

type engineErrProvider struct {
	id     string
	models []Model
	err    error
}

func (p engineErrProvider) ID() string      { return p.id }
func (p engineErrProvider) Models() []Model { return p.models }
func (p engineErrProvider) Stream(context.Context, *Request) (Stream, error) {
	return nil, p.err
}

type chanSchemaTool struct{}

func (chanSchemaTool) Name() string        { return "chan" }
func (chanSchemaTool) Description() string { return "bad schema" }
func (chanSchemaTool) Schema() map[string]interface{} {
	return map[string]interface{}{"x": make(chan int)}
}
func (chanSchemaTool) Execute(context.Context, map[string]interface{}) (interface{}, error) {
	return nil, nil
}
func (chanSchemaTool) Metadata() types.ToolMetadata { return types.ToolMetadata{} }

func TestExtraNewEngineProviderRejectsNil(t *testing.T) {
	if _, err := NewEngineProvider(nil, nil, EngineOptions{}); err == nil {
		t.Fatal("nil provider accepted")
	}
}

func TestExtraEngineProviderNoModels(t *testing.T) {
	ep, err := NewEngineProvider(engineErrProvider{id: "empty"}, nil, EngineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ep.ChatWithToolsStream(context.Background(), nil, nil); err == nil {
		t.Fatal("provider without models must fail")
	}
	if ep.GetModelName() != "" {
		t.Fatalf("name = %q", ep.GetModelName())
	}
	if md := ep.GetModelMetadata(); md.Name != "" || md.Version != "" {
		t.Fatalf("metadata = %+v", md)
	}
}

func TestExtraEngineProviderChatPath(t *testing.T) {
	m := testModel()
	provider := &fakeProvider{
		id: "fake", models: []Model{m},
		stream: &fakeStream{events: []StreamEvent{
			{Type: StreamTextDelta, Delta: "hi"},
			{Type: StreamDone, Usage: &Usage{Input: 1}},
		}},
	}
	ep, _ := NewEngineProvider(provider, &m, EngineOptions{})
	msg, err := ep.Chat(context.Background(), []types.Message{{Role: "user", Content: "x"}})
	if err != nil || msg.Content != "hi" {
		t.Fatalf("Chat = %+v, %v", msg, err)
	}
	if _, err := ep.ChatStream(context.Background(), nil); err != nil {
		t.Fatalf("ChatStream: %v", err)
	}
}

func TestExtraEngineProviderChatErrorEvent(t *testing.T) {
	m := testModel()
	provider := &fakeProvider{
		id: "fake", models: []Model{m},
		stream: &fakeStream{events: []StreamEvent{
			{Type: StreamError, Err: &StreamErrorInfo{Message: "boom"}},
		}},
	}
	ep, _ := NewEngineProvider(provider, &m, EngineOptions{})
	if _, err := ep.ChatWithTools(context.Background(), nil, nil); err == nil {
		t.Fatal("error event must surface")
	}
}

func TestExtraEngineProviderStreamErrorOpen(t *testing.T) {
	m := testModel()
	ep, _ := NewEngineProvider(engineErrProvider{id: "x", models: []Model{m}, err: errors.New("open failed")}, &m, EngineOptions{})
	if _, err := ep.ChatWithToolsStream(context.Background(), nil, nil); err == nil {
		t.Fatal("stream open error must surface")
	}
}

func TestExtraEngineProviderBuildRequestSchemaError(t *testing.T) {
	m := testModel()
	provider := &fakeProvider{id: "fake", models: []Model{m}, stream: &fakeStream{}}
	ep, _ := NewEngineProvider(provider, &m, EngineOptions{})
	if _, err := ep.ChatWithToolsStream(context.Background(), nil, []types.Tool{chanSchemaTool{}}); err == nil {
		t.Fatal("unmarshalable schema must fail")
	}
}

func TestExtraEngineProviderDoneFallbacks(t *testing.T) {
	m := testModel()
	provider := &fakeProvider{
		id: "fake", models: []Model{m},
		stream: &fakeStream{events: []StreamEvent{{
			Type: StreamDone,
			Message: &AssistantMessage{
				Content: []ContentBlock{
					{Type: ContentText, Text: "from message"},
					{Type: ContentToolCall, ToolCall: &ToolCall{ID: "call-1", Name: "Echo", Arguments: map[string]any{"a": 1}}},
				},
				Usage: Usage{Input: 3, Output: 2, TotalTokens: 5},
			},
		}}},
	}
	ep, _ := NewEngineProvider(provider, &m, EngineOptions{})
	var sawText bool
	var calls []types.ToolCall
	var usage *types.Usage
	for ev := range mustStream(t, ep, context.Background()) {
		switch ev.Type {
		case "chunk":
			sawText = ev.Content == "from message"
		case "tool_calls":
			calls = append(calls, ev.ToolCalls...)
		case "end":
			usage = ev.Usage
		}
	}
	if !sawText || len(calls) != 1 || calls[0].ID != "call-1" || calls[0].Function.Arguments["a"] != 1 {
		t.Fatalf("sawText=%v calls=%+v", sawText, calls)
	}
	if usage == nil || usage.TotalTokens != 5 {
		t.Fatalf("usage = %+v", usage)
	}
}

func TestExtraEngineProviderNoTerminalEvent(t *testing.T) {
	m := testModel()
	provider := &fakeProvider{id: "fake", models: []Model{m}, stream: &fakeStream{}}
	ep, _ := NewEngineProvider(provider, &m, EngineOptions{})
	var end *types.Usage
	for ev := range mustStream(t, ep, context.Background()) {
		if ev.Type == "end" {
			end = ev.Usage
		}
	}
	if end == nil || end.TotalTokens != 0 {
		t.Fatalf("end = %+v", end)
	}
}

func TestExtraEngineProviderCancelledSend(t *testing.T) {
	m := testModel()
	events := make([]StreamEvent, 0, 200)
	for i := 0; i < 200; i++ {
		events = append(events, StreamEvent{Type: StreamTextDelta, Delta: "x"})
	}
	provider := &fakeProvider{id: "fake", models: []Model{m}, stream: &fakeStream{events: events}}
	ep, _ := NewEngineProvider(provider, &m, EngineOptions{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ch, err := ep.ChatWithToolsStream(ctx, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for range ch {
	}
}

func TestExtraEngineProviderCacheRetentionFallbacks(t *testing.T) {
	m := testModel()
	provider := &fakeProvider{id: "fake", models: []Model{m},
		stream: &fakeStream{events: []StreamEvent{{Type: StreamDone}}}}
	ep, _ := NewEngineProvider(provider, &m, EngineOptions{CacheRetention: CacheRetentionLong})
	if _, err := ep.Chat(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if provider.req.CacheRetention != CacheRetentionLong {
		t.Fatalf("retention = %q", provider.req.CacheRetention)
	}

	provider2 := &fakeProvider{id: "fake", models: []Model{m},
		stream: &fakeStream{events: []StreamEvent{{Type: StreamDone}}}}
	ep2, _ := NewEngineProvider(provider2, &m, EngineOptions{})
	ep2.SetPromptCacheOptions(types.PromptCacheOptions{Enabled: false})
	if _, err := ep2.Chat(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if provider2.req.CacheRetention != CacheRetentionNone {
		t.Fatalf("retention = %q", provider2.req.CacheRetention)
	}
	ep2.SetPromptCacheOptions(types.PromptCacheOptions{Enabled: true})
	if _, err := ep2.Chat(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if provider2.req.CacheRetention != CacheRetentionShort {
		t.Fatalf("retention = %q", provider2.req.CacheRetention)
	}
	if opts := ep2.PromptCacheOptions(); !opts.Enabled {
		t.Fatal("PromptCacheOptions did not round-trip")
	}
}

func mustStream(t *testing.T, ep *EngineProvider, ctx context.Context) <-chan types.StreamMessage {
	t.Helper()
	ch, err := ep.ChatWithToolsStream(ctx, []types.Message{{Role: "user", Content: "hi"}}, nil)
	if err != nil {
		t.Fatalf("ChatWithToolsStream: %v", err)
	}
	return ch
}

func TestExtraToModelMessageConversions(t *testing.T) {
	toolMsg := toModelMessage(types.Message{
		Role: "tool", ToolCallID: "call-9", Name: "Read", Content: "file body",
	})
	if toolMsg.Role != RoleTool || toolMsg.Content[0].ToolResult.ToolCallID != "call-9" ||
		toolMsg.Content[0].ToolResult.ToolName != "Read" || toolMsg.Content[0].ToolResult.Text != "file body" {
		t.Fatalf("tool message = %+v", toolMsg)
	}

	msg := toModelMessage(types.Message{
		Role: "weird",
		Parts: []types.MessagePart{
			types.TextPart{Text: "look"},
			types.ImageURLPart{URL: "https://example.com/a.png"},
			types.ImageDataPart{Data: []byte("png"), MIMEType: "image/png"},
			types.TextPart{Text: ""},
		},
		ToolCalls: []types.ToolCall{{ID: "c1", Function: types.ToolFunction{Name: "Echo"}}},
	})
	if msg.Role != RoleUser || len(msg.Content) != 4 {
		t.Fatalf("message = %+v", msg)
	}
	if msg.Content[1].Image.URL != "https://example.com/a.png" {
		t.Fatalf("image url = %+v", msg.Content[1])
	}
	if msg.Content[2].Image.Data != "cG5n" || msg.Content[2].Image.MIMEType != "image/png" {
		t.Fatalf("image data = %+v", msg.Content[2])
	}
	if msg.Content[3].ToolCall.ID != "c1" || msg.Content[3].ToolCall.Arguments == nil {
		t.Fatalf("tool call = %+v", msg.Content[3])
	}

	fallback := toModelMessage(types.Message{Role: "user", Content: "plain"})
	if len(fallback.Content) != 1 || fallback.Content[0].Text != "plain" {
		t.Fatalf("fallback = %+v", fallback)
	}

	call := toTypesToolCallFromCall(ToolCall{ID: "c2", Name: "Echo"})
	if call.ID != "c2" || call.Function.Arguments == nil {
		t.Fatalf("toTypesToolCallFromCall = %+v", call)
	}
}

// ---- Model merge / clone edges ------------------------------------------

func TestExtraMergeThinkingAndClone(t *testing.T) {
	base := Model{ID: "m", Provider: "p", ThinkingLevels: nil}
	merged := Merge(base, Model{
		ThinkingLevels: map[ThinkingLevel]any{
			ThinkingHigh: map[string]any{"budget": 1, "nested": []any{"a", map[string]any{"b": 2}}},
		},
		PromptCache: &PromptCacheSpec{ShortTTLSeconds: 60},
		Headers:     map[string]string{"X": "1"},
		Compat:      []byte(`{"x":1}`),
	})
	levels := merged.ThinkingLevels[ThinkingHigh].(map[string]any)
	if levels["budget"] != 1 {
		t.Fatalf("thinking levels = %+v", levels)
	}
	nested := levels["nested"].([]any)
	if nested[1].(map[string]any)["b"] != 2 {
		t.Fatalf("nested clone = %+v", nested)
	}
	if merged.PromptCache == nil || merged.PromptCache.ShortTTLSeconds != 60 || merged.Headers["X"] != "1" {
		t.Fatalf("merged = %+v", merged)
	}

	// Overriding an existing map keeps the base entries.
	withBase := Merge(Model{ThinkingLevels: map[ThinkingLevel]any{ThinkingLow: 1}}, Model{ThinkingLevels: map[ThinkingLevel]any{ThinkingHigh: 2}})
	if withBase.ThinkingLevels[ThinkingLow] != 1 || withBase.ThinkingLevels[ThinkingHigh] != 2 {
		t.Fatalf("map merge = %+v", withBase.ThinkingLevels)
	}

	if cloneAnyValue(nil) != nil {
		t.Fatal("nil clone")
	}
	if cloneAnyValue("plain") != "plain" {
		t.Fatal("scalar clone")
	}
}

// ---- JSON repair --------------------------------------------------------

func TestExtraRepairJSONBranches(t *testing.T) {
	cases := []string{
		`{"a":"dangling\`,
		`{"a":"A"}`,
		`{"a":"\n\t"}`,
		`{"a":"\q"}`,
		"{\"a\":\"raw\x01control\"}",
		"{\"a\":\"\b\f\n\r\t\"}",
	}
	for _, in := range cases {
		if out := repairJSON(in); out == "" {
			t.Errorf("repairJSON(%q) empty", in)
		}
	}
	// A repaired-but-still-invalid payload returns the repair error.
	if _, err := parseJSONWithRepair("{\"a\":\"x\\"); err == nil {
		t.Fatal("invalid repaired payload accepted")
	}
	if isHexString("00Ea") != true || isHexString("00Gz") != false {
		t.Fatal("isHexString")
	}
	if escapeControlByte('\x01') != `\u0001` || escapeControlByte('\b') != `\b` {
		t.Fatal("escapeControlByte")
	}
	for _, partial := range []string{
		`{"a": truX}`,
		`{"a": fals`,
		`{"a": nul`,
		`{"a": -1e`,
		`{"a": "unterminated`,
	} {
		if got := parsePartialJSON(partial); got == nil {
			t.Errorf("parsePartialJSON(%q) nil", partial)
		}
	}
	if _, err := ParseToolArguments(`[1,2]`); err == nil {
		t.Fatal("non-object arguments accepted")
	}
}

// ---- ValidateSequence exhaustive rejections -----------------------------

func TestExtraValidateSequenceRejections(t *testing.T) {
	start := StreamEvent{Type: StreamStart}
	textStart := StreamEvent{Type: StreamTextStart, Index: 0}
	textEnd := StreamEvent{Type: StreamTextEnd, Index: 0}
	done := DoneEvent(&AssistantMessage{StopReason: StopReasonStop})
	tests := map[string][]StreamEvent{
		"duplicate start":        {start, start, done},
		"text start twice":       {start, textStart, textStart, textEnd, done},
		"thinking before start":  {{Type: StreamThinkingStart}, start, done},
		"thinking twice":         {start, {Type: StreamThinkingStart}, {Type: StreamThinkingStart}, {Type: StreamThinkingEnd, Index: 0}, done},
		"thinking delta no open": {start, {Type: StreamThinkingDelta}, done},
		"thinking end no open":   {start, {Type: StreamThinkingEnd}, done},
		"tool start before":      {{Type: StreamToolStart, Index: 1}, start, done},
		"tool start twice":       {start, {Type: StreamToolStart, Index: 1}, {Type: StreamToolStart, Index: 1}, done},
		"tool delta no start":    {start, {Type: StreamToolDelta, Index: 1}, done},
		"tool end no start":      {start, {Type: StreamToolEnd, Index: 1}, done},
		"terminal with text":     {start, textStart, done},
		"terminal before start":  {done},
		"unknown type":           {start, {Type: StreamEventType("mystery")}, done},
		"toolcall index fallback": {
			start,
			{Type: StreamToolStart, Index: 4},
			{Type: StreamToolDelta, Index: 4, ToolCall: &ToolCallDelta{Index: 4, ArgumentsDelta: `{}`}},
			{Type: StreamToolEnd, Index: 4, ToolCall: &ToolCallDelta{Index: 4}},
			done,
		},
	}
	for name, events := range tests {
		t.Run(name, func(t *testing.T) {
			err := ValidateSequence(events)
			if name == "toolcall index fallback" {
				if err != nil {
					t.Fatalf("valid sequence rejected: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("invalid sequence accepted")
			}
		})
	}
}

// ---- Failure classification ---------------------------------------------

func TestExtraClassifyStatusBranches(t *testing.T) {
	tests := []struct {
		name  string
		err   error
		class FailureClass
	}{
		{"529", &TransportError{StatusCode: 529}, FailureOverloaded},
		{"408", &TransportError{StatusCode: http.StatusRequestTimeout}, FailureTransient},
		{"500 overloaded text", &TransportError{StatusCode: 500, Message: "upstream overloaded"}, FailureOverloaded},
		{"500 generic", &TransportError{StatusCode: 500, Message: "weird"}, FailureTransient},
		{"450 quota", &TransportError{StatusCode: 450, Message: "insufficient_quota"}, FailureQuota},
		{"450 credential", &TransportError{StatusCode: 450, Message: "invalid_api_key"}, FailureCredential},
		{"450 region", &TransportError{StatusCode: 450, Message: "country not supported"}, FailureRegionBlocked},
		{"450 rate", &TransportError{StatusCode: 450, Message: "rate limit"}, FailureRateLimit},
		{"450 overloaded", &TransportError{StatusCode: 450, Message: "overloaded"}, FailureOverloaded},
		{"400 client", &TransportError{StatusCode: 400, Message: "bad"}, FailureClient},
		{"503 plain", &TransportError{StatusCode: 503, Message: "down"}, FailureTransient},
		{"no status plain error", errors.New("dial failed"), FailureNetwork},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			class, _ := Classify(tc.err)
			if class != tc.class {
				t.Fatalf("class = %q, want %q", class, tc.class)
			}
		})
	}
}

// ---- Transport retry helpers --------------------------------------------

func TestExtraTransportRetryHelpers(t *testing.T) {
	now := time.Now()
	policy := TransportRetryPolicy{BaseDelay: 10 * time.Millisecond, MaxDelay: 40 * time.Millisecond}

	if d, err := TransportRetryDelay(nil, -5, now, policy); err != nil || d != 10*time.Millisecond {
		t.Fatalf("negative index delay = %v, %v", d, err)
	}
	if d, err := TransportRetryDelay(nil, 100, now, policy); err != nil || d != 40*time.Millisecond {
		t.Fatalf("capped delay = %v, %v", d, err)
	}
	jitter := policy
	jitter.Jitter = func() float64 { return 2 }
	if d, err := TransportRetryDelay(nil, 0, now, jitter); err != nil || d <= 0 || d > policy.BaseDelay {
		t.Fatalf("clamped jitter delay = %v, %v", d, err)
	}
	jitter.Jitter = func() float64 { return -1 }
	if d, err := TransportRetryDelay(nil, 0, now, jitter); err != nil || d != policy.BaseDelay {
		t.Fatalf("negative jitter delay = %v, %v", d, err)
	}

	headers := http.Header{}
	headers.Set("retry-after-ms", "25")
	if d, err := TransportRetryDelay(NewTransportError(429, headers, "", nil), 0, now, policy); err != nil || d != 25*time.Millisecond {
		t.Fatalf("retry-after-ms = %v, %v", d, err)
	}
	headers.Set("retry-after-ms", "NaN")
	headers.Set("retry-after", "0.5")
	if d, err := TransportRetryDelay(NewTransportError(429, headers, "", nil), 0, now, policy); err != nil || d != 500*time.Millisecond {
		t.Fatalf("retry-after seconds = %v, %v", d, err)
	}
	headers.Set("retry-after", "bogus")
	if d, err := TransportRetryDelay(NewTransportError(429, headers, "", nil), 0, now, policy); err != nil || d != 10*time.Millisecond {
		t.Fatalf("bogus retry-after = %v, %v", d, err)
	}
	at := now.Add(2 * time.Second).UTC().Format(http.TimeFormat)
	headers.Set("retry-after", at)
	capped := policy
	capped.MaxRetryDelay = time.Second
	if _, err := TransportRetryDelay(NewTransportError(429, headers, "", nil), 0, now, capped); !errors.Is(err, ErrRetryDelayTooLong) {
		t.Fatalf("long retry-after err = %v", err)
	}

	if _, ok := floatToDuration(math.NaN(), time.Millisecond); ok {
		t.Fatal("NaN accepted")
	}
	if _, ok := floatToDuration(math.Inf(1), time.Millisecond); ok {
		t.Fatal("Inf accepted")
	}
	if _, ok := floatToDuration(-1, time.Millisecond); ok {
		t.Fatal("negative accepted")
	}
	if got, ok := floatToDuration(math.MaxFloat64, time.Millisecond); !ok || got != math.MaxInt64 {
		t.Fatalf("overflow = %v, %v", got, ok)
	}
	if got, ok := floatToDuration(2, time.Millisecond); !ok || got != 2*time.Millisecond {
		t.Fatalf("normal = %v, %v", got, ok)
	}

	if err := SleepWithContext(context.Background(), 0); err != nil {
		t.Fatalf("zero sleep: %v", err)
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := SleepWithContext(canceled, time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled sleep err = %v", err)
	}
	if err := SleepWithContext(context.Background(), time.Millisecond); err != nil {
		t.Fatalf("sleep: %v", err)
	}

	if DefaultRetryPolicy().MaxRetries != 3 {
		t.Fatal("default retry policy")
	}

	if statusIn(nil, NewTransportError(429, nil, "", nil)) {
		t.Fatal("empty status list matched")
	}
	if statusIn([]int{429}, errors.New("plain")) {
		t.Fatal("non-transport error matched")
	}
	if !statusIn([]int{429}, NewTransportError(429, nil, "", nil)) {
		t.Fatal("status not matched")
	}

	// A non-context sleep failure is returned as-is.
	sleepErr := errors.New("sleep failed")
	_, err := transportAttempt(context.Background(), 3, TransportRetryPolicy{
		MaxRetries: 1, BaseDelay: time.Millisecond, Sleep: func(context.Context, time.Duration) error { return sleepErr },
	})
	if !errors.Is(err, sleepErr) {
		t.Fatalf("sleep error = %v", err)
	}
}

// transportAttempt returns the final attempt count and error from TransportRetry.
func transportAttempt(ctx context.Context, want int, policy TransportRetryPolicy) (int, error) {
	attempt := 0
	err := TransportRetry(ctx, func(context.Context) error {
		attempt++
		return NewTransportError(500, nil, "boom", nil)
	}, policy)
	return attempt, err
}

// ---- File credential store error paths ----------------------------------

func TestExtraFileStoreConstructionErrors(t *testing.T) {
	if _, err := NewFileCredentialStore("   "); err == nil {
		t.Fatal("empty path accepted")
	}
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewFileCredentialStore(filepath.Join(blocker, "auth.json")); err == nil {
		t.Fatal("path below a regular file accepted")
	}
}

func TestExtraFileStoreCanceledContext(t *testing.T) {
	path := filepath.Join(t.TempDir(), "auth.json")
	store, err := NewFileCredentialStore(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := store.Read(ctx, "p"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Read err = %v", err)
	}
	cred := &Credential{Type: CredentialAPIKey, Key: "k"}
	if err := store.Write(ctx, "p", cred); !errors.Is(err, context.Canceled) {
		t.Fatalf("Write err = %v", err)
	}
	if err := store.Delete(ctx, "p"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Delete err = %v", err)
	}
	if _, err := store.List(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("List err = %v", err)
	}
}

func TestExtraFileStoreLoadErrors(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "auth.json")
	store, err := NewFileCredentialStore(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	// Whitespace-only file loads as an empty map.
	if err := os.WriteFile(path, []byte("  \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.List(ctx); err != nil {
		t.Fatalf("whitespace store: %v", err)
	}

	// A stored credential that fails validation surfaces.
	if err := os.WriteFile(path, []byte(`{"p":{"type":"api_key"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.List(ctx); err == nil {
		t.Fatal("invalid stored credential accepted")
	}

	// Reading a directory fails.
	dirPath := filepath.Join(dir, "dir.json")
	if err := os.Mkdir(dirPath, 0o700); err != nil {
		t.Fatal(err)
	}
	dirStore, err := NewFileCredentialStore(dirPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dirStore.Read(ctx, "p"); err == nil {
		t.Fatal("directory store read accepted")
	}

	// A lock path that is a directory cannot be opened for locking.
	lockStore, err := NewFileCredentialStore(filepath.Join(dir, "locked.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(lockStore.path+".lock", 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := lockStore.Read(ctx, "p"); err == nil {
		t.Fatal("directory lock accepted")
	}

	// Corrupt JSON fails every operation that loads.
	corrupt := filepath.Join(dir, "corrupt.json")
	if err := os.WriteFile(corrupt, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	corruptStore, err := NewFileCredentialStore(corrupt)
	if err != nil {
		t.Fatal(err)
	}
	if err := corruptStore.Write(ctx, "p", &Credential{Type: CredentialAPIKey, Key: "k"}); err == nil {
		t.Fatal("write over corrupt store accepted")
	}
	if err := corruptStore.Delete(ctx, "p"); err == nil {
		t.Fatal("delete over corrupt store accepted")
	}
	if _, err := corruptStore.List(ctx); err == nil {
		t.Fatal("list over corrupt store accepted")
	}
}

func TestExtraFileStoreSaveError(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("directory permissions are not enforced the same way on Windows")
	}
	if os.Geteuid() == 0 {
		t.Skip("permissions do not apply to root")
	}
	dir := filepath.Join(t.TempDir(), "store")
	path := filepath.Join(dir, "auth.json")
	store, err := NewFileCredentialStore(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := store.Write(ctx, "p", &Credential{Type: CredentialAPIKey, Key: "k"}); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil { //nolint:gosec // controlled test fixture path/permissions
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) }) //nolint:gosec // controlled test fixture path/permissions
	if err := store.Write(ctx, "p", &Credential{Type: CredentialAPIKey, Key: "k2"}); err == nil {
		t.Fatal("write into a read-only directory succeeded")
	}
}

// ---- Credential resolution expansion ------------------------------------

func TestExtraResolveErrorsAndExpansion(t *testing.T) {
	ctx := context.Background()
	env := func(name string) (string, bool) {
		if name == "TOKEN" {
			return "secret", true
		}
		return "", false
	}

	if _, err := Resolve(ctx, "  ", ResolveOptions{}); err == nil {
		t.Fatal("empty provider accepted")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := Resolve(canceled, "p", ResolveOptions{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled resolve err = %v", err)
	}

	if _, err := Resolve(ctx, "p", ResolveOptions{
		Request: &Credential{Type: CredentialAPIKey, Key: "$MISSING"}, Env: env,
	}); err == nil {
		t.Fatal("missing env reference accepted")
	}
	if _, err := Resolve(ctx, "p", ResolveOptions{
		Request: &Credential{Type: CredentialAPIKey, Env: map[string]string{"A": "$MISSING"}}, Env: env,
	}); err == nil {
		t.Fatal("missing env map reference accepted")
	}
	if _, err := Resolve(ctx, "p", ResolveOptions{
		Request: &Credential{Type: CredentialAPIKey, Key: "$"}, Env: env,
	}); err == nil {
		t.Fatal("empty env reference accepted")
	}
	if _, err := Resolve(ctx, "p", ResolveOptions{
		Request: &Credential{Type: CredentialAPIKey, Key: "!"}, Env: env,
	}); err == nil {
		t.Fatal("empty command accepted")
	}
	if _, err := Resolve(ctx, "p", ResolveOptions{
		Request: &Credential{Type: CredentialAPIKey, Key: "!echo hi"}, Env: env,
	}); err == nil {
		t.Fatal("command accepted without AllowCommands")
	}
	got, err := Resolve(ctx, "p", ResolveOptions{
		Request: &Credential{Type: CredentialAPIKey, Key: "!echo hi"},
		Env:     env, AllowCommands: true,
		Command: func(_ context.Context, command string) (string, error) { return "cmd-" + command, nil },
	})
	if err != nil || got.Key != "cmd-echo hi" {
		t.Fatalf("command expansion = %+v, %v", got, err)
	}
	if runtime.GOOS != "windows" {
		if _, err := Resolve(ctx, "p", ResolveOptions{
			Request: &Credential{Type: CredentialAPIKey, Key: "!exit 1"},
			Env:     env, AllowCommands: true,
		}); err == nil {
			t.Fatal("failing command accepted")
		}
		if _, err := Resolve(ctx, "p", ResolveOptions{
			Request: &Credential{Type: CredentialAPIKey, Key: "!printf ok"},
			Env:     env, AllowCommands: true,
		}); err != nil {
			t.Fatalf("shell command: %v", err)
		}
	}
	got, err = Resolve(ctx, "p", ResolveOptions{
		Request: &Credential{Key: "$TOKEN"}, Env: env,
	})
	if err != nil || got.Key != "secret" {
		t.Fatalf("request env expansion = %+v, %v", got, err)
	}
	if _, err := Resolve(ctx, "p", ResolveOptions{
		Request: &Credential{Type: CredentialAPIKey}, Env: env,
	}); err == nil {
		t.Fatal("invalid request credential accepted")
	}

	store := newMemoryStore()
	store.readErr = errors.New("read failed")
	if _, err := Resolve(ctx, "p", ResolveOptions{Store: store, Env: env}); err == nil {
		t.Fatal("store read error swallowed")
	}
	store.readErr = nil
	store.creds["p"] = Credential{Type: CredentialAPIKey}
	if _, err := Resolve(ctx, "p", ResolveOptions{Store: store, Env: env}); err == nil {
		t.Fatal("invalid stored credential swallowed")
	}

	if _, err := Resolve(ctx, "p", ResolveOptions{Env: env}); !errors.Is(err, ErrNoCredential) {
		t.Fatalf("missing credential err = %v", err)
	}
}

// Silence unused import when build tags change.
var _ = fmt.Sprintf
