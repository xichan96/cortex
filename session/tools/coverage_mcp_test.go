package tools

import (
	"context"
	"encoding/json"
	"testing"

	mcpclient "github.com/xichan96/cortex/agent/mcp"
	"github.com/xichan96/cortex/agent/types"
)

// disconnectedClient builds an MCPClient whose underlying client has never
// connected; every call fails fast without touching the network.
func disconnectedClient(serverName string) *MCPClient {
	return &MCPClient{
		client: mcpclient.NewClient("http://127.0.0.1:1", "http", nil),
		config: &ServerConfig{Name: serverName, URL: "http://127.0.0.1:1"},
		tools: map[string]ToolInfo{
			serverName + "_tool": {Name: serverName + "_tool", Description: "d", InputSchema: json.RawMessage(`{"type":"object"}`)},
		},
		mcpTools: []types.Tool{&plainRecordingTool{name: serverName + "_tool"}},
	}
}

func TestMCPManagerServerLifecycle(t *testing.T) {
	m := NewMCPManager()
	ctx := context.Background()

	// Duplicate name is rejected before any connect attempt.
	m.servers["dup"] = &MCPClient{}
	if err := m.AddServer(ctx, "dup", &ServerConfig{Name: "dup"}); err == nil {
		t.Fatal("duplicate AddServer must error")
	}

	// Unsupported transport fails during Connect without network I/O.
	err := m.AddServer(ctx, "bad", &ServerConfig{Name: "bad", URL: "http://127.0.0.1:1", Transport: "bogus"})
	if err == nil {
		t.Fatal("unsupported transport must error")
	}

	m.servers["real"] = disconnectedClient("real")

	if _, ok := m.GetServer("real"); !ok {
		t.Fatal("GetServer(real) missing")
	}
	if _, ok := m.GetServer("missing"); ok {
		t.Fatal("GetServer(missing) should be absent")
	}

	servers := m.ListServers()
	if len(servers) != 2 {
		t.Fatalf("ListServers = %v", servers)
	}

	if err := m.RemoveServer("missing"); err == nil {
		t.Fatal("RemoveServer(missing) must error")
	}
	if err := m.RemoveServer("real"); err != nil {
		t.Fatalf("RemoveServer: %v", err)
	}
	if _, ok := m.GetServer("real"); ok {
		t.Fatal("server survived removal")
	}
}

func TestMCPManagerAggregatesTools(t *testing.T) {
	m := NewMCPManager()
	m.servers["a"] = disconnectedClient("a")
	m.servers["b"] = disconnectedClient("b")

	all := m.GetAllMCPTools()
	if len(all) != 2 {
		t.Fatalf("GetAllMCPTools = %d", len(all))
	}
	listed := m.ListTools()
	if len(listed) != 2 {
		t.Fatalf("ListTools = %v", listed)
	}
	for _, name := range []string{"a", "b"} {
		got := listed[name]
		if len(got) != 1 || got[0].Name != name+"_tool" {
			t.Fatalf("ListTools[%q] = %+v", name, got)
		}
	}

	client, _ := m.GetServer("a")
	if tools := client.ListTools(); len(tools) != 1 || tools[0].Name != "a_tool" {
		t.Fatalf("MCPClient.ListTools = %+v", tools)
	}
	if cfg := client.GetConfig(); cfg == nil || cfg.Name != "a" {
		t.Fatalf("GetConfig = %+v", cfg)
	}

	if _, err := client.ExecuteTool(context.Background(), "a_tool", nil); err == nil {
		t.Fatal("ExecuteTool on a disconnected client must error")
	}

	m.Close()
	if len(m.ListServers()) != 0 {
		t.Fatal("Close must clear servers")
	}
}

func TestMCPStreamHandlerExecuteErrors(t *testing.T) {
	m := NewMCPManager()
	h := NewMCPStreamHandler(m, "session-1")

	var notifications []MCPServerNotification
	var errorsSeen []error
	h.SetOnToolCall(func(n MCPServerNotification) { notifications = append(notifications, n) })
	h.SetOnError(func(err error) { errorsSeen = append(errorsSeen, err) })

	// Unknown server.
	if _, err := h.Execute(context.Background(), "missing", "tool", nil); err == nil {
		t.Fatal("unknown server must error")
	}

	// Known but disconnected server: start + error notifications fire and the
	// underlying error is returned.
	m.servers["srv"] = disconnectedClient("srv")
	if _, err := h.Execute(context.Background(), "srv", "srv_tool", nil); err == nil {
		t.Fatal("disconnected server call must error")
	}
	if len(errorsSeen) != 1 {
		t.Fatalf("onError calls = %d", len(errorsSeen))
	}
	if len(notifications) != 2 {
		t.Fatalf("notifications = %+v", notifications)
	}
	if notifications[0].Type != "tool_start" || notifications[0].State != "pending" || notifications[0].SessionID != "session-1" {
		t.Fatalf("start notification = %+v", notifications[0])
	}
	if notifications[1].Type != "tool_error" || notifications[1].State != "error" || notifications[1].Error == "" {
		t.Fatalf("error notification = %+v", notifications[1])
	}
}

func TestMCPStreamHandlerWithoutCallbacks(t *testing.T) {
	m := NewMCPManager()
	m.servers["srv"] = disconnectedClient("srv")
	h := NewMCPStreamHandler(m, "")
	if _, err := h.Execute(context.Background(), "srv", "srv_tool", nil); err == nil {
		t.Fatal("expected error without callbacks")
	}
}

func TestNewMCPToolsUnsupportedTransport(t *testing.T) {
	client, tools, err := NewMCPTools(context.Background(), "http://127.0.0.1:1", "bogus", nil)
	if err == nil {
		t.Fatal("unsupported transport must error")
	}
	if client != nil || tools != nil {
		t.Fatalf("expected nil results, got %v %v", client, tools)
	}
}

func TestConvertToMCPServerConfigCoercion(t *testing.T) {
	cfg, err := ConvertToMCPServerConfig(map[string]interface{}{
		"name":      "srv",
		"transport": "sse",
		"headers":   map[string]string{"X": "y"},
		"type":      "local",
		"command":   []interface{}{"node", 42, "app.js"},
		"env":       map[string]interface{}{"GOOD": "1", "BAD": 2},
	})
	if err != nil {
		t.Fatalf("ConvertToMCPServerConfig: %v", err)
	}
	if cfg.Type != "local" {
		t.Fatalf("explicit type should win, got %q", cfg.Type)
	}
	if len(cfg.Command) != 2 || cfg.Command[0] != "node" || cfg.Command[1] != "app.js" {
		t.Fatalf("command coercion = %v", cfg.Command)
	}
	if len(cfg.Env) != 1 || cfg.Env["GOOD"] != "1" {
		t.Fatalf("env coercion = %v", cfg.Env)
	}
	if cfg.Headers["X"] != "y" || cfg.Transport != "sse" {
		t.Fatalf("cfg = %+v", cfg)
	}

	// Non-map headers are ignored rather than erroring.
	cfg, err = ConvertToMCPServerConfig(map[string]interface{}{
		"name":    "srv2",
		"headers": "not-a-map",
	})
	if err != nil || cfg.Headers != nil {
		t.Fatalf("headers = %+v, %v", cfg, err)
	}
}
