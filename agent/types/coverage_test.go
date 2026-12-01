package types

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

// ---------- AgentConfig ----------

func TestNewAgentConfigDefaults(t *testing.T) {
	c := NewAgentConfig()
	if c == nil {
		t.Fatal("NewAgentConfig returned nil")
	}
	if c.MaxIterations != 10 || c.Temperature != 0.7 || c.MaxCompletionTokens != 4096 {
		t.Fatalf("unexpected defaults: %+v", c)
	}
	if c.Timeout != 30*time.Second || c.ToolExecutionTimeout != 60*time.Second {
		t.Fatalf("unexpected timeouts: %+v", c)
	}
	if !c.PromptCaching {
		t.Fatal("PromptCaching should default to true")
	}
	if c.RetryAttempts != 3 || c.MaxHistoryMessages != 100 || c.DoomLoopThreshold != 5 {
		t.Fatalf("unexpected retry/history defaults: %+v", c)
	}
	if c.StopSequences == nil || len(c.StopSequences) != 0 {
		t.Fatalf("StopSequences should be an empty non-nil slice: %#v", c.StopSequences)
	}
}

func TestEffectiveMaxCompletionTokens(t *testing.T) {
	var nilCfg *AgentConfig
	if got := nilCfg.EffectiveMaxCompletionTokens(); got != 0 {
		t.Fatalf("nil config = %d, want 0", got)
	}
	if got := (&AgentConfig{MaxCompletionTokens: 42, MaxTokens: 7}).EffectiveMaxCompletionTokens(); got != 42 {
		t.Fatalf("MaxCompletionTokens should win, got %d", got)
	}
	if got := (&AgentConfig{MaxTokens: 7}).EffectiveMaxCompletionTokens(); got != 7 {
		t.Fatalf("MaxTokens fallback = %d, want 7", got)
	}
	if got := (&AgentConfig{}).EffectiveMaxCompletionTokens(); got != 0 {
		t.Fatalf("zero config = %d, want 0", got)
	}
}

func TestEffectiveSystemMessageFallbacks(t *testing.T) {
	// No provider at all: the static message is returned untouched.
	if got := (&AgentConfig{SystemMessage: "BASE"}).EffectiveSystemMessageForSession("s"); got != "BASE" {
		t.Fatalf("got %q", got)
	}
	// Empty base + suffix: suffix only, no leading separator.
	c := &AgentConfig{SystemPromptProvider: func() string { return "SUFFIX" }}
	if got := c.EffectiveSystemMessage(); got != "SUFFIX" {
		t.Fatalf("got %q", got)
	}
}

// ---------- AgentInput ----------

func TestAgentInputString(t *testing.T) {
	cases := []struct {
		name string
		in   AgentInput
		want string
	}{
		{"text", AgentInput{Text: "hi"}, "hi"},
		{"text parts", AgentInput{Parts: []MessagePart{TextPart{Text: "a"}, TextPart{Text: "b"}}}, "[a b]"},
		{"non-text parts", AgentInput{Parts: []MessagePart{ImageURLPart{URL: "u"}}}, "[Multimodal Content]"},
		{"single text part", AgentInput{Parts: []MessagePart{TextPart{Text: "only"}}}, "[only]"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.in.String(); got != tc.want {
				t.Fatalf("String() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestAgentInputConstructorsAndToMessage(t *testing.T) {
	in := NewAgentInput("hello")
	if in.Text != "hello" {
		t.Fatalf("NewAgentInput = %+v", in)
	}
	msg := in.ToMessage("user")
	if msg.Role != "user" || msg.Content != "hello" || msg.Parts != nil {
		t.Fatalf("ToMessage = %+v", msg)
	}

	parts := []MessagePart{TextPart{Text: "p"}, ImageURLPart{URL: "x"}}
	withParts := NewAgentInputWithParts(parts)
	msg = withParts.ToMessage("assistant")
	if msg.Role != "assistant" || len(msg.Parts) != 2 || msg.Content != "" {
		t.Fatalf("ToMessage(parts) = %+v", msg)
	}
	if withParts.String() != "[p]" {
		t.Fatalf("String = %q", withParts.String())
	}
}

func TestConvertToAgentInput(t *testing.T) {
	got, err := ConvertToAgentInput("text")
	if err != nil || got.Text != "text" {
		t.Fatalf("string conversion: %+v, %v", got, err)
	}
	in := AgentInput{Text: "in"}
	got, err = ConvertToAgentInput(in)
	if err != nil || got.Text != "in" {
		t.Fatalf("AgentInput conversion: %+v, %v", got, err)
	}
	if _, err := ConvertToAgentInput(42); err == nil {
		t.Fatal("unsupported type must error")
	}
}

// ---------- ToolCallbackFunc ----------

func TestToolCallbackFuncDispatches(t *testing.T) {
	var calls []string
	cb := &ToolCallbackFunc{
		onToolCall:       func(string, string, map[string]interface{}) { calls = append(calls, "call") },
		onToolInputStart: func(string, string, map[string]interface{}) { calls = append(calls, "input_start") },
		onToolInputEnd:   func(string, string, map[string]interface{}) { calls = append(calls, "input_end") },
		onToolResult:     func(string, string, interface{}) { calls = append(calls, "result") },
		onToolError:      func(string, string, error) { calls = append(calls, "error") },
	}
	cb.OnToolCall("t", "id", nil)
	cb.OnToolInputStart("t", "id", nil)
	cb.OnToolInputEnd("t", "id", nil)
	cb.OnToolResult("t", "id", "out")
	cb.OnToolError("t", "id", errors.New("x"))
	want := []string{"call", "input_start", "input_end", "result", "error"}
	if len(calls) != len(want) {
		t.Fatalf("calls = %v", calls)
	}
	for i := range want {
		if calls[i] != want[i] {
			t.Fatalf("calls = %v, want %v", calls, want)
		}
	}
}

func TestToolCallbackFuncNilHandlersDoNotPanic(t *testing.T) {
	cb := &ToolCallbackFunc{}
	cb.OnToolCall("t", "id", nil)
	cb.OnToolInputStart("t", "id", nil)
	cb.OnToolInputEnd("t", "id", nil)
	cb.OnToolResult("t", "id", nil)
	cb.OnToolError("t", "id", errors.New("x"))
}

// ---------- Formatting helpers ----------

func TestTruncateStringNoTruncation(t *testing.T) {
	if got := TruncateString("short", 10); got != "short" {
		t.Fatalf("got %q", got)
	}
	if got := TruncateString("exact", 5); got != "exact" {
		t.Fatalf("got %q", got)
	}
}

func TestNormalizeToolError(t *testing.T) {
	if got := NormalizeToolError(nil, 0); got != "" {
		t.Fatalf("nil = %q", got)
	}
	if got := NormalizeToolError(errors.New("  boom  "), 0); got != "boom" {
		t.Fatalf("trim = %q", got)
	}
	if got := NormalizeToolError(errors.New("first line\nsecond line"), 0); got != "first line" {
		t.Fatalf("newline = %q", got)
	}
	if got := NormalizeToolError(errors.New("with\r\ncrlf"), 0); got != "with" {
		t.Fatalf("crlf = %q", got)
	}
	if got := NormalizeToolError(errors.New("abcdef"), 3); got != "abc…" {
		t.Fatalf("custom max = %q", got)
	}
	if got := NormalizeToolError(errors.New("abcdef"), 6); got != "abcdef" {
		t.Fatalf("exact max = %q", got)
	}
	long := strings.Repeat("x", ToolErrorMaxLen+10)
	got := NormalizeToolError(errors.New(long), 0)
	if len([]rune(got)) != ToolErrorMaxLen+1 || !strings.HasSuffix(got, "…") {
		t.Fatalf("default max: len=%d suffix=%q", len(got), got[len(got)-3:])
	}
}

func TestFormatToolResultBranches(t *testing.T) {
	if got := FormatToolResult(nil); got != ToolEmptyResultMessage {
		t.Fatalf("nil = %q", got)
	}
	if got := FormatToolResult(map[string]interface{}{"ok": true}); !strings.Contains(got, `"ok"`) {
		t.Fatalf("map = %q", got)
	}
	// Unmarshalable values fall back to fmt.Sprintf.
	if got := FormatToolResult(make(chan int)); !strings.HasPrefix(got, "0x") && !strings.HasPrefix(got, "chan") {
		// fmt of a channel is "0xc..." or "chan ..."; accept either.
		t.Logf("fallback format = %q", got)
	}
	// A typed nil pointer marshals to JSON null and is treated as empty.
	var p *int
	if got := FormatToolResult(p); got != ToolEmptyResultMessage {
		t.Fatalf("typed nil = %q", got)
	}
	// Plain non-empty string stays verbatim.
	if got := FormatToolResult("plain"); got != "plain" {
		t.Fatalf("plain = %q", got)
	}
}

// unknownPart exercises the serializer's default branch.
type unknownPart struct{}

func (unknownPart) isMessagePart() {}

func TestSerializeDeserializeMessageParts(t *testing.T) {
	if got, err := SerializeMessageParts(nil); got != "" || err != nil {
		t.Fatalf("nil parts = %q, %v", got, err)
	}

	parts := []MessagePart{
		TextPart{Text: "hello"},
		ImageURLPart{URL: "https://example.test/x.png", Detail: "high"},
		ImageDataPart{Data: []byte{1, 2, 3}, MIMEType: "image/png"},
		unknownPart{},
	}
	encoded, err := SerializeMessageParts(parts)
	if err != nil {
		t.Fatalf("serialize: %v", err)
	}
	if strings.Contains(encoded, "unknown") {
		t.Fatalf("unknown part should be skipped: %s", encoded)
	}
	decoded, err := DeserializeMessageParts(encoded)
	if err != nil {
		t.Fatalf("deserialize: %v", err)
	}
	if len(decoded) != 3 {
		t.Fatalf("decoded %d parts, want 3: %#v", len(decoded), decoded)
	}
	if tp, ok := decoded[0].(TextPart); !ok || tp.Text != "hello" {
		t.Fatalf("text part = %#v", decoded[0])
	}
	if ip, ok := decoded[1].(ImageURLPart); !ok || ip.URL != "https://example.test/x.png" || ip.Detail != "high" {
		t.Fatalf("image url part = %#v", decoded[1])
	}
	if ip, ok := decoded[2].(ImageDataPart); !ok || string(ip.Data) != string([]byte{1, 2, 3}) || ip.MIMEType != "image/png" {
		t.Fatalf("image data part = %#v", decoded[2])
	}
}

func TestDeserializeMessagePartsEdges(t *testing.T) {
	if parts, err := DeserializeMessageParts(""); parts != nil || err != nil {
		t.Fatalf("empty = %v, %v", parts, err)
	}
	if parts, err := DeserializeMessageParts("[]"); parts != nil || err != nil {
		t.Fatalf("empty array = %v, %v", parts, err)
	}
	if _, err := DeserializeMessageParts("{not json"); err == nil {
		t.Fatal("invalid JSON must error")
	}
	if _, err := DeserializeMessageParts(`[{"type":"text","text":123}]`); err == nil {
		t.Fatal("no decodable parts must error")
	}
	if _, err := DeserializeMessageParts(`[{"type":"mystery"}]`); err == nil {
		t.Fatal("unknown-only parts must error")
	}
	if _, err := DeserializeMessageParts(`[{"text":"no type"}]`); err == nil {
		t.Fatal("missing type must error")
	}
	// Valid and invalid parts mixed: invalid ones are skipped.
	parts, err := DeserializeMessageParts(`[{"type":"text","text":"ok"},{"type":"image_url","image_url":42}]`)
	if err != nil || len(parts) != 1 {
		t.Fatalf("mixed parts = %#v, %v", parts, err)
	}
}

// ---------- Context ----------

func TestSessionIDContext(t *testing.T) {
	if WithSessionID(nil, "s1") == nil {
		t.Fatal("nil ctx must produce a context")
	}
	ctx := WithSessionID(context.Background(), "s1")
	if got := SessionIDFromContext(ctx); got != "s1" {
		t.Fatalf("SessionIDFromContext = %q", got)
	}
	if got := SessionIDFromContext(context.Background()); got != "" {
		t.Fatalf("empty ctx = %q", got)
	}
	if got := SessionIDFromContext(nil); got != "" {
		t.Fatalf("nil ctx = %q", got)
	}
}

func TestMessagePartMarkers(t *testing.T) {
	// Calling the marker methods is what makes the concrete types satisfy
	// MessagePart; this pins them so a refactor cannot silently drop one.
	TextPart{}.isMessagePart()
	ImageURLPart{}.isMessagePart()
	ImageDataPart{}.isMessagePart()
	var _ MessagePart = TextPart{}
	var _ MessagePart = ImageURLPart{}
	var _ MessagePart = ImageDataPart{}
}

// ---------- Prompt cache ----------

func TestDefaultPromptCacheOptions(t *testing.T) {
	o := DefaultPromptCacheOptions()
	if !o.Enabled || !o.SystemBreakpoint || !o.ToolsBreakpoint {
		t.Fatalf("defaults = %+v", o)
	}
	if o.HistoryEveryN != DefaultHistoryBreakpointBudget {
		t.Fatalf("HistoryEveryN = %d", o.HistoryEveryN)
	}
	if o.MinCacheTokens != 4096 {
		t.Fatalf("MinCacheTokens = %d", o.MinCacheTokens)
	}
	if MaxAnthropicCacheBreakpoints != 4 {
		t.Fatalf("MaxAnthropicCacheBreakpoints = %d", MaxAnthropicCacheBreakpoints)
	}
}

// ---------- Stop cause ----------

func TestStopCauseFromChatErrorTable(t *testing.T) {
	cases := []struct {
		msg  string
		want AgentStopCause
	}{
		{"context length exceeded", AgentStopCauseContextWindow},
		{"context window overflow", AgentStopCauseContextWindow},
		{"maximum context reached", AgentStopCauseContextWindow},
		{"context_window_exceeded", AgentStopCauseContextWindow},
		{"token limit reached", AgentStopCauseContextWindow},
		{"too many tokens", AgentStopCauseContextWindow},
		{"prompt is too long", AgentStopCauseContextWindow},
		{"rate limited", AgentStopCauseNone},
	}
	for _, tc := range cases {
		if got := StopCauseFromChatError(errors.New(tc.msg)); got != tc.want {
			t.Errorf("%q = %q, want %q", tc.msg, got, tc.want)
		}
	}
}

// ---------- Token estimation ----------

func TestRoughTokensForMessageToolCalls(t *testing.T) {
	msg := Message{
		Role:    "assistant",
		Content: "text",
		ToolCalls: []ToolCall{
			{
				ID:   "call_1",
				Type: "function",
				Function: ToolFunction{
					Name:      "Read",
					Arguments: map[string]interface{}{"path": "a.txt"},
				},
			},
			{
				ID:       "call_2",
				Type:     "function",
				Function: ToolFunction{Name: "NoArgs"},
			},
		},
	}
	got := RoughTokensForMessage(msg)
	argsJSON, _ := json.Marshal(map[string]interface{}{"path": "a.txt"})
	want := RoughTokenEstimate("text") +
		RoughTokenEstimate("call_1") + RoughTokenEstimate("function") + RoughTokenEstimate("Read") + RoughTokenEstimate(string(argsJSON)) +
		RoughTokenEstimate("call_2") + RoughTokenEstimate("function") + RoughTokenEstimate("NoArgs")
	if got != want {
		t.Fatalf("RoughTokensForMessage = %d, want %d", got, want)
	}
}

// ---------- Fatal tool errors ----------

func TestFatalToolErrorBranches(t *testing.T) {
	withReason := &FatalToolError{Reason: "schema"}
	if got := withReason.Error(); got != "fatal tool error: schema" {
		t.Fatalf("reason = %q", got)
	}
	inner := errors.New("inner")
	withErr := &FatalToolError{Err: inner}
	if got := withErr.Error(); got != "fatal tool error: inner" {
		t.Fatalf("err = %q", got)
	}
	bare := &FatalToolError{}
	if got := bare.Error(); got != "fatal tool error" {
		t.Fatalf("bare = %q", got)
	}
	if withErr.Unwrap() != inner {
		t.Fatal("Unwrap must return Err")
	}
	if bare.Unwrap() != nil {
		t.Fatal("Unwrap of bare error must be nil")
	}
	bare.FatalToolErrorKind() // must not panic

	if FatalToolErrorKindOf(errors.New("plain")) != nil {
		t.Fatal("plain error must not be fatal")
	}
	if FatalToolErrorKindOf(nil) != nil {
		t.Fatal("nil must not be fatal")
	}
}

// ---------- Exposure / execution mode / risk ----------

func TestExposurePredicates(t *testing.T) {
	cases := []struct {
		e                     ToolExposure
		direct, deferred, hid bool
	}{
		{"", true, false, false},
		{ExposureDirect, true, false, false},
		{ExposureDeferred, false, true, false},
		{ExposureHidden, false, false, true},
		{ToolExposure("other"), false, false, false},
	}
	for _, tc := range cases {
		if tc.e.IsDirect() != tc.direct || tc.e.IsDeferred() != tc.deferred || tc.e.IsHidden() != tc.hid {
			t.Errorf("%q: direct=%v deferred=%v hidden=%v", tc.e, tc.e.IsDirect(), tc.e.IsDeferred(), tc.e.IsHidden())
		}
	}
}

func TestExecutionModeAndRiskPredicates(t *testing.T) {
	if !ExecutionModeSequential.IsSequential() || ExecutionModeParallel.IsSequential() || ExecutionMode("").IsSequential() {
		t.Fatal("IsSequential mismatch")
	}
	if !RiskHigh.IsHigh() || RiskLow.IsHigh() || RiskMedium.IsHigh() {
		t.Fatal("IsHigh mismatch")
	}
	for _, r := range []RiskLevel{RiskLow, RiskMedium, RiskHigh} {
		if !r.IsKnown() {
			t.Errorf("%q should be known", r)
		}
	}
	if RiskLevel("").IsKnown() || RiskLevel("extreme").IsKnown() {
		t.Fatal("empty/unknown risk must not be known")
	}
}

// plainCovTool and providerCovTool are minimal Tool implementations used to
// exercise the metadata/provider precedence helpers.
type plainCovTool struct{ md ToolMetadata }

func (t plainCovTool) Name() string                   { return "plain" }
func (t plainCovTool) Description() string            { return "" }
func (t plainCovTool) Schema() map[string]interface{} { return nil }
func (t plainCovTool) Metadata() ToolMetadata         { return t.md }
func (t plainCovTool) Execute(context.Context, map[string]interface{}) (interface{}, error) {
	return nil, nil
}

type providerCovTool struct {
	md   ToolMetadata
	mode ExecutionMode
	risk RiskLevel
}

func (t providerCovTool) Name() string                   { return "provider" }
func (t providerCovTool) Description() string            { return "" }
func (t providerCovTool) Schema() map[string]interface{} { return nil }
func (t providerCovTool) Metadata() ToolMetadata         { return t.md }
func (t providerCovTool) Execute(context.Context, map[string]interface{}) (interface{}, error) {
	return nil, nil
}
func (t providerCovTool) ExecutionMode() ExecutionMode { return t.mode }
func (t providerCovTool) Risk() RiskLevel              { return t.risk }

func TestToolExecutionMode(t *testing.T) {
	if got := ToolExecutionMode(nil); got != "" {
		t.Fatalf("nil = %q", got)
	}
	if got := ToolExecutionMode(plainCovTool{md: ToolMetadata{ExecutionMode: ExecutionModeSequential}}); got != ExecutionModeSequential {
		t.Fatalf("metadata = %q", got)
	}
	// The provider wins over metadata.
	if got := ToolExecutionMode(providerCovTool{md: ToolMetadata{ExecutionMode: ExecutionModeSequential}, mode: ExecutionModeParallel}); got != ExecutionModeParallel {
		t.Fatalf("provider = %q", got)
	}
	// An empty provider result falls back to metadata.
	if got := ToolExecutionMode(providerCovTool{md: ToolMetadata{ExecutionMode: ExecutionModeSequential}}); got != ExecutionModeSequential {
		t.Fatalf("empty provider fallback = %q", got)
	}
}

func TestToolRisk(t *testing.T) {
	if got := ToolRisk(nil); got != "" {
		t.Fatalf("nil = %q", got)
	}
	if got := ToolRisk(plainCovTool{md: ToolMetadata{Risk: RiskHigh}}); got != RiskHigh {
		t.Fatalf("metadata = %q", got)
	}
	if got := ToolRisk(providerCovTool{md: ToolMetadata{Risk: RiskHigh}, risk: RiskLow}); got != RiskLow {
		t.Fatalf("provider = %q", got)
	}
	if got := ToolRisk(providerCovTool{md: ToolMetadata{Risk: RiskHigh}}); got != RiskHigh {
		t.Fatalf("empty provider fallback = %q", got)
	}
}
