package parser

import (
	"context"
	"strings"
	"testing"

	"github.com/xichan96/cortex/agent/types"
)

// stubTool is a minimal types.Tool used to exercise tool-call formatting.
type stubTool struct {
	name        string
	description string
}

func (s stubTool) Name() string                   { return s.name }
func (s stubTool) Description() string            { return s.description }
func (s stubTool) Schema() map[string]interface{} { return nil }
func (s stubTool) Metadata() types.ToolMetadata   { return types.ToolMetadata{} }

func (s stubTool) Execute(context.Context, map[string]interface{}) (interface{}, error) {
	return nil, nil
}

func TestToolCallParserParseNotImplemented(t *testing.T) {
	p := NewToolCallParser([]types.Tool{stubTool{name: "echo", description: "Echo input."}})
	if len(p.Tools) != 1 {
		t.Fatalf("NewToolCallParser stored %d tools, want 1", len(p.Tools))
	}

	result, err := p.Parse(`anything the model wrote`)
	if err == nil {
		t.Fatal("Parse() = nil error, want not-implemented error")
	}
	if result != nil {
		t.Fatalf("Parse() result = %v, want nil", result)
	}
	if !strings.Contains(err.Error(), "not yet implemented") {
		t.Fatalf("Parse() error = %q, want it to mention not yet implemented", err)
	}
}

func TestToolCallParserGetFormatInstructions(t *testing.T) {
	if got := NewToolCallParser(nil).GetFormatInstructions(); got != "" {
		t.Fatalf("GetFormatInstructions() with no tools = %q, want empty", got)
	}

	p := NewToolCallParser([]types.Tool{
		stubTool{name: "echo", description: "Echo the input back."},
		stubTool{name: "search", description: "Search the workspace."},
	})
	got := p.GetFormatInstructions()
	for _, want := range []string{
		"You have access to the following tools:",
		"## echo",
		"Echo the input back.",
		"## search",
		"Search the workspace.",
		`"tool": "tool_name"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("GetFormatInstructions() missing %q:\n%s", want, got)
		}
	}
}

func TestStructuredOutputParserGetFormatInstructions(t *testing.T) {
	if got := NewStructuredOutputParser().GetFormatInstructions(); got != "" {
		t.Fatalf("empty parser list = %q, want empty", got)
	}

	jsonParser := NewJSONSchemaParser(map[string]interface{}{"type": "object"})
	got := NewStructuredOutputParser(jsonParser, &failParser{}).GetFormatInstructions()
	if !strings.Contains(got, `"type":"object"`) {
		t.Errorf("GetFormatInstructions() missing schema:\n%s", got)
	}
	if strings.Count(got, "Please respond with valid JSON") != 1 {
		t.Errorf("expected one JSON instruction block, got:\n%s", got)
	}
}

func TestJSONSchemaParserGetFormatInstructionsMarshalError(t *testing.T) {
	p := NewJSONSchemaParser(map[string]interface{}{
		"type":    "object",
		"invalid": func() {},
	})
	if got := p.GetFormatInstructions(); got != "" {
		t.Fatalf("GetFormatInstructions() with unmarshalable schema = %q, want empty", got)
	}
}

func TestJSONSchemaParserUnmarshalableJSONBody(t *testing.T) {
	p := NewJSONSchemaParser(map[string]interface{}{})
	if _, err := p.Parse(`prefix {"name": } suffix`); err == nil {
		t.Fatal("Parse() = nil error, want JSON unmarshal error")
	} else if !strings.Contains(err.Error(), "failed to parse JSON") {
		t.Fatalf("Parse() error = %q, want failed to parse JSON", err)
	}
}

func TestJSONSchemaParserNilRequiredAcceptsEmptyObject(t *testing.T) {
	// A schema without a required list of strings must not enforce any field.
	p := NewJSONSchemaParser(map[string]interface{}{"type": "object"})
	result, err := p.Parse(`{}`)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if m, ok := result.(map[string]interface{}); !ok || len(m) != 0 {
		t.Fatalf("Parse() = %#v, want empty map", result)
	}
}
