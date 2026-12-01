package mcp

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"github.com/xichan96/cortex/agent/types"
	cerrors "github.com/xichan96/cortex/pkg/errors"
)

// newTestMCPServer builds an in-process MCP server with a few tools exercising
// the success, error-result and raw-schema paths of the client.
func newTestMCPServer() *server.MCPServer {
	s := server.NewMCPServer("cortex-test", "1.0.0")

	echo := mcp.NewTool("echo",
		mcp.WithDescription("echo back text"),
		mcp.WithString("text", mcp.Description("text to echo")),
	)
	s.AddTool(echo, func(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args, _ := req.Params.Arguments.(map[string]any)
		text, _ := args["text"].(string)
		return mcp.NewToolResultText("echo: " + text), nil
	})

	boom := mcp.NewTool("boom", mcp.WithDescription("always fails"))
	s.AddTool(boom, func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return mcp.NewToolResultError("kaboom"), nil
	})

	// A tool registered without an input schema exercises the client's
	// default-schema branch in refreshTools.
	s.AddTool(mcp.Tool{Name: "raw"}, func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return mcp.NewToolResultText("raw"), nil
	})

	return s
}

func startMCPServer(t *testing.T) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(server.NewStreamableHTTPServer(newTestMCPServer()))
	t.Cleanup(ts.Close)
	return ts
}

func TestClientConnectCallToolDisconnect(t *testing.T) {
	ts := startMCPServer(t)
	c := NewClient(ts.URL, "http", map[string]string{"X-Test": "1"})
	ctx := context.Background()

	if err := c.Connect(ctx); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if !c.IsConnected() {
		t.Fatal("client not connected after Connect")
	}
	// Connect is idempotent while already connected.
	if err := c.Connect(ctx); err != nil {
		t.Fatalf("second Connect: %v", err)
	}

	tools := c.GetTools()
	if len(tools) != 3 {
		t.Fatalf("got %d tools, want 3", len(tools))
	}

	var echo, boom types.Tool
	for _, tool := range tools {
		switch tool.Name() {
		case "echo":
			echo = tool
		case "boom":
			boom = tool
		case "raw":
			if meta := tool.Metadata(); meta.ToolType != "mcp" {
				t.Fatalf("raw metadata = %+v", meta)
			}
		}
	}
	if echo == nil || boom == nil {
		t.Fatal("expected echo and boom tools to be registered")
	}

	res, err := echo.Execute(ctx, map[string]interface{}{"text": "hi"})
	if err != nil {
		t.Fatalf("echo Execute: %v", err)
	}
	out, ok := res.(map[string]interface{})
	if !ok {
		t.Fatalf("echo result type = %T", res)
	}
	if out["status"] != "success" || out["tool"] != "echo" {
		t.Fatalf("echo result = %#v", out)
	}
	if connected, _ := echo.Metadata().Extra["client_connected"].(bool); !connected {
		t.Fatal("metadata should report a connected client")
	}

	if _, err := boom.Execute(ctx, nil); !errors.Is(err, cerrors.EC_MCP_TOOL_RETURNED_ERROR) {
		t.Fatalf("boom Execute err = %v, want EC_MCP_TOOL_RETURNED_ERROR", err)
	}

	// Unknown tool: the server rejects the call and the client wraps it.
	if _, err := c.CallTool(ctx, "missing", nil); !errors.Is(err, cerrors.EC_MCP_CALL_TOOL_FAILED) {
		t.Fatalf("unknown CallTool err = %v, want EC_MCP_CALL_TOOL_FAILED", err)
	}

	if err := c.Disconnect(ctx); err != nil {
		t.Fatalf("Disconnect: %v", err)
	}
	if c.IsConnected() {
		t.Fatal("client still connected after Disconnect")
	}
	if got := c.GetTools(); len(got) != 0 {
		t.Fatalf("tools after Disconnect = %d, want 0", len(got))
	}
	if err := c.Disconnect(ctx); err != nil {
		t.Fatalf("second Disconnect: %v", err)
	}
}

func TestClientConnectFailureWrapped(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unavailable", http.StatusInternalServerError)
	}))
	defer ts.Close()

	c := NewClient(ts.URL, "http", nil)
	err := c.Connect(context.Background())
	if !errors.Is(err, cerrors.EC_MCP_CLIENT_INIT_FAILED) {
		t.Fatalf("Connect err = %v, want EC_MCP_CLIENT_INIT_FAILED", err)
	}
	if c.IsConnected() {
		t.Fatal("client reports connected after failed Initialize")
	}
}

func TestRefreshToolsRequiresClient(t *testing.T) {
	c := NewClient("http://example.invalid/mcp", "http", nil)
	if err := c.refreshTools(context.Background()); !errors.Is(err, cerrors.EC_MCP_NO_ACTIVE_CLIENT) {
		t.Fatalf("refreshTools err = %v, want EC_MCP_NO_ACTIVE_CLIENT", err)
	}
}
