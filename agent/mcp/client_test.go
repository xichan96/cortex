package mcp

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/xichan96/cortex/agent/types"
	cerrors "github.com/xichan96/cortex/pkg/errors"
)

func TestNewClientDefaults(t *testing.T) {
	c := NewClient("http://example.invalid/mcp", "", nil)
	if c.transport != "http" {
		t.Fatalf("transport = %q, want http", c.transport)
	}
	if c.headers == nil {
		t.Fatal("headers = nil, want empty map")
	}
	if tools := c.GetTools(); tools == nil || len(tools) != 0 {
		t.Fatalf("GetTools() = %#v, want empty non-nil slice", tools)
	}
}

func TestClientDisconnectedBehavior(t *testing.T) {
	ctx := context.Background()
	c := NewClient("http://example.invalid/mcp", "http", nil)

	if c.IsConnected() {
		t.Fatal("new client reports connected")
	}
	if err := c.Disconnect(ctx); err != nil {
		t.Fatalf("Disconnect on idle client: %v", err)
	}
	_, err := c.CallTool(ctx, "anything", nil)
	if !errors.Is(err, cerrors.EC_MCP_NOT_CONNECTED) {
		t.Fatalf("CallTool err = %v, want EC_MCP_NOT_CONNECTED", err)
	}
}

func TestConnectRejectsUnsupportedTransport(t *testing.T) {
	c := NewClient("http://example.invalid/mcp", "carrier-pigeon", nil)
	err := c.Connect(context.Background())
	if !errors.Is(err, cerrors.EC_MCP_UNSUPPORTED_TRANSPORT) {
		t.Fatalf("Connect err = %v, want EC_MCP_UNSUPPORTED_TRANSPORT", err)
	}
	if c.IsConnected() {
		t.Fatal("client reports connected after a failed Connect")
	}
}

func TestMCPToolExecuteRequiresClient(t *testing.T) {
	tool := NewMCPTool("echo", "echo input", map[string]interface{}{"type": "object"})
	_, err := tool.Execute(context.Background(), map[string]interface{}{"text": "hi"})
	if !errors.Is(err, cerrors.EC_MCP_TOOL_NOT_CONNECTED) {
		t.Fatalf("Execute err = %v, want EC_MCP_TOOL_NOT_CONNECTED", err)
	}
}

func TestMCPToolAccessorsAndMetadata(t *testing.T) {
	schema := map[string]interface{}{"type": "object"}
	tool := NewMCPTool("echo", "echo input", schema)
	if tool.Name() != "echo" || tool.Description() != "echo input" {
		t.Fatalf("accessors = %q/%q", tool.Name(), tool.Description())
	}
	if !reflect.DeepEqual(tool.Schema(), schema) {
		t.Fatalf("Schema() = %v, want %v", tool.Schema(), schema)
	}

	meta := tool.Metadata()
	if meta.ToolType != "mcp" || !meta.IsFromToolkit || meta.SourceNodeName != "echo" {
		t.Fatalf("Metadata() = %+v", meta)
	}
	if connected, _ := meta.Extra["client_connected"].(bool); connected {
		t.Fatal("metadata reports a connected client for a detached tool")
	}
}

func TestGetToolsReturnsCopy(t *testing.T) {
	c := NewClient("http://example.invalid/mcp", "http", nil)
	c.tools = []types.Tool{NewMCPTool("a", "", nil)}

	got := c.GetTools()
	got[0] = nil
	if again := c.GetTools(); again[0] == nil {
		t.Fatal("GetTools exposed the internal slice")
	}
}

func TestSanitizeSchemaNodeDefaultsArrayItems(t *testing.T) {
	defaultItems := map[string]any{"type": "object", "additionalProperties": true}

	tests := []struct {
		name string
		in   map[string]any
		want map[string]any
	}{
		{
			name: "array without items",
			in:   map[string]any{"type": "array"},
			want: map[string]any{"type": "array", "items": defaultItems},
		},
		{
			name: "array with null items",
			in:   map[string]any{"type": "array", "items": nil},
			want: map[string]any{"type": "array", "items": defaultItems},
		},
		{
			name: "union containing array",
			in:   map[string]any{"type": []any{"array", "null"}},
			want: map[string]any{"type": []any{"array", "null"}, "items": defaultItems},
		},
		{
			name: "nested array items",
			in:   map[string]any{"type": "array", "items": map[string]any{"type": "array"}},
			want: map[string]any{"type": "array", "items": map[string]any{"type": "array", "items": defaultItems}},
		},
		{
			name: "nested properties",
			in:   map[string]any{"type": "object", "properties": map[string]any{"tags": map[string]any{"type": "array"}}},
			want: map[string]any{"type": "object", "properties": map[string]any{"tags": map[string]any{"type": "array", "items": defaultItems}}},
		},
		{
			name: "defs and definitions",
			in: map[string]any{
				"$defs":       map[string]any{"A": map[string]any{"type": "array"}},
				"definitions": map[string]any{"B": map[string]any{"type": "array"}},
			},
			want: map[string]any{
				"$defs":       map[string]any{"A": map[string]any{"type": "array", "items": defaultItems}},
				"definitions": map[string]any{"B": map[string]any{"type": "array", "items": defaultItems}},
			},
		},
		{
			name: "anyOf oneOf allOf",
			in: map[string]any{
				"anyOf": []any{map[string]any{"type": "array"}},
				"oneOf": []any{map[string]any{"type": "array"}},
				"allOf": []any{map[string]any{"type": "array"}},
			},
			want: map[string]any{
				"anyOf": []any{map[string]any{"type": "array", "items": defaultItems}},
				"oneOf": []any{map[string]any{"type": "array", "items": defaultItems}},
				"allOf": []any{map[string]any{"type": "array", "items": defaultItems}},
			},
		},
		{
			name: "additional properties and prefix items",
			in: map[string]any{
				"additionalProperties": map[string]any{"type": "array"},
				"prefixItems":          []any{map[string]any{"type": "array"}},
			},
			want: map[string]any{
				"additionalProperties": map[string]any{"type": "array", "items": defaultItems},
				"prefixItems":          []any{map[string]any{"type": "array", "items": defaultItems}},
			},
		},
		{
			name: "non-array type is unchanged",
			in:   map[string]any{"type": "string"},
			want: map[string]any{"type": "string"},
		},
		{
			name: "existing items are preserved",
			in:   map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			want: map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := sanitizeSchemaNode(tc.in)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("sanitizeSchemaNode() = %#v, want %#v", got, tc.want)
			}
		})
	}
}

func TestSanitizeSchemaNodeDoesNotMutateInput(t *testing.T) {
	in := map[string]any{"type": "array"}
	_ = sanitizeSchemaNode(in)
	if _, hasItems := in["items"]; hasItems {
		t.Fatal("sanitizeSchemaNode mutated its input")
	}
}

func TestSanitizeSchemaNodePassesThroughNonMaps(t *testing.T) {
	if got := sanitizeSchemaNode("plain"); got != "plain" {
		t.Fatalf("sanitizeSchemaNode(string) = %#v", got)
	}
	if got := sanitizeSchemaNode(nil); got != nil {
		t.Fatalf("sanitizeSchemaNode(nil) = %#v", got)
	}
}

func TestSanitizeSchemaPropertiesAlwaysReturnsMap(t *testing.T) {
	if got := sanitizeSchemaProperties(nil); got == nil || len(got) != 0 {
		t.Fatalf("sanitizeSchemaProperties(nil) = %#v, want empty non-nil map", got)
	}
}
