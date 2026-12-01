package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/xichan96/cortex/agent/types"
	pkgerrors "github.com/xichan96/cortex/pkg/errors"
)

// covStringer renders itself through String.
type covStringer struct{ value string }

func (c covStringer) String() string { return c.value }

func TestNonFatalToolPassthroughMethods(t *testing.T) {
	inner := stubTool{name: "inner", result: "ok"}
	wrapped := WrapNonFatalTool(inner)
	if wrapped.Name() != "inner" || wrapped.Description() != "" {
		t.Fatalf("name/description not forwarded: %q %q", wrapped.Name(), wrapped.Description())
	}
	if wrapped.Schema() != nil {
		t.Fatalf("schema = %#v", wrapped.Schema())
	}
	if md := wrapped.Metadata(); md.ToolType != "" || md.SourceNodeName != "" {
		t.Fatalf("metadata = %+v", md)
	}
}

func TestNonFatalToolHints(t *testing.T) {
	cases := []struct {
		name     string
		toolName string
		err      error
		wantHint bool
	}{
		{"bash not allowed", "Bash", errors.New("command is not allowed here"), true},
		{"execute_command not allowed", "execute_command", errors.New("command is not allowed"), true},
		{"grep missing rg binary", "Grep", errors.New("exec: rg: executable file not found in $PATH"), true},
		{"grep no such file", "Grep", errors.New(`open x: no such file or directory`), true},
		{"plain bash error", "Bash", errors.New("boom"), false},
		{"plain grep error", "Grep", errors.New("boom"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := WrapNonFatalTool(stubTool{name: tc.toolName, err: tc.err}).
				Execute(context.Background(), nil)
			if err != nil {
				t.Fatalf("recoverable error leaked: %v", err)
			}
			m, ok := res.(map[string]interface{})
			if !ok || m["ok"] != false {
				t.Fatalf("result = %#v", res)
			}
			hint, _ := m["hint"].(string)
			if tc.wantHint && hint == "" {
				t.Fatalf("expected a hint, got %#v", m)
			}
			if !tc.wantHint && hint != "" {
				t.Fatalf("unexpected hint %q", hint)
			}
		})
	}
}

func TestNonFatalToolHintNilError(t *testing.T) {
	if got := nonFatalToolHint("Bash", nil); got != "" {
		t.Fatalf("nil error hint = %q", got)
	}
}

func TestClassifyToolErrorNilAndWrapped(t *testing.T) {
	if classifyToolError(nil) != nil {
		t.Fatal("nil must classify to nil")
	}
	wrapped := fmt.Errorf("outer: %w", pkgerrors.NewError(pkgerrors.EC_TOOL_AUTH_ERROR.Code, "bad creds"))
	if !types.IsFatalToolError(classifyToolError(wrapped)) {
		t.Fatal("wrapped auth error must classify as fatal")
	}
}

func TestToolResultLimiterPassthroughMethods(t *testing.T) {
	inner := stubTool{name: "inner", result: "ok"}
	wrapped := WrapToolResultLimiter(inner, 10, 10)
	if wrapped.Name() != "inner" || wrapped.Description() != "" {
		t.Fatalf("metadata not forwarded: %q %q", wrapped.Name(), wrapped.Description())
	}
	md := wrapped.Metadata()
	if wrapped.Schema() != nil || md.ToolType != "" || md.SourceNodeName != "" {
		t.Fatalf("schema/metadata not forwarded: %#v %+v", wrapped.Schema(), md)
	}
}

func TestToolResultLimiterDefaults(t *testing.T) {
	// Non-positive limits fall back to the historical defaults; a small result
	// passes through untouched.
	wrapped := WrapToolResultLimiter(stubTool{name: "t", result: "small"}, 0, 0)
	res, err := wrapped.Execute(context.Background(), nil)
	if err != nil || res != "small" {
		t.Fatalf("result = %v, %v", res, err)
	}
}

func TestToolResultLimiterErrorPassthrough(t *testing.T) {
	sentinel := errors.New("boom")
	_, err := WrapToolResultLimiter(stubTool{name: "t", err: sentinel}, 10, 10).
		Execute(context.Background(), nil)
	if !errors.Is(err, sentinel) {
		t.Fatalf("err = %v, want %v", err, sentinel)
	}
}

func TestToolResultLimiterBytes(t *testing.T) {
	small := []byte("abc")
	res, err := WrapToolResultLimiter(stubTool{name: "t", result: small}, 10, 10).
		Execute(context.Background(), nil)
	if err != nil || len(res.([]byte)) != 3 {
		t.Fatalf("small bytes = %v, %v", res, err)
	}
	large := []byte(strings.Repeat("x", 20))
	res, err = WrapToolResultLimiter(stubTool{name: "t", result: large}, 10, 10).
		Execute(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if m := res.(map[string]interface{}); m["ok"] != false {
		t.Fatalf("large bytes = %#v", res)
	}
}

func TestToolResultLimiterStringer(t *testing.T) {
	// A Stringer whose String() exceeds the cap is rejected before JSON
	// marshalling.
	long := covStringer{value: strings.Repeat("s", 50)}
	res, err := WrapToolResultLimiter(stubTool{name: "t", result: long}, 100, 10).
		Execute(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if m := res.(map[string]interface{}); m["ok"] != false {
		t.Fatalf("long stringer = %#v", res)
	}

	// A short Stringer still goes through the JSON size check.
	short := covStringer{value: "ok"}
	res, err = WrapToolResultLimiter(stubTool{name: "t", result: short}, 100, 10).
		Execute(context.Background(), nil)
	if err != nil {
		t.Fatalf("short stringer: %v", err)
	}
	if _, ok := res.(covStringer); !ok {
		t.Fatalf("short stringer should pass through, got %#v", res)
	}
}

func TestToolResultLimiterMarshalFallback(t *testing.T) {
	// Channels cannot be JSON-marshalled; the limiter falls back to the string
	// representation.
	ch := make(chan int)
	res, err := WrapToolResultLimiter(stubTool{name: "t", result: ch}, 100, 100).
		Execute(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := res.(chan int); !ok {
		t.Fatalf("small fallback should return the original value, got %T", res)
	}

	// When the stringified form also exceeds the cap, the limiter reports an
	// error result instead.
	res, err = WrapToolResultLimiter(stubTool{name: "t", result: ch}, 100, 2).
		Execute(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if m, ok := res.(map[string]interface{}); !ok || m["ok"] != false {
		t.Fatalf("oversized fallback = %#v", res)
	}
}
