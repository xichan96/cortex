package system

import (
	"context"
	stderrors "errors"
	"strings"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/pkg/errors"
)

func TestTimeToolIdentity(t *testing.T) {
	t.Parallel()

	tool := NewTimeTool()
	var _ types.Tool = tool

	if got := tool.Name(); got != "get_time" {
		t.Fatalf("Name = %q, want get_time", got)
	}
	if got := tool.Description(); strings.TrimSpace(got) == "" {
		t.Fatal("Description is empty")
	}
	if !strings.Contains(tool.Description(), "timezone") {
		t.Fatalf("Description = %q, want it to mention timezone", tool.Description())
	}

	schema := tool.Schema()
	if schema["type"] != "object" {
		t.Fatalf("schema type = %v, want object", schema["type"])
	}
	props, ok := schema["properties"].(map[string]interface{})
	if !ok {
		t.Fatalf("properties = %T, want map", schema["properties"])
	}
	if _, ok := props["timezone"]; !ok {
		t.Fatalf("properties = %v, want a timezone property", props)
	}
	required, ok := schema["required"].([]string)
	if !ok || len(required) != 0 {
		t.Fatalf("required = %v (%T), want empty []string", schema["required"], schema["required"])
	}

	meta := tool.Metadata()
	if meta.SourceNodeName != "time" || meta.ToolType != "system" || meta.IsFromToolkit {
		t.Fatalf("metadata = %+v", meta)
	}
}

func TestTimeToolExecute(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		input        map[string]interface{}
		wantTimezone string
	}{
		{name: "default timezone", input: nil, wantTimezone: "Asia/Hong_Kong"},
		{name: "empty input map", input: map[string]interface{}{}, wantTimezone: "Asia/Hong_Kong"},
		{name: "explicit empty timezone", input: map[string]interface{}{"timezone": ""}, wantTimezone: "Asia/Hong_Kong"},
		{name: "non-string timezone", input: map[string]interface{}{"timezone": 42}, wantTimezone: "Asia/Hong_Kong"},
		{name: "utc", input: map[string]interface{}{"timezone": "UTC"}, wantTimezone: "UTC"},
		{name: "new york", input: map[string]interface{}{"timezone": "America/New_York"}, wantTimezone: "America/New_York"},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			before := time.Now()
			raw, err := NewTimeTool().Execute(context.Background(), tt.input)
			after := time.Now()
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			out, ok := raw.(map[string]interface{})
			if !ok {
				t.Fatalf("result = %T, want map[string]interface{}", raw)
			}
			if out["timezone"] != tt.wantTimezone {
				t.Fatalf("timezone = %v, want %v", out["timezone"], tt.wantTimezone)
			}

			rfc3339, ok := out["time"].(string)
			if !ok {
				t.Fatalf("time = %T, want string", out["time"])
			}
			parsed, err := time.Parse(time.RFC3339, rfc3339)
			if err != nil {
				t.Fatalf("time %q is not RFC3339: %v", rfc3339, err)
			}
			if parsed.Before(before.Add(-2*time.Second)) || parsed.After(after.Add(2*time.Second)) {
				t.Fatalf("time %v is not close to now (%v..%v)", parsed, before, after)
			}
			unix, ok := out["unix"].(int64)
			if !ok {
				t.Fatalf("unix = %T, want int64", out["unix"])
			}
			if unix < before.Unix()-2 || unix > after.Unix()+2 {
				t.Fatalf("unix = %d, want it close to now", unix)
			}
			if parsed.Unix() != unix {
				t.Fatalf("RFC3339 time resolves to unix %d, but unix field is %d", parsed.Unix(), unix)
			}

			formatted, ok := out["formatted"].(string)
			if !ok || formatted == "" {
				t.Fatalf("formatted = %v, want a non-empty string", out["formatted"])
			}
			if _, err := time.Parse("2006-01-02 15:04:05 MST", formatted); err != nil {
				t.Fatalf("formatted %q does not match the documented layout: %v", formatted, err)
			}
		})
	}
}

func TestTimeToolExecuteInvalidTimezone(t *testing.T) {
	t.Parallel()

	raw, err := NewTimeTool().Execute(context.Background(), map[string]interface{}{"timezone": "Not/AZone"})
	if err == nil {
		t.Fatalf("Execute = %v, nil; want error", raw)
	}
	if !stderrors.Is(err, errors.EC_TOOL_PARAMETER_INVALID) {
		t.Fatalf("error = %v, want EC_TOOL_PARAMETER_INVALID", err)
	}
	if !strings.Contains(err.Error(), "invalid timezone") || !strings.Contains(err.Error(), "Not/AZone") {
		t.Fatalf("error = %q, want it to name the invalid timezone", err)
	}
}

func TestTimeToolExecuteHonoursContext(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	raw, err := NewTimeTool().Execute(ctx, nil)
	if raw != nil {
		t.Fatalf("result = %v, want nil", raw)
	}
	if !stderrors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
}
