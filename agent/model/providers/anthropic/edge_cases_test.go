package anthropic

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

// roundTripperFunc adapts a function to http.RoundTripper.
type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// errorReader fails after yielding prefix.
type errorReader struct {
	prefix []byte
	err    error
	done   bool
}

func (r *errorReader) Read(p []byte) (int, error) {
	if r.done {
		return 0, r.err
	}
	r.done = true
	n := copy(p, r.prefix)
	return n, nil
}

func simpleDoneSSE() string {
	return sseEvent("message_start", `{"type":"message_start","message":{"id":"msg","model":"claude-sonnet-4-5","usage":{"input_tokens":1}}}`) +
		sseEvent("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}`) +
		sseEvent("message_stop", `{"type":"message_stop"}`)
}

func TestExtraStreamValidationErrors(t *testing.T) {
	p := New(Config{})
	if _, err := p.Stream(context.Background(), nil); err == nil {
		t.Fatal("nil request accepted")
	}
	if _, err := p.Stream(context.Background(), &model.Request{}); err == nil {
		t.Fatal("nil model accepted")
	}
	empty := &model.Model{}
	if _, err := p.Stream(context.Background(), &model.Request{Model: empty}); err == nil {
		t.Fatal("empty model id accepted")
	}
}

func TestExtraThinkingBudgets(t *testing.T) {
	cases := map[model.ThinkingLevel]int{
		model.ThinkingMinimal: 1024,
		model.ThinkingLow:     2048,
		model.ThinkingMedium:  8192,
		model.ThinkingHigh:    16384,
		model.ThinkingXHigh:   24576,
		model.ThinkingMax:     32000,
		model.ThinkingOff:     0,
		"custom":              0,
	}
	for level, want := range cases {
		if got := thinkingBudget(level); got != want {
			t.Errorf("thinkingBudget(%q) = %d, want %d", level, got, want)
		}
	}
}

func TestExtraRequestBodyBranches(t *testing.T) {
	var body map[string]any
	provider, _ := testProvider(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, simpleDoneSSE())
	})

	m := sonnetModel(t)
	m.MaxTokens = 1234
	req := &model.Request{
		Model: m,
		System: []model.ContentBlock{
			{Type: model.ContentText, Text: "top"},
			{Type: model.ContentImage, Image: &model.ImageContent{URL: "x"}},
		},
		Messages: []model.Message{
			{Role: model.RoleSystem, Content: []model.ContentBlock{
				{Type: model.ContentText, Text: "from message"},
				{Type: model.ContentText, Text: ""},
			}},
			{Role: model.RoleAssistant, Content: []model.ContentBlock{
				{Type: model.ContentThinking, Redacted: true, ThinkingSignature: "opaque"},
				{Type: model.ContentThinking, Thinking: "plan", ThinkingSignature: "sig"},
				{Type: model.ContentThinking, Thinking: "unsigned"},
				{Type: model.ContentToolCall, ToolCall: nil},
				{Type: model.ContentToolCall, ToolCall: &model.ToolCall{ID: "", Name: "skip"}},
				{Type: model.ContentToolCall, ToolCall: &model.ToolCall{ID: "call-1", Name: "Echo", Arguments: map[string]any{"a": 1}}},
			}},
			{Role: model.RoleUser, Content: []model.ContentBlock{
				{Type: model.ContentThinking, Thinking: "ignored on user"},
				{Type: model.ContentToolCall, ToolCall: &model.ToolCall{ID: "ignored"}},
				{Type: model.ContentToolResult, ToolResult: nil},
				{Type: model.ContentToolResult, ToolResult: &model.ToolResult{ToolCallID: "call-1", Text: "   ", IsError: true}},
				{Type: model.ContentImage, Image: nil},
				{Type: model.ContentImage, Image: &model.ImageContent{Data: "aGk="}},
				{Type: model.ContentImage, Image: &model.ImageContent{URL: "https://example.com/i.png"}},
			}},
			{Role: model.RoleAssistant, Content: []model.ContentBlock{
				{Type: model.ContentToolResult, ToolResult: &model.ToolResult{ToolCallID: "ignored"}},
			}},
		},
		Tools: []model.ToolDeclaration{
			{Name: "  ", Parameters: json.RawMessage(`{"type":"object"}`)},
			{Name: "Echo", Parameters: json.RawMessage(`{"properties":{"a":{"type":"number"}}}`)},
			{Name: "Raw", Parameters: nil},
			{Name: "Bad", Parameters: json.RawMessage(`[1,2]`)},
		},
		CacheRetention: model.CacheRetentionShort,
		MaxTokens:      0,
	}
	stream, err := provider.Stream(context.Background(), req)
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	collectEvents(t, stream)

	if got := body["max_tokens"]; got != float64(1234) {
		t.Fatalf("max_tokens = %v", got)
	}
	system := body["system"].([]any)
	if len(system) != 2 || system[1].(map[string]any)["text"] != "from message" {
		t.Fatalf("system = %+v", system)
	}
	messages := body["messages"].([]any)
	if len(messages) != 2 {
		t.Fatalf("messages = %+v", messages)
	}
	assistantBlocks := messages[0].(map[string]any)["content"].([]any)
	if len(assistantBlocks) != 4 {
		t.Fatalf("assistant blocks = %+v", assistantBlocks)
	}
	if assistantBlocks[0].(map[string]any)["type"] != "redacted_thinking" ||
		assistantBlocks[0].(map[string]any)["data"] != "opaque" {
		t.Fatalf("redacted block = %+v", assistantBlocks[0])
	}
	if assistantBlocks[1].(map[string]any)["type"] != "thinking" ||
		assistantBlocks[1].(map[string]any)["signature"] != "sig" {
		t.Fatalf("thinking block = %+v", assistantBlocks[1])
	}
	if assistantBlocks[2].(map[string]any)["type"] != "text" {
		t.Fatalf("unsigned thinking = %+v", assistantBlocks[2])
	}
	userBlocks := messages[1].(map[string]any)["content"].([]any)
	if len(userBlocks) != 3 {
		t.Fatalf("user blocks = %+v", userBlocks)
	}
	result := userBlocks[0].(map[string]any)
	if result["content"] != toolResultEmptyText || result["is_error"] != true {
		t.Fatalf("tool result = %+v", result)
	}
	if userBlocks[1].(map[string]any)["source"].(map[string]any)["media_type"] != defaultImageMediaType {
		t.Fatalf("default image mime = %+v", userBlocks[1])
	}
	if userBlocks[2].(map[string]any)["source"].(map[string]any)["type"] != "url" {
		t.Fatalf("url image = %+v", userBlocks[2])
	}
	tools := body["tools"].([]any)
	if len(tools) != 3 {
		t.Fatalf("tools = %+v", tools)
	}
	echoSchema := tools[0].(map[string]any)["input_schema"].(map[string]any)
	if echoSchema["type"] != "object" || echoSchema["properties"] == nil {
		t.Fatalf("echo schema = %+v", echoSchema)
	}
	rawSchema := tools[1].(map[string]any)["input_schema"].(map[string]any)
	if rawSchema["type"] != "object" {
		t.Fatalf("raw schema = %+v", rawSchema)
	}
	badSchema := tools[2].(map[string]any)["input_schema"].(map[string]any)
	if badSchema["type"] != "object" || badSchema["properties"] == nil {
		t.Fatalf("bad schema = %+v", badSchema)
	}
	// Short retention marks system and the last tool only (no messages here
	// because the assistant message ends in a tool_use block).
	if system[len(system)-1].(map[string]any)["cache_control"] == nil {
		t.Fatalf("system cache missing: %+v", system)
	}
	if tools[len(tools)-1].(map[string]any)["cache_control"] == nil {
		t.Fatalf("tool cache missing: %+v", tools)
	}
}

func TestExtraRequestDefaultMaxTokensAndThinkingClamp(t *testing.T) {
	var body map[string]any
	provider, _ := testProvider(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, simpleDoneSSE())
	})
	m := sonnetModel(t)
	m.MaxTokens = 0
	stream, err := provider.Stream(context.Background(), &model.Request{
		Model: m, Thinking: model.ThinkingMax, MaxTokens: 3000,
	})
	if err != nil {
		t.Fatal(err)
	}
	collectEvents(t, stream)
	if body["max_tokens"] != float64(3000) {
		t.Fatalf("max_tokens = %v", body["max_tokens"])
	}
	// Reserve 1024 tokens for the answer: 3000 - 1024 = 1976.
	thinking := body["thinking"].(map[string]any)
	if thinking["budget_tokens"] != float64(1976) {
		t.Fatalf("thinking = %+v", thinking)
	}
}

func TestExtraRequestThinkingBelowMinimum(t *testing.T) {
	var body map[string]any
	provider, _ := testProvider(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, simpleDoneSSE())
	})
	stream, err := provider.Stream(context.Background(), &model.Request{
		Model: sonnetModel(t), Thinking: model.ThinkingMinimal, MaxTokens: 1000,
	})
	if err != nil {
		t.Fatal(err)
	}
	collectEvents(t, stream)
	if _, ok := body["thinking"]; ok {
		t.Fatalf("thinking below the 1024 minimum should be omitted: %+v", body["thinking"])
	}
}

func TestExtraSSEParsingEdges(t *testing.T) {
	sse := ": keep-alive\n" +
		"event: ping\n" +
		"data: {\"type\":\"ping\"}\n\n" +
		sseEvent("message_start", `{"type":"message_start","message":{"id":"m","model":"claude-sonnet-4-5","usage":{"input_tokens":1,"cache_creation":{"ephemeral_1h_input_tokens":4},"output_tokens_details":{"thinking_tokens":2}}}}`) +
		sseEvent("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"seed"}}`) +
		sseEvent("content_block_delta", `{"type":"content_block_delta","index":9,"delta":{"type":"text_delta","text":"ignored"}}`) +
		sseEvent("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"ignored"}}`) +
		sseEvent("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{}"}}`) +
		sseEvent("content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"thinking","thinking":""}}`) +
		sseEvent("content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"ignored"}}`) +
		sseEvent("content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"signature_delta","signature":"s"}}`) +
		sseEvent("content_block_start", `{"type":"content_block_start","index":2,"content_block":{"type":"redacted_thinking","data":"opaque"}}`) +
		sseEvent("content_block_start", `{"type":"content_block_start","index":3,"content_block":{"type":"tool_use","id":"t1","name":"Echo","input":{"seed":true}}}`) +
		sseEvent("content_block_start", `{"type":"content_block_start","index":4,"content_block":{"type":"unknown"}}`) +
		sseEvent("content_block_delta", `{"type":"content_block_delta","index":3,"delta":{"type":"input_json_delta","partial_json":""}}`) +
		sseEvent("content_block_stop", `{"type":"content_block_stop","index":99}`) +
		sseEvent("content_block_stop", `{"type":"content_block_stop","index":0}`) +
		sseEvent("content_block_stop", `{"type":"content_block_stop","index":1}`) +
		sseEvent("content_block_stop", `{"type":"content_block_stop","index":2}`) +
		sseEvent("content_block_stop", `{"type":"content_block_stop","index":3}`) +
		sseEvent("content_block_delta", `not json`) +
		sseEvent("message_delta", `{"type":"message_delta","delta":{"stop_reason":"pause_turn"},"usage":{"output_tokens":1}}`) +
		sseEvent("message_stop", `{"type":"message_stop"}`)

	provider, _ := testProvider(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, sse)
	})
	stream, err := provider.Stream(context.Background(), &model.Request{
		Model:    sonnetModel(t),
		Messages: []model.Message{{Role: model.RoleUser, Content: []model.ContentBlock{{Type: model.ContentText, Text: "hi"}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	events := collectEvents(t, stream)
	if last := events[len(events)-1]; last.Type != model.StreamError {
		t.Fatalf("invalid payload should terminate the stream: %+v", last)
	}
	msg, _ := stream.Result()
	if msg == nil || len(msg.Content) < 4 {
		t.Fatalf("result = %+v", msg)
	}
	if msg.Content[0].Text != "seed" {
		t.Fatalf("seed text = %+v", msg.Content[0])
	}
	if msg.Content[1].ThinkingSignature != "s" {
		t.Fatalf("signature = %+v", msg.Content[1])
	}
	if !msg.Content[2].Redacted || msg.Content[2].ThinkingSignature != "opaque" {
		t.Fatalf("redacted = %+v", msg.Content[2])
	}
	if msg.Content[3].ToolCall.Arguments["seed"] != true {
		t.Fatalf("initial input not parsed: %+v", msg.Content[3])
	}
	if msg.Usage.CacheWrite1h != 4 || msg.Usage.Reasoning != 2 {
		t.Fatalf("usage = %+v", msg.Usage)
	}
}

func TestExtraStopReasons(t *testing.T) {
	cases := map[string]model.StopReason{
		"end_turn":      model.StopReasonStop,
		"stop_sequence": model.StopReasonStop,
		"pause_turn":    model.StopReasonStop,
		"max_tokens":    model.StopReasonLength,
		"tool_use":      model.StopReasonToolUse,
		"refusal":       model.StopReasonError,
		"sensitive":     model.StopReasonError,
		"mystery":       model.StopReasonStop,
	}
	for raw, want := range cases {
		if got := mapStopReason(raw); got != want {
			t.Errorf("mapStopReason(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestExtraMessageStopRefusalAndErrorEvents(t *testing.T) {
	sse := sseEvent("message_start", `{"type":"message_start","message":{"id":"m","model":"x","usage":{"input_tokens":1}}}`) +
		sseEvent("message_delta", `{"type":"message_delta","delta":{"stop_reason":"refusal"}}`) +
		sseEvent("message_stop", `{"type":"message_stop"}`)
	provider, _ := testProvider(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, sse)
	})
	stream, err := provider.Stream(context.Background(), &model.Request{Model: sonnetModel(t)})
	if err != nil {
		t.Fatal(err)
	}
	events := collectEvents(t, stream)
	last := events[len(events)-1]
	if last.Type != model.StreamError || last.Err == nil || last.Err.Code != "stop_reason" {
		t.Fatalf("refusal = %+v", last)
	}

	sse = sseEvent("error", `{"type":"error","error":{"type":"rate_limit_error","message":"slow"}}`)
	provider, _ = testProvider(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, sse)
	})
	stream, err = provider.Stream(context.Background(), &model.Request{Model: sonnetModel(t)})
	if err != nil {
		t.Fatal(err)
	}
	events = collectEvents(t, stream)
	last = events[len(events)-1]
	if last.Err == nil || !last.Err.Retryable {
		t.Fatalf("rate limit event = %+v", last.Err)
	}

	sse = sseEvent("error", `{"type":"error","error":{}}`)
	provider, _ = testProvider(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, sse)
	})
	stream, err = provider.Stream(context.Background(), &model.Request{Model: sonnetModel(t)})
	if err != nil {
		t.Fatal(err)
	}
	events = collectEvents(t, stream)
	last = events[len(events)-1]
	if last.Err == nil || last.Err.Code != "stream_error" || !strings.Contains(last.Err.Message, "error") {
		t.Fatalf("empty error event = %+v", last.Err)
	}
}

func TestExtraIncompleteAndStopWithoutMessageStop(t *testing.T) {
	provider, _ := testProvider(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, sseEvent("message_start", `{"type":"message_start","message":{"id":"m","model":"x"}}`))
	})
	stream, err := provider.Stream(context.Background(), &model.Request{Model: sonnetModel(t)})
	if err != nil {
		t.Fatal(err)
	}
	events := collectEvents(t, stream)
	last := events[len(events)-1]
	if last.Type != model.StreamError || last.Err.Code != "stream_incomplete" {
		t.Fatalf("incomplete = %+v", last)
	}

	provider, _ = testProvider(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, sseEvent("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"}}`))
	})
	stream, err = provider.Stream(context.Background(), &model.Request{Model: sonnetModel(t)})
	if err != nil {
		t.Fatal(err)
	}
	events = collectEvents(t, stream)
	if last := events[len(events)-1]; last.Type != model.StreamDone {
		t.Fatalf("stop-without-message_stop = %+v", last)
	}
}

func TestExtraTransportFailureAndScannerError(t *testing.T) {
	provider := New(Config{
		BaseURL: "http://example.invalid",
		HTTPClient: &http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("dial boom")
		})},
		Retry: &model.TransportRetryPolicy{MaxRetries: 0},
	})
	stream, err := provider.Stream(context.Background(), &model.Request{Model: sonnetModel(t)})
	if err != nil {
		t.Fatal(err)
	}
	events := collectEvents(t, stream)
	last := events[len(events)-1]
	if last.Type != model.StreamError || last.Err.Code != "transport_error" || !last.Err.Retryable {
		t.Fatalf("transport error = %+v", last.Err)
	}

	provider = New(Config{
		BaseURL: "http://example.invalid",
		HTTPClient: &http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: 200,
				Body:       io.NopCloser(&errorReader{prefix: []byte("data: {}\n\n"), err: errors.New("read boom")}),
				Header:     http.Header{},
			}, nil
		})},
		Retry: &model.TransportRetryPolicy{MaxRetries: 0},
	})
	stream, err = provider.Stream(context.Background(), &model.Request{Model: sonnetModel(t)})
	if err != nil {
		t.Fatal(err)
	}
	events = collectEvents(t, stream)
	last = events[len(events)-1]
	if last.Type != model.StreamError || last.Err.Code != "stream_read_error" {
		t.Fatalf("read error = %+v", last.Err)
	}
}

func TestExtraParseHTTPErrorBranches(t *testing.T) {
	resp := &http.Response{
		StatusCode: 418,
		Header:     http.Header{},
		Body:       io.NopCloser(strings.NewReader("plain teapot")),
	}
	info := parseHTTPError(resp)
	if info.Code != "http_418" || info.Message != "plain teapot" || info.StatusCode != 418 {
		t.Fatalf("plain http error = %+v", info)
	}
	resp = &http.Response{StatusCode: 500, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}
	info = parseHTTPError(resp)
	if info.Message != http.StatusText(500) {
		t.Fatalf("empty body = %+v", info)
	}
}

func TestExtraDirectStreamHelpers(t *testing.T) {
	m := sonnetModel(t)
	newBare := func() *stream {
		s := newStream(context.Background(), func() {}, New(Config{}), &model.Request{Model: m, Thinking: model.ThinkingLow}, nil)
		return s
	}

	s := newBare()
	_ = s.transportError(errors.New("dial"))
	if s.ctx.Err() != nil {
		t.Fatal("context should be live")
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	sctx := newStream(canceled, func() {}, New(Config{}), &model.Request{Model: m}, nil)
	if info := sctx.transportError(errors.New("x")); info.Code != "aborted" {
		t.Fatalf("canceled transport = %+v", info)
	}
	if info := sctx.contextError(); info.Code != "aborted" || info.Cause == nil {
		t.Fatalf("context error = %+v", info)
	}

	// failStreamError handles plain errors through transportError.
	plain := newBare()
	plain.failStreamError(errors.New("plain"))
	if !plain.terminal {
		t.Fatal("failStreamError did not terminate")
	}

	// finishToolArguments: initial input only, and neither.
	args, argErr := newBare().finishToolArguments(&blockState{initialInput: json.RawMessage(`{"a":1}`)})
	if argErr != nil || args["a"] != float64(1) {
		t.Fatalf("initial input args = %+v, %v", args, argErr)
	}
	args, argErr = newBare().finishToolArguments(&blockState{})
	if argErr != nil || len(args) != 0 {
		t.Fatalf("empty args = %+v, %v", args, argErr)
	}
	parser := model.NewJSONArgsParser()
	parser.Append(`{"b":2}`)
	args, argErr = newBare().finishToolArguments(&blockState{parser: parser})
	if argErr != nil || args["b"] != float64(2) {
		t.Fatalf("parser args = %+v, %v", args, argErr)
	}

	// closeOpenBlocks emits ends in index order for open blocks.
	open := newBare()
	open.blocks[2] = &blockState{kind: blockText, contentIndex: open.appendContent(model.ContentBlock{Type: model.ContentText, Text: "b"})}
	open.blocks[1] = &blockState{kind: blockText, contentIndex: open.appendContent(model.ContentBlock{Type: model.ContentText, Text: "a"})}
	open.closeOpenBlocks()
	if len(open.blocks) != 0 {
		t.Fatalf("open blocks remain: %+v", open.blocks)
	}

	// errorMessage covers the stream-closed-before-start placeholder.
	msg := newBare().errorMessage()
	if msg.StopReason != model.StopReasonAborted || msg.Model != m.ID {
		t.Fatalf("error message = %+v", msg)
	}

	if clonePromptCache(nil) != nil {
		t.Fatal("nil prompt cache clone")
	}
	if modelErrorf("x %d", 1) == nil {
		t.Fatal("modelErrorf")
	}
}

func TestExtraStreamCancelBeforeStart(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	p := New(Config{BaseURL: "http://example.invalid", Retry: &model.TransportRetryPolicy{MaxRetries: 0},
		HTTPClient: &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
			return nil, r.Context().Err()
		})}})
	s, err := p.Stream(ctx, &model.Request{Model: sonnetModel(t)})
	if err != nil {
		t.Fatal(err)
	}
	collectEvents(t, s)
	msg, _ := s.Result()
	if msg == nil || msg.StopReason != model.StopReasonAborted {
		t.Fatalf("result = %+v", msg)
	}
}
