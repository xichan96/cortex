package mcp

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	sdkmcp "github.com/mark3labs/mcp-go/mcp"
	sdkserver "github.com/mark3labs/mcp-go/server"
	cerrors "github.com/xichan96/cortex/pkg/errors"
)

// testServer is an in-process streamable-HTTP MCP server exposing an "echo"
// tool and a "fail" tool that returns a tool-level error.
type testServer struct {
	*httptest.Server
	mu      sync.Mutex
	headers []http.Header
}

func newTestMCPServer(t *testing.T) *testServer {
	t.Helper()

	s := sdkserver.NewMCPServer("cortex-test", "1.0.0", sdkserver.WithToolCapabilities(true))

	echo := sdkmcp.NewTool("echo",
		sdkmcp.WithDescription("echoes the input text"),
		sdkmcp.WithString("text", sdkmcp.Required(), sdkmcp.Description("text to echo")),
	)
	s.AddTool(echo, func(_ context.Context, req sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
		return sdkmcp.NewToolResultText("echo: " + req.GetString("text", "")), nil
	})

	fail := sdkmcp.NewTool("fail", sdkmcp.WithDescription("always returns a tool error"))
	s.AddTool(fail, func(context.Context, sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
		return sdkmcp.NewToolResultError("tool failure"), nil
	})

	mcpHandler := sdkserver.NewStreamableHTTPServer(s)
	ts := &testServer{}
	ts.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ts.mu.Lock()
		ts.headers = append(ts.headers, r.Header.Clone())
		ts.mu.Unlock()
		mcpHandler.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	return ts
}

func (ts *testServer) url() string { return ts.URL + "/mcp" }

func (ts *testServer) sawHeader(name, value string) bool {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	for _, header := range ts.headers {
		if header.Get(name) == value {
			return true
		}
	}
	return false
}

func TestToolAccessors(t *testing.T) {
	t.Parallel()

	tool := NewMCPClientTool()
	if tool.Name() != "mcp_client" {
		t.Fatalf("Name() = %q", tool.Name())
	}
	if tool.Description() == "" {
		t.Fatal("Description() is empty")
	}

	schema := tool.Schema()
	if schema["type"] != "object" {
		t.Fatalf("schema type = %v", schema["type"])
	}
	required, _ := schema["required"].([]string)
	if len(required) != 1 || required[0] != "action" {
		t.Fatalf("required = %v", schema["required"])
	}
	props := schema["properties"].(map[string]interface{})
	action := props["action"].(map[string]interface{})
	enum, _ := action["enum"].([]string)
	want := []string{"connect", "list_tools", "call_tool", "disconnect"}
	if len(enum) != len(want) {
		t.Fatalf("action enum = %v", enum)
	}
	for i := range want {
		if enum[i] != want[i] {
			t.Fatalf("action enum = %v", enum)
		}
	}

	meta := tool.Metadata()
	if meta.SourceNodeName != "mcp_client" || meta.ToolType != "mcp" || meta.IsFromToolkit {
		t.Fatalf("Metadata() = %+v", meta)
	}
}

func TestExecuteParameterValidation(t *testing.T) {
	t.Parallel()

	tool := NewMCPClientTool()
	ctx := context.Background()

	tests := []struct {
		name  string
		input map[string]interface{}
		code  *cerrors.Error
	}{
		{"nil input", nil, cerrors.EC_PARAMETER_MISSING},
		{"missing action", map[string]interface{}{"server_url": "x"}, cerrors.EC_PARAMETER_MISSING},
		{"non-string action", map[string]interface{}{"action": 42}, cerrors.EC_PARAMETER_MISSING},
		{"unknown action", map[string]interface{}{"action": "explode"}, cerrors.EC_PARAMETER_INVALID},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := tool.Execute(ctx, tc.input)
			if !errors.Is(err, tc.code) {
				t.Fatalf("err = %v, want code %d", err, tc.code.Code)
			}
		})
	}
}

func TestConnectRequiresServerURL(t *testing.T) {
	t.Parallel()

	tool := NewMCPClientTool()
	_, err := tool.Execute(context.Background(), map[string]interface{}{"action": "connect"})
	if !errors.Is(err, cerrors.EC_PARAMETER_MISSING) {
		t.Fatalf("err = %v, want EC_PARAMETER_MISSING", err)
	}

	_, err = tool.Execute(context.Background(), map[string]interface{}{"action": "connect", "server_url": ""})
	if !errors.Is(err, cerrors.EC_PARAMETER_MISSING) {
		t.Fatalf("empty URL err = %v, want EC_PARAMETER_MISSING", err)
	}
}

func TestConnectRejectsUnsupportedTransport(t *testing.T) {
	t.Parallel()

	tool := NewMCPClientTool()
	_, err := tool.Execute(context.Background(), map[string]interface{}{
		"action":     "connect",
		"server_url": "http://example.invalid/mcp",
		"transport":  "carrier-pigeon",
	})
	if !errors.Is(err, cerrors.EC_MCP_UNSUPPORTED_TRANSPORT) {
		t.Fatalf("err = %v, want EC_MCP_UNSUPPORTED_TRANSPORT", err)
	}
	if _, err := tool.Execute(context.Background(), map[string]interface{}{"action": "list_tools"}); !errors.Is(err, cerrors.EC_MCP_NOT_CONNECTED) {
		t.Fatalf("list after failed connect err = %v, want EC_MCP_NOT_CONNECTED", err)
	}
}

func TestNotConnectedErrors(t *testing.T) {
	t.Parallel()

	tool := NewMCPClientTool()
	ctx := context.Background()

	if _, err := tool.Execute(ctx, map[string]interface{}{"action": "list_tools"}); !errors.Is(err, cerrors.EC_MCP_NOT_CONNECTED) {
		t.Fatalf("list_tools err = %v, want EC_MCP_NOT_CONNECTED", err)
	}
	if _, err := tool.Execute(ctx, map[string]interface{}{"action": "call_tool", "tool_name": "echo"}); !errors.Is(err, cerrors.EC_MCP_NOT_CONNECTED) {
		t.Fatalf("call_tool err = %v, want EC_MCP_NOT_CONNECTED", err)
	}
}

func TestConnectListCallDisconnect(t *testing.T) {
	srv := newTestMCPServer(t)
	tool := NewMCPClientTool()
	ctx := context.Background()

	connectResult, err := tool.Execute(ctx, map[string]interface{}{
		"action":     "connect",
		"server_url": srv.url(),
		"transport":  "http",
		"timeout":    5, // int timeout branch
		"headers":    map[string]interface{}{"X-Test": "yes", "ignored": 42},
	})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	status := connectResult.(map[string]interface{})
	if status["status"] != "connected" || status["server_url"] != srv.url() {
		t.Fatalf("connect result = %v", status)
	}
	if got, _ := status["tool_count"].(int); got != 2 {
		t.Fatalf("tool_count = %v, want 2", status["tool_count"])
	}
	if !srv.sawHeader("X-Test", "yes") {
		t.Error("connect did not send the configured headers")
	}

	listResult, err := tool.Execute(ctx, map[string]interface{}{"action": "list_tools"})
	if err != nil {
		t.Fatalf("list_tools: %v", err)
	}
	tools := listResult.([]map[string]interface{})
	if len(tools) != 2 {
		t.Fatalf("list_tools returned %d tools", len(tools))
	}
	names := map[string]bool{}
	for _, entry := range tools {
		names[entry["name"].(string)] = true
		if entry["description"] == nil || entry["schema"] == nil {
			t.Errorf("tool entry incomplete: %v", entry)
		}
	}
	if !names["echo"] || !names["fail"] {
		t.Fatalf("tool names = %v", names)
	}

	callResult, err := tool.Execute(ctx, map[string]interface{}{
		"action":    "call_tool",
		"tool_name": "echo",
		"arguments": map[string]interface{}{"text": "hello"},
		"timeout":   5.0, // float64 is what JSON decoding produces
	})
	if err != nil {
		t.Fatalf("call_tool: %v", err)
	}
	call := callResult.(map[string]interface{})
	if call["tool"] != "echo" || call["status"] != "success" {
		t.Fatalf("call result = %v", call)
	}
	if call["message"] == nil {
		t.Fatal("call result has no message")
	}

	// A tool-level error is surfaced without a transport failure.
	_, err = tool.Execute(ctx, map[string]interface{}{
		"action":    "call_tool",
		"tool_name": "fail",
	})
	if !errors.Is(err, cerrors.EC_MCP_TOOL_RETURNED_ERROR) {
		t.Fatalf("fail tool err = %v, want EC_MCP_TOOL_RETURNED_ERROR", err)
	}

	// Missing tool_name / arguments fallback.
	if _, err := tool.Execute(ctx, map[string]interface{}{"action": "call_tool"}); !errors.Is(err, cerrors.EC_PARAMETER_MISSING) {
		t.Fatalf("missing tool_name err = %v, want EC_PARAMETER_MISSING", err)
	}
	if _, err := tool.Execute(ctx, map[string]interface{}{"action": "call_tool", "tool_name": "echo"}); err != nil {
		t.Fatalf("call_tool without arguments: %v", err)
	}

	disconnectResult, err := tool.Execute(ctx, map[string]interface{}{"action": "disconnect"})
	if err != nil {
		t.Fatalf("disconnect: %v", err)
	}
	if disconnectResult.(map[string]interface{})["status"] != "disconnected" {
		t.Fatalf("disconnect result = %v", disconnectResult)
	}

	if _, err := tool.Execute(ctx, map[string]interface{}{"action": "list_tools"}); !errors.Is(err, cerrors.EC_MCP_NOT_CONNECTED) {
		t.Fatalf("list after disconnect err = %v, want EC_MCP_NOT_CONNECTED", err)
	}

	// Disconnecting again is a harmless no-op.
	again, err := tool.Execute(ctx, map[string]interface{}{"action": "disconnect"})
	if err != nil {
		t.Fatalf("second disconnect: %v", err)
	}
	if again.(map[string]interface{})["message"] != "no active connection" {
		t.Fatalf("second disconnect = %v", again)
	}
}

func TestConnectReplacesExistingConnection(t *testing.T) {
	srv := newTestMCPServer(t)
	tool := NewMCPClientTool()
	ctx := context.Background()

	first, err := tool.Execute(ctx, map[string]interface{}{
		"action": "connect", "server_url": srv.url(), "transport": "http",
	})
	if err != nil {
		t.Fatalf("first connect: %v", err)
	}
	second, err := tool.Execute(ctx, map[string]interface{}{
		"action": "connect", "server_url": srv.url(), "transport": "http", "timeout": 5.0,
	})
	if err != nil {
		t.Fatalf("second connect: %v", err)
	}
	if second.(map[string]interface{})["status"] != "connected" {
		t.Fatalf("second connect = %v", second)
	}
	_ = first
}

func TestConnectFailsAgainstBadEndpoint(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.NotFound(w, nil)
	}))
	defer srv.Close()

	tool := NewMCPClientTool()
	_, err := tool.Execute(context.Background(), map[string]interface{}{
		"action":     "connect",
		"server_url": srv.URL,
		"transport":  "http",
		"timeout":    5,
	})
	if err == nil {
		t.Fatal("connect against a non-MCP endpoint should fail")
	}
	if _, err := tool.Execute(context.Background(), map[string]interface{}{"action": "list_tools"}); !errors.Is(err, cerrors.EC_MCP_NOT_CONNECTED) {
		t.Fatalf("list after failed connect err = %v, want EC_MCP_NOT_CONNECTED", err)
	}
}
