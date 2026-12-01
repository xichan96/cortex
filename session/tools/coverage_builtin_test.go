package tools

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/xichan96/cortex/agent/types"
)

// plainRecordingTool captures the input it receives. It deliberately does not
// implement ConcurrencySafeProvider.
type plainRecordingTool struct {
	name     string
	input    map[string]interface{}
	result   interface{}
	err      error
	executed int
}

func (t *plainRecordingTool) Name() string        { return t.name }
func (t *plainRecordingTool) Description() string { return "recording " + t.name }
func (t *plainRecordingTool) Schema() map[string]interface{} {
	return map[string]interface{}{"type": "object"}
}
func (t *plainRecordingTool) Metadata() types.ToolMetadata {
	return types.ToolMetadata{ToolType: "builtin"}
}
func (t *plainRecordingTool) Execute(_ context.Context, input map[string]interface{}) (interface{}, error) {
	t.executed++
	t.input = input
	return t.result, t.err
}

// safeRecordingTool additionally implements ConcurrencySafeProvider.
type safeRecordingTool struct {
	plainRecordingTool
	safe func(map[string]interface{}) bool
}

func (t *safeRecordingTool) IsConcurrencySafe(input map[string]interface{}) bool {
	if t.safe == nil {
		return false
	}
	return t.safe(input)
}

func TestBashToolWrapperTranslatesBackgroundFlag(t *testing.T) {
	rec := &plainRecordingTool{name: "Bash", result: "ok"}
	wrapper := &bashToolWrapper{tool: rec}

	input := map[string]interface{}{"command": "sleep 1", "run_in_background": true}
	if _, err := wrapper.Execute(context.Background(), input); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got, _ := rec.input["background"].(bool); !got {
		t.Fatalf("run_in_background not translated: %#v", rec.input)
	}
	if _, mutated := input["background"]; mutated {
		t.Fatalf("caller input must not be mutated: %#v", input)
	}
	if _, ok := input["run_in_background"]; !ok {
		t.Fatalf("caller input lost run_in_background: %#v", input)
	}
}

func TestBashToolWrapperKeepsExplicitBackground(t *testing.T) {
	rec := &plainRecordingTool{name: "Bash", result: "ok"}
	wrapper := &bashToolWrapper{tool: rec}
	input := map[string]interface{}{
		"command":           "x",
		"run_in_background": true,
		"background":        false,
	}
	if _, err := wrapper.Execute(context.Background(), input); err != nil {
		t.Fatal(err)
	}
	if got, _ := rec.input["background"].(bool); got {
		t.Fatalf("explicit background should win: %#v", rec.input)
	}
}

func TestBashToolWrapperPassesInputWithoutBackgroundFlag(t *testing.T) {
	rec := &plainRecordingTool{name: "Bash", result: "ok"}
	wrapper := &bashToolWrapper{tool: rec}
	if _, err := wrapper.Execute(context.Background(), map[string]interface{}{"command": "ls"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := rec.input["background"]; ok {
		t.Fatalf("unexpected background key: %#v", rec.input)
	}
}

func TestBashToolWrapperMetadataAndSafety(t *testing.T) {
	dir := t.TempDir()
	tool := NewBashTool(dir)
	md := tool.Metadata()
	if md.SourceNodeName != "Bash" {
		t.Fatalf("SourceNodeName = %q", md.SourceNodeName)
	}
	if v, _ := md.Extra["no_cache"].(bool); !v {
		t.Fatalf("no_cache missing: %+v", md.Extra)
	}
	if md.ConcurrencySafe || md.ExecutionMode != types.ExecutionModeSequential {
		t.Fatalf("Bash must be a sequential barrier: %+v", md)
	}
	if tool.Description() == "" {
		t.Fatal("description should be forwarded")
	}

	// The real command tool decides safety per invocation.
	if safe := NewBashTool(dir).(*bashToolWrapper).IsConcurrencySafe(map[string]interface{}{"command": "ls -la"}); !safe {
		t.Fatal("read-only Bash invocation should be concurrency safe")
	}

	safe := &safeRecordingTool{safe: func(input map[string]interface{}) bool {
		ro, _ := input["ro"].(bool)
		return ro
	}}
	wrapper := &bashToolWrapper{tool: safe}
	if !wrapper.IsConcurrencySafe(map[string]interface{}{"ro": true}) {
		t.Fatal("provider says safe, wrapper said unsafe")
	}
	if wrapper.IsConcurrencySafe(map[string]interface{}{"ro": false}) {
		t.Fatal("provider says unsafe, wrapper said safe")
	}

	// A tool without the provider interface is never safe.
	if (&bashToolWrapper{tool: &plainRecordingTool{}}).IsConcurrencySafe(nil) {
		t.Fatal("plain tool must not be concurrency safe")
	}
}

func TestDeferredMCPTool(t *testing.T) {
	inner := &plainRecordingTool{name: "mcp_thing", result: "value"}
	wrapped := NewDeferredMCPTool(inner)

	if wrapped.Name() != "mcp_thing" || wrapped.Description() != "recording mcp_thing" {
		t.Fatalf("name/description not forwarded")
	}
	if wrapped.Schema()["type"] != "object" {
		t.Fatalf("schema = %#v", wrapped.Schema())
	}
	res, err := wrapped.Execute(context.Background(), map[string]interface{}{"a": 1})
	if err != nil || res != "value" {
		t.Fatalf("Execute = %v, %v", res, err)
	}
	if inner.input["a"] != 1 {
		t.Fatalf("input not forwarded: %#v", inner.input)
	}
	md := wrapped.Metadata()
	if md.Exposure != types.ExposureDeferred {
		t.Fatalf("exposure = %q", md.Exposure)
	}
	// The wrapped tool must be untouched.
	if inner.Metadata().Exposure != "" {
		t.Fatal("wrapping mutated the shared tool metadata")
	}
}

func TestBuiltinConstructors(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		name string
		tool types.Tool
		want string
	}{
		{"read", NewReadFileTool(dir), "Read"},
		{"write", NewWriteFileTool(dir), "Write"},
		{"edit", NewEditFileTool(dir), "Edit"},
		{"question", NewQuestionTool(), "question"},
		{"job kill", NewJobKillTool(), "job_kill"},
		{"job output", NewJobOutputTool(), "job_output"},
		{"todo", NewTodoTool(), "todo"},
		{"mcp client", NewMCPClientTool(), "mcp_client"},
	}
	for _, tc := range cases {
		if tc.tool == nil {
			t.Errorf("%s: nil tool", tc.name)
			continue
		}
		if got := tc.tool.Name(); got != tc.want {
			t.Errorf("%s: Name = %q, want %q", tc.name, got, tc.want)
		}
		if tc.tool.Schema() == nil {
			t.Errorf("%s: nil schema", tc.name)
		}
	}
}

func TestRegistryHelpers(t *testing.T) {
	reg := NewRegistry()
	if reg == nil {
		t.Fatal("NewRegistry returned nil")
	}
	if err := reg.Register(&plainRecordingTool{name: "t"}); err != nil {
		t.Fatal(err)
	}

	if got := ToolError("boom").Error(); got != "boom" {
		t.Fatalf("ToolError = %q", got)
	}
	if err := ErrToolNotFound("Read"); err == nil || !strings.Contains(err.Error(), "Read") {
		t.Fatalf("ErrToolNotFound = %v", err)
	}
	if err := ErrToolAlreadyRegistered("Read"); err == nil || !strings.Contains(err.Error(), "already") {
		t.Fatalf("ErrToolAlreadyRegistered = %v", err)
	}
}

// recordingSender captures every callback the adapter emits.
type recordingSender struct {
	calls   []string
	lastErr string
	lastRes string
}

func (s *recordingSender) SendToolCall(sessionID, toolCallID, toolName string, input map[string]interface{}) {
	s.calls = append(s.calls, "call:"+sessionID+":"+toolCallID+":"+toolName)
}
func (s *recordingSender) SendToolResult(sessionID, toolCallID, toolName string, result string) {
	s.lastRes = result
	s.calls = append(s.calls, "result:"+sessionID+":"+toolCallID+":"+toolName)
}
func (s *recordingSender) SendToolError(sessionID, toolCallID, toolName string, err string) {
	s.lastErr = err
	s.calls = append(s.calls, "error:"+sessionID+":"+toolCallID+":"+toolName)
}

func TestToolCallbackAdapter(t *testing.T) {
	sender := &recordingSender{}
	adapter := &ToolCallbackAdapter{SessionID: "s1", Sender: sender}

	adapter.OnToolCall("Read", "c1", map[string]interface{}{"path": "a"})
	adapter.OnToolInputStart("Read", "c1", nil)
	adapter.OnToolInputEnd("Read", "c1", nil)
	adapter.OnToolResult("Read", "c1", "hello")
	adapter.OnToolError("Read", "c1", errors.New("bad\ninput"))

	want := []string{"call:s1:c1:Read", "result:s1:c1:Read", "error:s1:c1:Read"}
	if len(sender.calls) != len(want) {
		t.Fatalf("calls = %v", sender.calls)
	}
	for i := range want {
		if sender.calls[i] != want[i] {
			t.Fatalf("calls = %v, want %v", sender.calls, want)
		}
	}
	if sender.lastRes != "hello" {
		t.Fatalf("result = %q", sender.lastRes)
	}
	// NormalizeToolError keeps only the first line.
	if sender.lastErr != "bad" {
		t.Fatalf("error = %q", sender.lastErr)
	}
}

func TestToolCallbackAdapterNilSender(t *testing.T) {
	adapter := &ToolCallbackAdapter{}
	adapter.OnToolCall("t", "c", nil)
	adapter.OnToolResult("t", "c", "x")
	adapter.OnToolError("t", "c", errors.New("x"))
	adapter.OnToolInputStart("t", "c", nil)
	adapter.OnToolInputEnd("t", "c", nil)
}
