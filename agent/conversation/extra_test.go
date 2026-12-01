package conversation

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestNormalizeToolNameMappings(t *testing.T) {
	cases := map[string]string{
		"read_file":         "Read",
		"write_file":        "Write",
		"edit_file":         "Edit",
		"grep":              "Grep",
		"glob":              "Glob",
		"bash":              "Bash",
		"web_fetch":         "WebFetch",
		"web_search":        "WebSearch",
		"list_directory":    "Glob",
		"Read":              "Read",
		"delegate_to_agent": "delegate_to_agent",
	}
	for in, want := range cases {
		if got := NormalizeToolName(in); got != want {
			t.Errorf("NormalizeToolName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSkillCommandName(t *testing.T) {
	cases := map[string]string{
		"plain text":           "",
		"/skill:":              "",
		"/skill:   ":           "",
		"/skill:review please": "review",
		"  /skill: review  ":   "review",
		"/skill:review\targs":  "review",
		"/skill:review\nargs":  "review",
		"/other:review":        "",
	}
	for in, want := range cases {
		if got := skillCommandName(in); got != want {
			t.Errorf("skillCommandName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPartIdx(t *testing.T) {
	if got := partIdx(MessagePart{Idx: 3}, 7); got != 3 {
		t.Fatalf("explicit idx = %d", got)
	}
	if got := partIdx(MessagePart{}, 0); got != 0 {
		t.Fatalf("zero idx at position 0 = %d", got)
	}
	if got := partIdx(MessagePart{}, 4); got != 4 {
		t.Fatalf("fallback = %d", got)
	}
}

func TestDecodeToolResultForms(t *testing.T) {
	ptr := func(s string) *string { return &s }

	if obj, text := decodeToolResult(MessagePart{}); obj != nil || text != "" {
		t.Fatalf("nil result = %#v/%q", obj, text)
	}
	if obj, text := decodeToolResult(MessagePart{Result: ptr("   ")}); obj != nil || text != "" {
		t.Fatalf("blank result = %#v/%q", obj, text)
	}

	obj, text := decodeToolResult(MessagePart{Result: ptr(`{"task_id":"t1"}`)})
	if text != `{"task_id":"t1"}` || obj["task_id"] != "t1" {
		t.Fatalf("object = %#v/%q", obj, text)
	}

	wrapped, _ := json.Marshal(`{"task_id":"t2"}`)
	obj, text = decodeToolResult(MessagePart{Result: ptr(string(wrapped))})
	if text != `{"task_id":"t2"}` || obj["task_id"] != "t2" {
		t.Fatalf("wrapped object = %#v/%q", obj, text)
	}

	if obj, text = decodeToolResult(MessagePart{Result: ptr(`"just text"`)}); obj != nil || text != "just text" {
		t.Fatalf("json string = %#v/%q", obj, text)
	}
	if obj, text = decodeToolResult(MessagePart{Result: ptr("raw text")}); obj != nil || text != "raw text" {
		t.Fatalf("raw text = %#v/%q", obj, text)
	}
	if obj, text = decodeToolResult(MessagePart{Result: ptr("{broken")}); obj != nil || text != "{broken" {
		t.Fatalf("broken object = %#v/%q", obj, text)
	}
}

func TestStripContentTypeSuffix(t *testing.T) {
	if got := stripContentTypeSuffix("https://x (text/html)"); got != "https://x" {
		t.Fatalf("suffix = %q", got)
	}
	if got := stripContentTypeSuffix("plain title"); got != "plain title" {
		t.Fatalf("plain = %q", got)
	}
	if got := stripContentTypeSuffix(" (only)"); got != " (only)" {
		t.Fatalf("leading = %q", got)
	}
}

func TestResearchHints(t *testing.T) {
	title, url := researchHints("# Heading\nsee https://example.com/a.\nTitle: ignored")
	if title != "Heading" || url != "https://example.com/a" {
		t.Fatalf("hints = %q/%q", title, url)
	}
	title, url = researchHints("title: Lower Title\nhttps://b.example/x;")
	if title != "Lower Title" || url != "https://b.example/x" {
		t.Fatalf("lower hints = %q/%q", title, url)
	}
	if title, url = researchHints("no hints here"); title != "" || url != "" {
		t.Fatalf("empty hints = %q/%q", title, url)
	}
}

func TestBuildResearchEntry(t *testing.T) {
	ptr := func(s string) *string { return &s }

	// WebFetch: title loses the content-type suffix; the argument URL wins.
	entry, ok := buildResearchEntry("WebFetch", map[string]any{"url": "https://arg.example"},
		MessagePart{Result: ptr(`{"title":"Page (text/html)","output":"# Body https://up.example/x"}`)})
	if !ok {
		t.Fatal("webfetch entry dropped")
	}
	if entry.Title != "Page" || entry.URL != "https://arg.example" {
		t.Fatalf("webfetch = %+v", entry)
	}
	if !strings.Contains(entry.Snippet, "Body") {
		t.Fatalf("snippet = %q", entry.Snippet)
	}

	// WebSearch: the title/URL extracted from the body win over the query.
	entry, ok = buildResearchEntry("WebSearch", map[string]any{"query": "needle"},
		MessagePart{Result: ptr("Title: Result\nhttps://result.example/a")})
	if !ok || entry.Title != "Result" || entry.URL != "https://result.example/a" {
		t.Fatalf("websearch = %+v ok=%v", entry, ok)
	}

	// No output: the query becomes the snippet and title.
	entry, ok = buildResearchEntry("WebSearch", map[string]any{"q": "fallback"}, MessagePart{})
	if !ok || entry.Title != "fallback" || entry.Snippet != "fallback" || entry.URL != "" {
		t.Fatalf("fallback = %+v ok=%v", entry, ok)
	}

	// Nothing usable at all: no entry.
	if _, ok := buildResearchEntry("WebFetch", nil, MessagePart{}); ok {
		t.Fatal("empty research entry should be dropped")
	}
}

func TestSubagentActionFromTool(t *testing.T) {
	cases := []struct {
		tool string
		args map[string]any
		want string
	}{
		{"spawn_agent", nil, subagentActionSpawn},
		{"wait_agent", nil, subagentActionWait},
		{subagentDelegateToolName, map[string]any{"action": "spawn"}, subagentActionSpawn},
		{subagentDelegateToolName, map[string]any{"action": "WAIT"}, subagentActionWait},
		{subagentDelegateToolName, map[string]any{"action": "list"}, subagentActionList},
		{subagentDelegateToolName, map[string]any{"action": "cancel"}, subagentActionCancel},
		{subagentDelegateToolName, map[string]any{"action": "weird"}, subagentActionRun},
		{subagentDelegateToolName, nil, subagentActionRun},
		{"Read", nil, ""},
	}
	for _, tc := range cases {
		if got := subagentActionFromTool(tc.tool, tc.args); got != tc.want {
			t.Errorf("subagentActionFromTool(%q, %v) = %q, want %q", tc.tool, tc.args, got, tc.want)
		}
	}
}

func TestAgentStatus(t *testing.T) {
	ptr := func(s string) *string { return &s }
	obj := func(status string) map[string]any { return map[string]any{"status": status} }

	cases := []struct {
		status string
		want   string
	}{
		{"completed", "done"},
		{"done", "done"},
		{"success", "done"},
		{"error", "failed"},
		{"failed", "failed"},
		{"timeout", "failed"},
		{"cancelled", "cancelled"},
		{"canceled", "cancelled"},
		{"spawned", "running"},
		{"running", "running"},
		{"pending", "running"},
		{"cancel_requested", "running"},
		{"unknown", "running"},
	}
	for _, tc := range cases {
		if got := agentStatus(MessagePart{}, obj(tc.status)); got != tc.want {
			t.Errorf("result status %q = %q, want %q", tc.status, got, tc.want)
		}
	}

	partCases := map[string]string{
		"completed": "done",
		"failed":    "failed",
		"pending":   "running",
		"running":   "running",
		"weird":     "running",
	}
	for status, want := range partCases {
		if got := agentStatus(MessagePart{Status: ptr(status)}, nil); got != want {
			t.Errorf("part status %q = %q, want %q", status, got, want)
		}
	}
	if got := agentStatus(MessagePart{}, nil); got != "running" {
		t.Fatalf("default = %q", got)
	}
}

func TestMergeAgentEntry(t *testing.T) {
	prev := AgentContextAgent{TaskID: "t", Role: "coder", Status: "done", StartedAt: 100}

	// wait/cancel keep the spawn-start time and role.
	for _, action := range []string{subagentActionWait, subagentActionCancel} {
		merged := mergeAgentEntry(prev, AgentContextAgent{TaskID: "t", Role: "", Status: "running", StartedAt: 999}, action)
		if merged.StartedAt != 100 || merged.Role != "coder" {
			t.Errorf("%s merge = %+v", action, merged)
		}
	}

	// A "general" role does not overwrite a specific one; terminal status wins.
	merged := mergeAgentEntry(prev, AgentContextAgent{TaskID: "t", Role: "general", Status: "running"}, subagentActionSpawn)
	if merged.Role != "coder" || merged.Status != "done" {
		t.Fatalf("merge = %+v", merged)
	}
	if got := mergeAgentEntry(prev, AgentContextAgent{TaskID: "t", Role: "", Status: "failed"}, subagentActionSpawn); got.Role != "coder" || got.Status != "failed" {
		t.Fatalf("failed merge = %+v", got)
	}
}

func TestBuildAgentEntry(t *testing.T) {
	msg := ContextSnapshotMessage{ID: "m1", CreatedAt: 1234}
	ptr := func(s string) *string { return &s }

	// task_id and role come from the result envelope.
	agent, ok := buildAgentEntry(subagentActionSpawn, subagentDelegateToolName, msg, 2,
		MessagePart{Result: ptr(`{"task_id":"t1","agent":"reviewer","status":"completed"}`)}, nil)
	if !ok || agent.TaskID != "t1" || agent.Role != "reviewer" || agent.Status != "done" || agent.StartedAt != 1234 {
		t.Fatalf("result-sourced = %+v ok=%v", agent, ok)
	}

	// Without a result, the task id falls back to the arguments and the role to
	// "general".
	agent, ok = buildAgentEntry(subagentActionSpawn, "spawn_agent", msg, 2,
		MessagePart{}, map[string]any{"taskId": "t2"})
	if !ok || agent.TaskID != "t2" || agent.Role != "general" {
		t.Fatalf("arg-sourced = %+v ok=%v", agent, ok)
	}

	// wait/cancel without any task id are error calls and never build a card.
	for _, action := range []string{subagentActionWait, subagentActionCancel} {
		if _, ok := buildAgentEntry(action, "wait_agent", msg, 0, MessagePart{}, nil); ok {
			t.Fatalf("%s without task id built a card", action)
		}
	}

	// A spawn with no id still gets a stable synthetic id.
	agent, ok = buildAgentEntry(subagentActionSpawn, "spawn_agent", msg, 3, MessagePart{}, nil)
	if !ok || agent.TaskID != "spawn_agent:m1:3" {
		t.Fatalf("synthetic = %+v ok=%v", agent, ok)
	}
}

func TestNormalizeContextPath(t *testing.T) {
	if got := normalizeContextPath("", "/ws"); got != "" {
		t.Fatalf("empty = %q", got)
	}
	if got := normalizeContextPath("/ws", "/ws/"); got != "." {
		t.Fatalf("workspace root = %q", got)
	}
	if got := normalizeContextPath("/ws/a/b", "/ws"); got != "a/b" {
		t.Fatalf("workspace child = %q", got)
	}
	if got := normalizeContextPath("./x", ""); got != "x" {
		t.Fatalf("dot slash = %q", got)
	}
	if got := normalizeContextPath("  x  ", ""); got != "x" {
		t.Fatalf("trim = %q", got)
	}
}

func TestContextDir(t *testing.T) {
	cases := map[string]string{
		"/a":    "/",
		"a/b":   "a",
		"a":     ".",
		"a/b/c": "a/b",
	}
	for in, want := range cases {
		if got := contextDir(in); got != want {
			t.Errorf("contextDir(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFirstNonEmptyAndTruncate(t *testing.T) {
	if got := firstNonEmpty("", "  ", "x", "y"); got != "x" {
		t.Fatalf("firstNonEmpty = %q", got)
	}
	if got := firstNonEmpty("", " "); got != "" {
		t.Fatalf("all empty = %q", got)
	}
	if got := truncateRunes("abc", 0); got != "" {
		t.Fatalf("max 0 = %q", got)
	}
	if got := truncateRunes("abc", 5); got != "abc" {
		t.Fatalf("short = %q", got)
	}
	if got := truncateRunes("工具管线", 2); got != "工具" {
		t.Fatalf("long = %q", got)
	}
}

func TestContentOfParts(t *testing.T) {
	if got := contentOfParts(nil); got != "" {
		t.Fatalf("nil = %q", got)
	}
	got := contentOfParts([]MessagePart{
		{Type: PartTypeText, Content: "a"},
		{Type: PartTypeImage, Content: "ignored"},
		{Type: PartTypeText, Content: "b"},
	})
	if got != "ab" {
		t.Fatalf("parts = %q", got)
	}
}

func TestRenderMarkdownEdgeCases(t *testing.T) {
	out := string(RenderMarkdown(ExportConversation{}, nil))
	for _, want := range []string{"未命名会话", "默认模型", "暂无消息"} {
		if !strings.Contains(out, want) {
			t.Fatalf("empty export missing %q:\n%s", want, out)
		}
	}

	status := "running"
	args := `{"path":"a b"}`
	messages := []Message{
		{
			Sender:    Principal{Type: PrincipalUser},
			State:     MessageStateFailed,
			CreatedAt: 1,
			Parts:     []MessagePart{{Type: PartTypeText, Content: "hello"}},
		},
		{
			Sender: Principal{Type: PrincipalAgent},
			State:  MessageStateRecalled,
			Parts: []MessagePart{
				{Type: PartTypeImage},
				{Type: PartTypeCard},
				{Type: PartTypeToolCall, Content: "", Status: &status, Args: &args},
				{Type: "unknown"},
			},
		},
		{
			Sender: Principal{Type: PrincipalAgent},
			State:  MessageStateStreaming,
			Parts:  []MessagePart{{Type: PartTypeToolCall, Content: "Read"}},
		},
		{
			Sender: Principal{Type: PrincipalAgent},
			State:  MessageStateCancelled,
			Parts:  nil,
		},
	}
	out = string(RenderMarkdown(ExportConversation{Title: "T", ID: "id", Model: "m"}, messages))
	for _, want := range []string{
		"（生成失败）", "（已撤回）", "（生成中）", "（已停止）",
		"图片已省略", "卡片内容已省略", "工具调用：`unknown`", "参数：`", "工具调用：`Read`",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("export missing %q:\n%s", want, out)
		}
	}
}

func TestInlineCodeAndSummarizeArgs(t *testing.T) {
	if got := InlineCode("a`b\x01c"); got != "a｀b c" {
		t.Fatalf("InlineCode = %q", got)
	}
	if got := InlineCode("  x  "); got != "x" {
		t.Fatalf("InlineCode trim = %q", got)
	}
	if got := SummarizeArgs("  ", 10); got != "" {
		t.Fatalf("empty args = %q", got)
	}
	if got := SummarizeArgs("{\n  \"a\": 1\n}", 100); got != `{ "a": 1 }` {
		t.Fatalf("collapsed = %q", got)
	}
	if got := SummarizeArgs("abcdef", 3); got != "abc" {
		t.Fatalf("truncated = %q", got)
	}
	if got := TruncateRunes("abc", 0); got != "" {
		t.Fatalf("TruncateRunes 0 = %q", got)
	}
	if got := TruncateRunes("工具", 5); got != "工具" {
		t.Fatalf("TruncateRunes short = %q", got)
	}
	if got := TruncateRunes("工具管线", 2); got != "工具" {
		t.Fatalf("TruncateRunes long = %q", got)
	}
}

func TestRenderXMLikeJSONFields(t *testing.T) {
	body, err := RenderJSON(ExportConversation{ID: "c", Title: "t", Model: "m", SystemPrompt: "sys"}, nil)
	if err != nil {
		t.Fatalf("RenderJSON: %v", err)
	}
	if !strings.Contains(string(body), `"message_count": 0`) {
		t.Fatalf("json = %s", body)
	}
}
