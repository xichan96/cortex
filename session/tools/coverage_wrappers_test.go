package tools

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/xichan96/cortex/agent/types"
	agentutils "github.com/xichan96/cortex/agent/utils"
)

func TestApprovalAndLoopErrors(t *testing.T) {
	if got := (&ApprovalRejectedError{ToolName: "Bash"}).Error(); got != "tool 'Bash' was rejected by user" {
		t.Fatalf("named approval error = %q", got)
	}
	if got := (&ApprovalRejectedError{}).Error(); got != "tool approval was rejected by user" {
		t.Fatalf("anonymous approval error = %q", got)
	}
	var approval types.FatalToolErrorKind = &ApprovalRejectedError{ToolName: "x"}
	approval.FatalToolErrorKind()

	if got := (&LoopDetectedError{ToolName: "Bash", Suggestion: "change strategy"}).Error(); got != "Loop detected with tool Bash. change strategy" {
		t.Fatalf("loop error = %q", got)
	}
	var loop types.FatalToolErrorKind = &LoopDetectedError{ToolName: "x"}
	loop.FatalToolErrorKind()
}

func TestWrapLoopDetectionNoOps(t *testing.T) {
	tool := &MockTool{name: "t", result: "ok"}
	if got := WrapLoopDetection(nil, "s", &scriptedDetector{}, nil); got != nil {
		t.Fatal("nil tool must stay nil")
	}
	if got := WrapLoopDetection(tool, "", &scriptedDetector{}, nil); got != tool {
		t.Fatal("empty session must return the inner tool")
	}
	if got := WrapLoopDetection(tool, "s", nil, nil); got != tool {
		t.Fatal("nil detector must return the inner tool")
	}
}

func TestLoopDetectingToolForwardsMetadata(t *testing.T) {
	inner := &MockTool{name: "Read", result: "ok"}
	wrapped := WrapLoopDetection(inner, "s", &scriptedDetector{}, nil)
	if wrapped.Name() != "Read" || wrapped.Description() != inner.Description() {
		t.Fatalf("name/description = %q %q", wrapped.Name(), wrapped.Description())
	}
	if wrapped.Schema() != nil {
		t.Fatalf("schema = %#v", wrapped.Schema())
	}
	if md := wrapped.Metadata(); md.ToolType != "" {
		t.Fatalf("metadata = %+v", md)
	}
}

func TestLoopDetectContent(t *testing.T) {
	cases := []struct {
		name     string
		toolName string
		input    map[string]interface{}
		want     string
	}{
		{"bash command", "Bash", map[string]interface{}{"command": "ls -la"}, "ls -la"},
		{"execute_command", "execute_command", map[string]interface{}{"command": "cat x"}, "cat x"},
		{"command tool", "command", map[string]interface{}{"command": "pwd"}, "pwd"},
		{"bash empty command falls back", "Bash", map[string]interface{}{"command": ""}, `{"command":""}`},
		{"nil input", "Read", nil, ""},
		{"json input", "Read", map[string]interface{}{"path": "a"}, `{"path":"a"}`},
		{"unmarshalable input", "Read", map[string]interface{}{"ch": make(chan int)}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := loopDetectContent(tc.toolName, tc.input)
			if tc.name == "unmarshalable input" {
				if got == "" {
					t.Fatal("fallback content must not be empty")
				}
				return
			}
			if got != tc.want {
				t.Fatalf("loopDetectContent = %q, want %q", got, tc.want)
			}
		})
	}
}

// scriptedDetector returns a fixed result and records every observation.
type scriptedDetector struct {
	result   agentutils.LoopDetectResult
	detected int
	recorded []agentutils.LoopDetectAction
	hashes   []string
}

func (d *scriptedDetector) Detect(context.Context, string, agentutils.LoopDetectAction) *agentutils.LoopDetectResult {
	d.detected++
	r := d.result
	return &r
}
func (d *scriptedDetector) Record(_ string, action agentutils.LoopDetectAction) {
	d.recorded = append(d.recorded, action)
}
func (d *scriptedDetector) RecordWithResult(_ string, action agentutils.LoopDetectAction, hash string) {
	d.recorded = append(d.recorded, action)
	d.hashes = append(d.hashes, hash)
}
func (d *scriptedDetector) Reset(string) {}
func (d *scriptedDetector) GetStats(string) agentutils.LoopDetectStats {
	return agentutils.LoopDetectStats{}
}

func TestLoopDetectingToolCriticalLoop(t *testing.T) {
	sender := &recordingSender{}
	detector := &scriptedDetector{result: agentutils.LoopDetectResult{
		IsLoop:     true,
		Level:      "critical",
		Suggestion: "stop repeating",
	}}
	inner := &MockTool{name: "Bash", result: "ok"}
	wrapped := WrapLoopDetection(inner, "s1", detector, sender)

	_, err := wrapped.Execute(context.Background(), map[string]interface{}{"command": "ls"})
	if err == nil {
		t.Fatal("critical loop must return an error")
	}
	var loopErr *LoopDetectedError
	if !errors.As(err, &loopErr) {
		t.Fatalf("err = %T, want *LoopDetectedError", err)
	}
	if !types.IsFatalToolError(err) {
		t.Fatal("loop error must be fatal")
	}
	if len(detector.recorded) != 1 || detector.recorded[0].Content != "ls" {
		t.Fatalf("recorded = %+v", detector.recorded)
	}
	if len(sender.calls) != 1 || sender.lastErr == "" {
		t.Fatalf("sender = %+v", sender)
	}
}

func TestLoopDetectingToolCriticalLoopWithoutSender(t *testing.T) {
	detector := &scriptedDetector{result: agentutils.LoopDetectResult{IsLoop: true, Level: "critical"}}
	wrapped := WrapLoopDetection(&MockTool{name: "Read", result: "ok"}, "s1", detector, nil)
	if _, err := wrapped.Execute(context.Background(), nil); err == nil {
		t.Fatal("critical loop must error")
	}
}

func TestLoopDetectingToolWarning(t *testing.T) {
	detector := &scriptedDetector{result: agentutils.LoopDetectResult{
		IsWarning:  true,
		Suggestion: "you are repeating yourself",
	}}
	wrapped := WrapLoopDetection(&MockTool{name: "Read", result: "payload"}, "s1", detector, nil)

	res, err := wrapped.Execute(context.Background(), map[string]interface{}{"path": "a"})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	m, ok := res.(map[string]interface{})
	if !ok {
		t.Fatalf("warning result = %#v", res)
	}
	if m["ok"] != true || m["warning"] != "you are repeating yourself" || m["result"] != "payload" {
		t.Fatalf("warning result = %#v", m)
	}
}

func TestLoopDetectingToolRecordsResultHash(t *testing.T) {
	// String results hash their bytes.
	detector := &scriptedDetector{}
	wrapped := WrapLoopDetection(&MockTool{name: "Read", result: "text"}, "s1", detector, nil)
	if _, err := wrapped.Execute(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if len(detector.hashes) != 1 || len(detector.hashes[0]) != 16 {
		t.Fatalf("hashes = %v", detector.hashes)
	}

	// Non-string results hash their formatted form.
	detector = &scriptedDetector{}
	wrapped = WrapLoopDetection(&MockTool{name: "Read", result: map[string]int{"a": 1}}, "s1", detector, nil)
	if _, err := wrapped.Execute(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if len(detector.hashes) != 1 || len(detector.hashes[0]) != 16 {
		t.Fatalf("hashes = %v", detector.hashes)
	}

	// A nil result records an empty hash.
	detector = &scriptedDetector{}
	wrapped = WrapLoopDetection(&MockTool{name: "Read", result: nil}, "s1", detector, nil)
	if _, err := wrapped.Execute(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if len(detector.hashes) != 1 || detector.hashes[0] != "" {
		t.Fatalf("hashes = %v", detector.hashes)
	}
}

func TestLoopDetectingToolInnerError(t *testing.T) {
	sentinel := fmt.Errorf("inner failure")
	detector := &scriptedDetector{}
	wrapped := WrapLoopDetection(&MockTool{name: "Read", err: sentinel}, "s1", detector, nil)
	_, err := wrapped.Execute(context.Background(), nil)
	if !errors.Is(err, sentinel) {
		t.Fatalf("err = %v, want %v", err, sentinel)
	}
	if len(detector.recorded) != 1 {
		t.Fatalf("error result should still be recorded: %+v", detector.recorded)
	}
	if detector.hashes[0] != "" {
		t.Fatalf("error result must hash empty, got %q", detector.hashes[0])
	}
}
