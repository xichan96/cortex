package types

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// ---------- tool transcript ----------

func TestToolCallIDHelpers(t *testing.T) {
	if got := toolCallIDString(ToolCallData{Action: ToolActionStep{ToolCallID: "id-1"}}); got != "id-1" {
		t.Fatalf("string id = %q", got)
	}
	if got := toolCallIDString(ToolCallData{Action: ToolActionStep{ToolCallID: 7}}); got != "7" {
		t.Fatalf("numeric id = %q", got)
	}
	if got := toolCallIDString(ToolCallData{}); got != "<nil>" {
		t.Fatalf("nil id = %q", got)
	}
	if got := toolCallIDAt(ToolCallData{}, 3); got != "cortex-step-3" {
		t.Fatalf("empty at = %q", got)
	}
	if got := toolCallIDAt(ToolCallData{Action: ToolActionStep{ToolCallID: ""}}, 4); got != "cortex-step-4" {
		t.Fatalf("empty-string at = %q", got)
	}
	if got := toolCallIDAt(ToolCallData{Action: ToolActionStep{ToolCallID: "x"}}, 0); got != "x" {
		t.Fatalf("present at = %q", got)
	}
}

func TestToolCallTypeString(t *testing.T) {
	cases := []struct {
		in   interface{}
		want string
	}{
		{nil, "function"},
		{"", "function"},
		{"<nil>", "function"},
		{"function", "function"},
		{"custom", "custom"},
	}
	for _, tc := range cases {
		if got := toolCallTypeString(tc.in); got != tc.want {
			t.Errorf("%v = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestToolInputAsMap(t *testing.T) {
	m := map[string]interface{}{"a": 1}
	if got := toolInputAsMap(m); got["a"] != 1 {
		t.Fatalf("map = %#v", got)
	}
	if got := toolInputAsMap(`{"b":2}`); got["b"] != float64(2) {
		t.Fatalf("json string = %#v", got)
	}
	if got := toolInputAsMap("not json"); len(got) != 0 {
		t.Fatalf("invalid string = %#v", got)
	}
	if got := toolInputAsMap(42); len(got) != 0 {
		t.Fatalf("other = %#v", got)
	}
	if got := toolInputAsMap(""); len(got) != 0 {
		t.Fatalf("empty string = %#v", got)
	}
}

func TestMessagesFromToolSteps(t *testing.T) {
	if got := MessagesFromToolSteps("x", nil); got != nil {
		t.Fatalf("empty steps = %#v", got)
	}
	steps := []ToolCallData{
		{
			Action: ToolActionStep{
				Tool:       "Read",
				ToolInput:  map[string]interface{}{"path": "a"},
				ToolCallID: "call-1",
				Type:       "function",
			},
			Observation: "contents",
		},
		{
			Action: ToolActionStep{
				Tool:      "Glob",
				ToolInput: `{"pattern":"*.go"}`,
			},
			Observation: "files",
		},
	}
	msgs := MessagesFromToolSteps("assistant text", steps)
	if len(msgs) != 3 {
		t.Fatalf("messages = %d, want 3", len(msgs))
	}
	assistant := msgs[0]
	if assistant.Role != "assistant" || assistant.Content != "assistant text" || len(assistant.ToolCalls) != 2 {
		t.Fatalf("assistant = %+v", assistant)
	}
	if assistant.ToolCalls[0].ID != "call-1" || assistant.ToolCalls[0].Function.Name != "Read" {
		t.Fatalf("call 0 = %+v", assistant.ToolCalls[0])
	}
	if assistant.ToolCalls[1].ID != "cortex-step-1" {
		t.Fatalf("call 1 id = %q", assistant.ToolCalls[1].ID)
	}
	if assistant.ToolCalls[1].Type != "function" {
		t.Fatalf("call 1 type = %q", assistant.ToolCalls[1].Type)
	}
	if assistant.ToolCalls[1].Function.Arguments["pattern"] != "*.go" {
		t.Fatalf("call 1 args = %#v", assistant.ToolCalls[1].Function.Arguments)
	}
	for i, msg := range msgs[1:] {
		if msg.Role != "tool" || msg.Name != steps[i].Action.Tool || msg.Content != steps[i].Observation {
			t.Fatalf("tool message %d = %+v", i, msg)
		}
	}
}

func TestMessageToolPersistRoundTrip(t *testing.T) {
	empty := Message{Role: "user", Content: "hi"}
	if s, err := MarshalMessageToolPersist(empty); s != "" || err != nil {
		t.Fatalf("empty = %q, %v", s, err)
	}

	original := Message{
		Role: "assistant",
		ToolCalls: []ToolCall{{
			ID:       "call-1",
			Type:     "function",
			Function: ToolFunction{Name: "Read", Arguments: map[string]interface{}{"path": "a"}},
		}},
		ToolCallID: "call-1",
		Name:       "Read",
	}
	s, err := MarshalMessageToolPersist(original)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var restored Message
	if err := ApplyMessageToolPersist(&restored, s); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if len(restored.ToolCalls) != 1 || restored.ToolCallID != "call-1" || restored.Name != "Read" {
		t.Fatalf("restored = %+v", restored)
	}
	if restored.ToolCalls[0].Function.Arguments["path"] != "a" {
		t.Fatalf("args not restored: %#v", restored.ToolCalls[0].Function.Arguments)
	}
}

func TestApplyMessageToolPersistEdges(t *testing.T) {
	var nilMsg *Message
	if err := ApplyMessageToolPersist(nilMsg, "{}"); err != nil {
		t.Fatalf("nil message: %v", err)
	}
	m := Message{Role: "user"}
	if err := ApplyMessageToolPersist(&m, ""); err != nil || len(m.ToolCalls) != 0 {
		t.Fatalf("empty payload: %v %+v", err, m)
	}
	if err := ApplyMessageToolPersist(&m, "{bad"); err == nil {
		t.Fatal("invalid payload must error")
	}
}

func TestMarshalMessageToolPersistOnlyName(t *testing.T) {
	s, err := MarshalMessageToolPersist(Message{Name: "only-name"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var m Message
	if err := ApplyMessageToolPersist(&m, s); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if m.Name != "only-name" {
		t.Fatalf("name = %q", m.Name)
	}
}

// ---------- sanitize ----------

func TestSanitizeToolResultEdges(t *testing.T) {
	if got := SanitizeToolResult(nil, 0); got != nil {
		t.Fatalf("nil = %#v", got)
	}
	// Non-positive max uses the default budget.
	long := strings.Repeat("a", MaxTruncationLength+100)
	if got := SanitizeToolResult(long, 0).(string); !strings.Contains(got, "…truncated…") {
		t.Fatalf("default budget not applied: len=%d", len(got))
	}
	// Nested slices and non-container values pass through/recursed.
	in := []interface{}{
		42,
		"short",
		map[string]interface{}{
			"content": "not-a-list",
			"nested":  []interface{}{strings.Repeat("z", 1000)},
		},
	}
	out := SanitizeToolResult(in, 32).([]interface{})
	if out[0] != 42 {
		t.Fatalf("number = %#v", out[0])
	}
	m := out[2].(map[string]interface{})
	if m["content"] != "not-a-list" {
		t.Fatalf("non-list content = %#v", m["content"])
	}
	if !strings.Contains(m["nested"].([]interface{})[0].(string), "…truncated…") {
		t.Fatal("nested slice not sanitized")
	}
}

func TestSanitizeContentItemEdges(t *testing.T) {
	// Non-map items are returned untouched.
	if got := sanitizeContentItem("plain", 10); got != "plain" {
		t.Fatalf("non-map = %#v", got)
	}
	// Text type with non-string text is returned untouched.
	item := map[string]interface{}{"type": "TEXT", "text": 42}
	if got := sanitizeContentItem(item, 10); !reflect.DeepEqual(got, item) {
		t.Fatalf("non-string text = %#v", got)
	}
	// Text with surrounding whitespace/case still matches.
	item = map[string]interface{}{"type": " text ", "text": strings.Repeat("y", 100)}
	sanitized := sanitizeContentItem(item, 10).(map[string]interface{})
	// A 10-byte budget is below the omission marker, so the helper keeps the
	// head only; the key check is that the text was cut.
	if got := sanitized["text"].(string); len(got) != 10 {
		t.Fatalf("text not truncated to budget: %q (%d)", got, len(got))
	}
	// Image without string data still gets omitted, but no bytes field.
	img := map[string]interface{}{"type": "image", "data": 42}
	sanitizedImg := sanitizeContentItem(img, 10).(map[string]interface{})
	if sanitizedImg["omitted"] != true {
		t.Fatalf("image not omitted: %#v", sanitizedImg)
	}
	if _, has := sanitizedImg["bytes"]; has {
		t.Fatalf("unexpected bytes field: %#v", sanitizedImg)
	}
	// Unknown type returns the item unchanged.
	unknown := map[string]interface{}{"type": "audio"}
	if got := sanitizeContentItem(unknown, 10); !reflect.DeepEqual(got, unknown) {
		t.Fatalf("unknown type = %#v", got)
	}
}

// ---------- truncation internals ----------

func TestHeaderAllowance(t *testing.T) {
	if got := headerAllowance(0); got != MaxTruncationLength/4 {
		t.Fatalf("zero = %d", got)
	}
	if got := headerAllowance(100); got != 25 {
		t.Fatalf("small = %d", got)
	}
	if got := headerAllowance(4096); got != HeaderBudget {
		t.Fatalf("large = %d", got)
	}
	if got := headerAllowance(2048); got != HeaderBudget {
		t.Fatalf("boundary = %d", got)
	}
}

func TestTruncateMiddleEdges(t *testing.T) {
	s := strings.Repeat("a", 100)
	if out, omitted := TruncateMiddle(s, 0); out != s || omitted != 0 {
		t.Fatalf("zero budget = %q, %d", out, omitted)
	}
	if out, omitted := TruncateMiddle(s, -1); out != s || omitted != 0 {
		t.Fatalf("negative budget = %q, %d", out, omitted)
	}
	// Ultra-small budget (smaller than the marker) keeps only the head.
	out, omitted := TruncateMiddle("abcdefghij", 4)
	if out != "abcd" {
		t.Fatalf("tiny = %q", out)
	}
	if omitted != 6 {
		t.Fatalf("tiny omitted = %d", omitted)
	}
}

func TestUTF8Helpers(t *testing.T) {
	if got := string(utf8BytesAt("abc", 10)); got != "abc" {
		t.Fatalf("bytesAt full = %q", got)
	}
	if got := string(utf8BytesAt("héllo", 2)); got != "h" {
		t.Fatalf("bytesAt boundary = %q", got) // 2 would split é
	}
	if got := utf8TailBytes("abc", 10); got != "abc" {
		t.Fatalf("tail full = %q", got)
	}
	if got := utf8TailBytes("héllo", 3); got != "llo" {
		t.Fatalf("tail boundary = %q", got)
	}
	if got := truncateUTF8Head("abc", 10); got != "abc" {
		t.Fatalf("head full = %q", got)
	}
	if got := truncateUTF8Head("héllo", 2); got != "h" {
		t.Fatalf("head boundary = %q", got)
	}
}

func TestBuildOutputHeaderAllFields(t *testing.T) {
	code := 1
	hd := BuildOutputHeader(OutputHeader{
		ChunkID:          "c1",
		WallTime:         1500 * 1000 * 1000, // 1.5s
		ExitCode:         &code,
		OriginalBytes:    10,
		OriginalTokens:   3,
		TotalLines:       2,
		OmittedCharCount: 4,
	})
	for _, want := range []string{
		"chunk_id: c1\n", "wall_time: 1.5s\n", "exit_code: 1\n",
		"original_bytes: 10\n", "original_tokens: 3\n", "total_lines: 2\n",
		"omitted_chars: 4\n", "Output:\n",
	} {
		if !strings.Contains(hd, want) {
			t.Errorf("header missing %q: %s", want, hd)
		}
	}
}

func TestTrimHelpers(t *testing.T) {
	const guide = "Output:\n"
	if got := trimHeaderToBudget("short", 10); got != "short" {
		t.Fatalf("within budget = %q", got)
	}
	if got := trimHeaderToBudget("abcdef", 3); got != "abc" {
		t.Fatalf("trim = %q", got)
	}
	if got := trimHeaderPreserveGuide("short", 10); got != "short" {
		t.Fatalf("preserve within = %q", got)
	}
	// No guide suffix: plain trim.
	if got := trimHeaderPreserveGuide("abcdef", 3); got != "abc" {
		t.Fatalf("no guide = %q", got)
	}
	// Guide preserved while lines above yield.
	h := "chunk_id: x\nOutput:\n"
	if got := trimHeaderPreserveGuide(h, len(guide)+4); !strings.HasSuffix(got, guide) {
		t.Fatalf("guide dropped: %q", got)
	} else if len(got) > len(guide)+4 {
		t.Fatalf("too long: %q", got)
	}
	// Budget smaller than the guide itself falls back to a plain trim.
	if got := trimHeaderPreserveGuide(h, 3); got != "chu" {
		t.Fatalf("tiny = %q", got)
	}
	// Prefix already fits exactly with the guide.
	h2 := "x\nOutput:\n"
	if got := trimHeaderPreserveGuide(h2, len(h2)); got != h2 {
		t.Fatalf("exact = %q", got)
	}
}

func TestTruncateToolResultWriteFailureFallsBack(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "not-a-dir")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	content := strings.Repeat("q", 100000)
	display, meta := TruncateToolResult(content, 512, filepath.Join(blocker, "sub"), OutputHeader{})
	if !meta.Truncated {
		t.Fatal("expected truncation fallback")
	}
	if meta.SavedFilePath != "" {
		t.Fatalf("unexpected saved path %q", meta.SavedFilePath)
	}
	if len(display) > 512 {
		t.Fatalf("display too long: %d", len(display))
	}
	if !strings.Contains(display, "…truncated…") {
		t.Fatal("expected in-context middle truncation")
	}
}

func TestBuildSavedPathOnly(t *testing.T) {
	path := "/tmp/" + strings.Repeat("p", 200)
	full := "\nFull output saved to: " + path + " — use Read/Grep to view.\n"
	if got := buildSavedPathOnly(path, len(full)+10); got != full {
		t.Fatalf("full = %q", got)
	}
	// Moderate budget: prefix + part of the path.
	mid := buildSavedPathOnly(path, 40)
	if !strings.HasPrefix(mid, "\nFull output saved to: ") || len(mid) > 40 {
		t.Fatalf("moderate = %q (%d)", mid, len(mid))
	}
	// Tiny budget: raw head truncation.
	tiny := buildSavedPathOnly(path, 3)
	if tiny != "\nFu" {
		t.Fatalf("tiny = %q", tiny)
	}
}

func TestTruncateToolResultTinySavedBudget(t *testing.T) {
	dir := t.TempDir()
	content := strings.Repeat("w", 50000)
	display, meta := TruncateToolResult(content, 20, dir, OutputHeader{ChunkID: "c"})
	if !meta.Truncated || meta.SavedFilePath == "" {
		t.Fatalf("meta = %+v", meta)
	}
	if len(display) > 20 {
		t.Fatalf("display too long: %q (%d)", display, len(display))
	}
}

func TestTruncateToolResultHeaderOmittedCountTrimmed(t *testing.T) {
	// Long header + middle truncation: the omitted-count line pushes the header
	// over its budget, so it must be trimmed while keeping the guide.
	content := strings.Repeat("m", 3000)
	code := 0
	header := OutputHeader{
		ChunkID:        strings.Repeat("id", 100),
		ExitCode:       &code,
		OriginalBytes:  len(content),
		OriginalTokens: RoughTokenEstimate(content),
		TotalLines:     1,
	}
	display, meta := TruncateToolResult(content, 200, "", header)
	if !meta.Truncated {
		t.Fatal("expected truncation")
	}
	if len(display) > 200 {
		t.Fatalf("display too long: %d", len(display))
	}
	if !strings.Contains(display, "Output:\n") {
		t.Fatalf("guide missing: %q", display)
	}
}

func TestWriteToolResultAndBuildSavedPathDirect(t *testing.T) {
	dir := t.TempDir()
	path, ok := writeToolResult(dir, "payload")
	if !ok {
		t.Fatal("write should succeed")
	}
	data, err := os.ReadFile(path) //nolint:gosec // test fixture path is controlled
	if err != nil || string(data) != "payload" {
		t.Fatalf("read back = %q, %v", data, err)
	}
	// Invalid directory (file in the way) fails.
	if _, ok := writeToolResult(filepath.Join(path, "x"), "y"); ok {
		t.Fatal("write under a file must fail")
	}
}

func TestTruncateToolResultNoHeaderWhenShort(t *testing.T) {
	display, meta := TruncateToolResult("tiny", 100, "", OutputHeader{ChunkID: "c"})
	if meta.Truncated || display != "tiny" {
		t.Fatalf("short content must pass verbatim: %q %+v", display, meta)
	}
}

func TestFormatToolResultJSONNull(t *testing.T) {
	// A JSON-marshalable value that renders as null (typed nil map) is empty.
	var m map[string]interface{}
	if got := FormatToolResult(m); got != ToolEmptyResultMessage {
		t.Fatalf("nil map = %q", got)
	}
}

func TestSerializeMessagePartsUnknownOnly(t *testing.T) {
	// Unsupported part types are dropped, leaving a nil slice that marshals to
	// JSON null rather than an empty array.
	out, err := SerializeMessageParts([]MessagePart{unknownPart{}})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if out != "null" {
		t.Fatalf("unknown-only = %q", out)
	}
}

func TestDeserializeMessagePartsImageDataMalformed(t *testing.T) {
	// image_data with a non-decodable payload is skipped and, being the only
	// part, yields the "failed to deserialize" error.
	parts, err := DeserializeMessageParts(`[{"type":"image_data","image_data":{"data":42}}]`)
	if err == nil || parts != nil {
		t.Fatalf("malformed image = %#v, %v", parts, err)
	}
	// Valid single image_data still decodes.
	good, err := DeserializeMessageParts(`[{"type":"image_data","image_data":{"data":"AQID","mime_type":"image/png"}}]`)
	if err != nil || len(good) != 1 {
		t.Fatalf("good image = %#v, %v", good, err)
	}
}

func TestStopCauseWrappedError(t *testing.T) {
	wrapped := errors.New("upstream: maximum context length is 8192 tokens")
	if got := StopCauseFromChatError(wrapped); got != AgentStopCauseContextWindow {
		t.Fatalf("got %q", got)
	}
}
