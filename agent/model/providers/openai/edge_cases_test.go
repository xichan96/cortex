package openai

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/xichan96/cortex/agent/model"
)

type extraRoundTripper func(*http.Request) (*http.Response, error)

func (f extraRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type extraErrorReader struct {
	prefix []byte
	err    error
	done   bool
}

func (r *extraErrorReader) Read(p []byte) (int, error) {
	if r.done {
		return 0, r.err
	}
	r.done = true
	return copy(p, r.prefix), nil
}

func doneSSE() string {
	return sseData(`{"id":"c1","model":"m","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`) + sseData("[DONE]")
}

func TestExtraCompatibleDefaults(t *testing.T) {
	p := NewCompatible(CompatibleOptions{}, Config{})
	if p.ID() != "openai" {
		t.Fatalf("id = %q", p.ID())
	}
	if p.baseURL != DefaultBaseURL {
		t.Fatalf("baseURL = %q", p.baseURL)
	}
	if len(p.Models()) == 0 {
		t.Fatal("builtin models missing")
	}

	p = NewCompatible(CompatibleOptions{ID: "gateway", DefaultBaseURL: "http://gw/", Models: []model.Model{}}, Config{BaseURL: " http://custom/ "})
	if p.ID() != "gateway" || p.baseURL != "http://custom" {
		t.Fatalf("id=%q base=%q", p.ID(), p.baseURL)
	}
	if len(p.Models()) != 0 {
		t.Fatalf("models = %+v", p.Models())
	}
}

func TestExtraStreamValidation(t *testing.T) {
	p := New(Config{})
	if _, err := p.Stream(context.Background(), nil); err == nil {
		t.Fatal("nil request accepted")
	}
	if _, err := p.Stream(context.Background(), &model.Request{}); err == nil {
		t.Fatal("nil model accepted")
	}
	if _, err := p.Stream(context.Background(), &model.Request{Model: &model.Model{}}); err == nil {
		t.Fatal("empty model id accepted")
	}
}

func TestExtraRequestConversionBranches(t *testing.T) {
	var body map[string]any
	provider, _ := testProvider(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		_, _ = io.WriteString(w, doneSSE())
	})
	m := catalogModel(t, "o3")
	req := &model.Request{
		Model: m,
		System: []model.ContentBlock{
			{Type: model.ContentText, Text: "sys"},
			{Type: model.ContentImage, Image: &model.ImageContent{URL: "ignored"}},
		},
		Messages: []model.Message{
			{Role: model.RoleSystem, Content: []model.ContentBlock{
				{Type: model.ContentText, Text: "from message"},
				{Type: model.ContentText, Text: ""},
			}},
			{Role: model.RoleUser, Content: []model.ContentBlock{
				{Type: model.ContentText, Text: ""},
				{Type: model.ContentImage, Image: nil},
				{Type: model.ContentImage, Image: &model.ImageContent{}},
			}},
			{Role: model.RoleUser, Content: []model.ContentBlock{
				{Type: model.ContentText, Text: "text"},
				{Type: model.ContentImage, Image: &model.ImageContent{URL: "https://example.com/i.png"}},
				{Type: model.ContentImage, Image: &model.ImageContent{Data: "aGk="}},
			}},
			{Role: model.RoleAssistant, Content: []model.ContentBlock{
				{Type: model.ContentToolCall, ToolCall: nil},
				{Type: model.ContentToolCall, ToolCall: &model.ToolCall{Name: "no-id"}},
				{Type: model.ContentToolCall, ToolCall: &model.ToolCall{ID: "c1", Name: "Echo"}},
			}},
			{Role: model.RoleAssistant, Content: []model.ContentBlock{{Type: model.ContentText, Text: ""}}},
			{Role: model.RoleTool, Content: []model.ContentBlock{
				{Type: model.ContentText, Text: "not a result"},
				{Type: model.ContentToolResult, ToolResult: nil},
				{Type: model.ContentToolResult, ToolResult: &model.ToolResult{ToolCallID: "c1", Text: ""}},
			}},
			{Role: model.Role("mystery"), Content: []model.ContentBlock{{Type: model.ContentText, Text: "fallback"}}},
		},
		Tools: []model.ToolDeclaration{
			{Name: " "},
			{Name: "Echo", Parameters: nil},
			{Name: "Bad", Parameters: json.RawMessage(`[1]`)},
			{Name: "Bare", Parameters: json.RawMessage(`{"properties":{}}`)},
		},
		Thinking:       model.ThinkingMax,
		MaxTokens:      10,
		Temperature:    nil,
		CacheRetention: model.CacheRetentionNone,
	}
	stream, err := provider.Stream(context.Background(), req)
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	collectEvents(t, stream)

	if _, ok := body["max_completion_tokens"]; !ok {
		t.Fatalf("o-series must use max_completion_tokens: %+v", body)
	}
	if _, ok := body["max_tokens"]; ok {
		t.Fatalf("o-series must omit max_tokens: %+v", body)
	}
	if body["reasoning_effort"] != "high" {
		t.Fatalf("reasoning_effort = %v", body["reasoning_effort"])
	}
	messages := body["messages"].([]any)
	// system + image user + assistant tool call + tool + fallback user
	if len(messages) != 5 {
		t.Fatalf("messages = %+v", messages)
	}
	if messages[0].(map[string]any)["content"] != "sys\nfrom message" {
		t.Fatalf("system = %+v", messages[0])
	}
	if messages[1].(map[string]any)["content"].([]any)[1].(map[string]any)["image_url"].(map[string]any)["url"] != "https://example.com/i.png" {
		t.Fatalf("image url message = %+v", messages[1])
	}
	if !strings.HasPrefix(messages[1].(map[string]any)["content"].([]any)[2].(map[string]any)["image_url"].(map[string]any)["url"].(string), "data:image/png;base64,") {
		t.Fatalf("data image = %+v", messages[1])
	}
	assistant := messages[2].(map[string]any)
	calls := assistant["tool_calls"].([]any)
	if len(calls) != 1 || calls[0].(map[string]any)["id"] != "c1" {
		t.Fatalf("tool calls = %+v", calls)
	}
	if calls[0].(map[string]any)["function"].(map[string]any)["arguments"] != "{}" {
		t.Fatalf("empty arguments = %+v", calls[0])
	}
	if messages[4].(map[string]any)["content"] != "fallback" {
		t.Fatalf("unknown role = %+v", messages[4])
	}
	tools := body["tools"].([]any)
	if len(tools) != 3 {
		t.Fatalf("tools = %+v", tools)
	}
	for _, raw := range tools {
		tool := raw.(map[string]any)
		schema := tool["function"].(map[string]any)["parameters"].(map[string]any)
		if schema["type"] != "object" || schema["properties"] == nil {
			t.Fatalf("tool schema = %+v", schema)
		}
	}
}

func TestExtraRequestOmitsMaxTokensWhenUnknown(t *testing.T) {
	var body map[string]any
	provider, _ := testProvider(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		_, _ = io.WriteString(w, doneSSE())
	})
	m := catalogModel(t, "gpt-4o")
	m.MaxTokens = 0
	stream, err := provider.Stream(context.Background(), &model.Request{Model: m})
	if err != nil {
		t.Fatal(err)
	}
	collectEvents(t, stream)
	if _, ok := body["max_tokens"]; ok {
		t.Fatalf("max_tokens present: %+v", body)
	}
	if _, ok := body["max_completion_tokens"]; ok {
		t.Fatalf("max_completion_tokens present: %+v", body)
	}
}

func TestExtraHelperMappings(t *testing.T) {
	if !usesMaxCompletionTokens("o3") || usesMaxCompletionTokens("o0") ||
		usesMaxCompletionTokens("o") || usesMaxCompletionTokens("gpt-4o") {
		t.Fatal("usesMaxCompletionTokens")
	}
	effort := map[model.ThinkingLevel]string{
		model.ThinkingMinimal: "low",
		model.ThinkingLow:     "low",
		model.ThinkingMedium:  "medium",
		model.ThinkingHigh:    "high",
		model.ThinkingXHigh:   "high",
		model.ThinkingMax:     "high",
		model.ThinkingOff:     "",
		"custom":              "",
	}
	for level, want := range effort {
		if got := mapReasoningEffort(level); got != want {
			t.Errorf("mapReasoningEffort(%q) = %q, want %q", level, got, want)
		}
	}

	reasons := map[string]model.StopReason{
		"stop":           model.StopReasonStop,
		"end":            model.StopReasonStop,
		"length":         model.StopReasonLength,
		"tool_calls":     model.StopReasonToolUse,
		"function_call":  model.StopReasonToolUse,
		"content_filter": model.StopReasonError,
		"network_error":  model.StopReasonError,
		"mystery":        model.StopReasonStop,
	}
	for raw, want := range reasons {
		got, _ := mapFinishReason(raw)
		if got != want {
			t.Errorf("mapFinishReason(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestExtraSSEParsingEdges(t *testing.T) {
	sse := ": keep-alive\n" +
		"event: message\n" +
		"id: 9\n" +
		"retry: 5\n" +
		sseData(`{"id":"c1","model":"m1","choices":[{"index":0,"delta":{"reasoning":"think","content":""}}]}`) +
		sseData(`{"id":"c1","model":"m1","choices":[{"index":0,"delta":{"reasoning_content":"deep"}}]}`) +
		sseData(`{"id":"c1","model":"m1","choices":[{"index":0,"delta":{"content":"hi"}}]}`) +
		sseData(`{"id":"c1","model":"m1","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5,"prompt_cache_hit_tokens":1,"completion_tokens_details":{"reasoning_tokens":1}}}`) +
		sseData("not json")
	provider, _ := testProvider(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, sse)
	})
	stream, err := provider.Stream(context.Background(), &model.Request{Model: catalogModel(t, "gpt-4o")})
	if err != nil {
		t.Fatal(err)
	}
	events := collectEvents(t, stream)
	if last := events[len(events)-1]; last.Type != model.StreamError || last.Err.Code != "stream_decode_error" {
		t.Fatalf("last = %+v", last)
	}
	msg, _ := stream.Result()
	if msg.Text() != "hi" || len(msg.Content) != 2 || msg.Content[0].Thinking != "thinkdeep" {
		t.Fatalf("content = %+v", msg.Content)
	}
	if msg.Usage.CacheRead != 1 || msg.Usage.Reasoning != 1 || msg.Usage.TotalTokens != 5 {
		t.Fatalf("usage = %+v", msg.Usage)
	}
}

func TestExtraToolCallDeltaFillAndClose(t *testing.T) {
	sse := sseData(`{"id":"c1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"function":{"arguments":"{\"a\":"}}]}}]}`) +
		sseData(`{"id":"c1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"id":"call-1","function":{"name":"Echo"}}]}}]}`) +
		sseData(`{"id":"c1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"1}"}}]}}]}`) +
		sseData(`{"id":"c1","model":"m","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`) +
		sseData("[DONE]")
	provider, _ := testProvider(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, sse)
	})
	stream, err := provider.Stream(context.Background(), &model.Request{Model: catalogModel(t, "gpt-4o")})
	if err != nil {
		t.Fatal(err)
	}
	events := collectEvents(t, stream)
	if err := model.ValidateSequence(events); err != nil {
		t.Fatalf("sequence: %v", err)
	}
	msg, _ := stream.Result()
	calls := msg.ToolCalls()
	if len(calls) != 1 || calls[0].ID != "call-1" || calls[0].Name != "Echo" || calls[0].Arguments["a"] != float64(1) {
		t.Fatalf("call = %+v", calls)
	}
	if msg.StopReason != model.StopReasonToolUse {
		t.Fatalf("stop = %q", msg.StopReason)
	}
}

func TestExtraIncompleteStreamAndTransportErrors(t *testing.T) {
	provider, _ := testProvider(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, sseData(`{"id":"c1","model":"m","choices":[{"index":0,"delta":{"content":"partial"}}]}`))
	})
	stream, err := provider.Stream(context.Background(), &model.Request{Model: catalogModel(t, "gpt-4o")})
	if err != nil {
		t.Fatal(err)
	}
	events := collectEvents(t, stream)
	if last := events[len(events)-1]; last.Err == nil || last.Err.Code != "stream_incomplete" {
		t.Fatalf("incomplete = %+v", last)
	}

	transport := New(Config{
		BaseURL: "http://x.invalid",
		HTTPClient: &http.Client{Transport: extraRoundTripper(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("dial boom")
		})},
		Retry: &model.TransportRetryPolicy{MaxRetries: 0},
	})
	stream, err = transport.Stream(context.Background(), &model.Request{Model: catalogModel(t, "gpt-4o")})
	if err != nil {
		t.Fatal(err)
	}
	events = collectEvents(t, stream)
	if last := events[len(events)-1]; last.Err == nil || last.Err.Code != "transport_error" || !last.Err.Retryable {
		t.Fatalf("transport = %+v", last.Err)
	}

	reader := New(Config{
		BaseURL: "http://x.invalid",
		HTTPClient: &http.Client{Transport: extraRoundTripper(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Header: http.Header{},
				Body: io.NopCloser(&extraErrorReader{prefix: []byte("data: {}\n\n"), err: errors.New("read boom")})}, nil
		})},
		Retry: &model.TransportRetryPolicy{MaxRetries: 0},
	})
	stream, err = reader.Stream(context.Background(), &model.Request{Model: catalogModel(t, "gpt-4o")})
	if err != nil {
		t.Fatal(err)
	}
	events = collectEvents(t, stream)
	if last := events[len(events)-1]; last.Err == nil || last.Err.Code != "stream_read_error" {
		t.Fatalf("read = %+v", last.Err)
	}

	badURL := New(Config{BaseURL: "://bad", Retry: &model.TransportRetryPolicy{MaxRetries: 0}})
	stream, err = badURL.Stream(context.Background(), &model.Request{Model: catalogModel(t, "gpt-4o")})
	if err != nil {
		t.Fatal(err)
	}
	events = collectEvents(t, stream)
	if last := events[len(events)-1]; last.Err == nil || last.Err.Code != "request_error" {
		t.Fatalf("request error = %+v", last.Err)
	}
}

func TestExtraErrorPayloadShapes(t *testing.T) {
	if info := errorFromRaw(nil); info.Code != "stream_error" {
		t.Fatalf("nil raw = %+v", info)
	}
	if info := errorFromRaw(json.RawMessage(`"plain failure"`)); info.Code != "stream_error" || info.Message != "plain failure" {
		t.Fatalf("string raw = %+v", info)
	}
	info := errorFromRaw(json.RawMessage(`{"message":"m","type":"overloaded_error","code":429}`))
	if info.Code != "429" || !info.Retryable {
		t.Fatalf("payload = %+v", info)
	}
	info = errorFromRaw(json.RawMessage(`{"foo":1}`))
	if info.Code != "stream_error" || !strings.Contains(info.Message, "foo") {
		t.Fatalf("bare payload = %+v", info)
	}
	// Code is only surfaced when the payload also carries a message or type.
	if info := errorFromRaw(json.RawMessage(`{"code":true}`)); info.Code != "stream_error" {
		t.Fatalf("orphan code = %+v", info)
	}
	if info := errorFromRaw(json.RawMessage(`{"message":"m","code":true}`)); info.Code != "true" {
		t.Fatalf("bool code = %+v", info)
	}
	if info := errorFromRaw(json.RawMessage(`{"message":"m","code":{"a":1}}`)); info.Code != `{"a":1}` {
		t.Fatalf("object code = %+v", info)
	}
	if info := errorFromRaw(json.RawMessage(`{"message":"m","code":"x"}`)); info.Code != "x" {
		t.Fatalf("string code = %+v", info)
	}

	resp := &http.Response{StatusCode: 418, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("plain teapot"))}
	httpInfo := parseHTTPError(resp)
	if httpInfo.Code != "http_418" || httpInfo.Message != "plain teapot" {
		t.Fatalf("plain http = %+v", httpInfo)
	}
	resp = &http.Response{StatusCode: 500, Header: http.Header{},
		Body: io.NopCloser(strings.NewReader(`{"error":{"message":"boom"}}`))}
	httpInfo = parseHTTPError(resp)
	if httpInfo.Message != "boom" || httpInfo.Code != "stream_error" {
		t.Fatalf("json http = %+v", httpInfo)
	}
	resp = &http.Response{StatusCode: 502, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}
	if info := parseHTTPError(resp); info.Message != http.StatusText(502) {
		t.Fatalf("empty http = %+v", info)
	}
}

func TestExtraDirectStreamBranches(t *testing.T) {
	m := catalogModel(t, "gpt-4o")
	newBare := func() *stream {
		return newStream(context.Background(), func() {}, New(Config{}), &model.Request{Model: m, Thinking: model.ThinkingLow}, nil)
	}

	// closeToolCalls fills a nil ToolCall and is idempotent.
	s := newBare()
	s.appendToolCall(wireToolCallDelta{})
	idx := s.toolOrder[0]
	s.content[s.tools[idx].blockIndex].ToolCall = nil
	s.closeToolCalls()
	if s.content[s.tools[idx].blockIndex].ToolCall == nil {
		t.Fatal("nil tool call not restored")
	}
	s.closeToolCalls()
	// A delta after close is ignored.
	var afterClose wireToolCallDelta
	afterClose.Function.Arguments = "{}"
	s.appendToolCall(afterClose)

	// applyUsage branch variants.
	s.applyUsage(wireUsage{PromptTokens: 1, CompletionTokens: 2, TotalTokens: 0})
	if s.usage().TotalTokens != 3 {
		t.Fatalf("derived total = %d", s.usage().TotalTokens)
	}
	s.applyUsage(wireUsage{PromptTokensDetails: &struct {
		CachedTokens int `json:"cached_tokens"`
	}{CachedTokens: 5}})
	if s.usage().CacheRead != 5 {
		t.Fatalf("cached = %d", s.usage().CacheRead)
	}
	s.applyUsage(wireUsage{CompletionTokensDetails: &struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	}{ReasoningTokens: 7}})
	if s.usage().Reasoning != 7 {
		t.Fatalf("reasoning = %d", s.usage().Reasoning)
	}

	// finish with a recorded finish error fails instead of completing.
	f := newBare()
	f.finishError = "blocked"
	f.finish()
	if !f.terminal || f.result == nil || f.result.StopReason != model.StopReasonError {
		t.Fatalf("finish error result = %+v", f.result)
	}
	f.finish()                                // already terminal
	f.fail(&model.StreamErrorInfo{Code: "x"}) // already terminal

	// errorMessage with a nil request.
	noReq := newStream(context.Background(), func() {}, New(Config{}), nil, nil)
	if msg := noReq.errorMessage(); msg.Model != "" {
		t.Fatalf("error message = %+v", msg)
	}
	noReq.usage()

	// transportError / contextError.
	if info := newBare().transportError(errors.New("dial")); info.Code != "transport_error" {
		t.Fatalf("transport = %+v", info)
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	canceledStream := newStream(canceled, func() {}, New(Config{}), &model.Request{Model: m}, nil)
	if info := canceledStream.transportError(errors.New("x")); info.Code != "aborted" {
		t.Fatalf("canceled transport = %+v", info)
	}

	// handlePayload timeout variants: empty payload and [DONE].
	d := newBare()
	if !d.handlePayload("") {
		t.Fatal("empty payload should continue")
	}
	if d.handlePayload("[DONE]") {
		t.Fatal("[DONE] should terminate")
	}
}
