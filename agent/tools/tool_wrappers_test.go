package tools

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/xichan96/cortex/agent/types"
	pkgerrors "github.com/xichan96/cortex/pkg/errors"
)

type stubTool struct {
	name   string
	result interface{}
	err    error
}

func (t stubTool) Name() string                   { return t.name }
func (t stubTool) Description() string            { return "" }
func (t stubTool) Schema() map[string]interface{} { return nil }
func (t stubTool) Metadata() types.ToolMetadata   { return types.ToolMetadata{} }

func (t stubTool) Execute(context.Context, map[string]interface{}) (interface{}, error) {
	return t.result, t.err
}

func TestWrapNonFatalTool(t *testing.T) {
	tests := []struct {
		name    string
		tool    types.Tool
		wantNil bool
		wantErr bool
	}{
		{name: "nil", tool: nil, wantNil: true},
		{name: "success passes through", tool: stubTool{name: "Read", result: "ok"}},
		{
			name: "recoverable error becomes result",
			tool: stubTool{name: "Read", err: errors.New("file not found")},
			// covered below by inspecting the map
		},
		{
			name:    "fatal error passes through",
			tool:    stubTool{name: "Read", err: &types.FatalToolError{Err: errors.New("bad input"), Reason: "validation"}},
			wantErr: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			wrapped := WrapNonFatalTool(tc.tool)
			if tc.wantNil {
				if wrapped != nil {
					t.Fatal("nil tool must stay nil")
				}
				return
			}
			res, err := wrapped.Execute(context.Background(), nil)
			switch {
			case tc.wantErr:
				if err == nil || !types.IsFatalToolError(err) {
					t.Fatalf("err = %v, want fatal passthrough", err)
				}
			case tc.tool.(stubTool).err != nil:
				if err != nil {
					t.Fatalf("recoverable err = %v", err)
				}
				m, ok := res.(map[string]interface{})
				if !ok || m["ok"] != false || m["tool"] != "Read" {
					t.Fatalf("result = %#v", res)
				}
			default:
				if err != nil || res != "ok" {
					t.Fatalf("result = %v, err = %v", res, err)
				}
			}
		})
	}
}

func TestWrapToolResultLimiter(t *testing.T) {
	long := strings.Repeat("x", 11)
	tests := []struct {
		name      string
		tool      types.Tool
		maxBytes  int
		maxString int
		wantLen   bool // expectation: over-limit result
	}{
		{name: "nil", tool: nil},
		{name: "string under limit", tool: stubTool{name: "t", result: "short"}, maxString: 10},
		{name: "string over limit", tool: stubTool{name: "t", result: long}, maxString: 10, wantLen: true},
		{name: "json object over limit", tool: stubTool{name: "t", result: map[string]string{"k": "0123456789"}}, maxBytes: 5, wantLen: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			wrapped := WrapToolResultLimiter(tc.tool, tc.maxBytes, tc.maxString)
			if tc.tool == nil {
				if wrapped != nil {
					t.Fatal("nil tool must stay nil")
				}
				return
			}
			res, err := wrapped.Execute(context.Background(), nil)
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			m, isMap := res.(map[string]interface{})
			if tc.wantLen {
				if !isMap || m["ok"] != false {
					t.Fatalf("over-limit result = %#v", res)
				}
				return
			}
			if isMap {
				t.Fatalf("under-limit result should pass through, got %#v", res)
			}
		})
	}
}

func TestWrapNonFatalToolHonorsCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := WrapNonFatalTool(stubTool{name: "t", err: errors.New("boom")}).Execute(ctx, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestClassifyToolErrorE7(t *testing.T) {
	fatalCodes := []int{
		pkgerrors.EC_TOOL_AUTH_ERROR.Code,
		pkgerrors.EC_MCP_NOT_CONNECTED.Code,
		pkgerrors.EC_MCP_CLIENT_INIT_FAILED.Code,
		pkgerrors.EC_MCP_CLIENT_START_FAILED.Code,
		pkgerrors.EC_MCP_CLIENT_CREATE_FAILED.Code,
	}
	for _, code := range fatalCodes {
		err := pkgerrors.NewError(code, "state error")
		if classified := classifyToolError(err); !types.IsFatalToolError(classified) {
			t.Errorf("code %d should be fatal, got recoverable: %v", code, classified)
		}
	}

	recoverable := []error{
		pkgerrors.NewError(pkgerrors.EC_MCP_TOOL_RETURNED_ERROR.Code, "server hiccup"),
		pkgerrors.NewError(pkgerrors.EC_MCP_CALL_TOOL_FAILED.Code, "call failed"),
	}
	for _, err := range recoverable {
		if classified := classifyToolError(err); types.IsFatalToolError(classified) {
			t.Errorf("%v should stay recoverable, got fatal", err)
		}
	}

	if classified := classifyToolError(errors.New("plain")); classified.Error() != "plain" {
		t.Errorf("plain error should pass through unchanged")
	}
}
