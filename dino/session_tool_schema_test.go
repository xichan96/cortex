package dino

import (
	"context"
	"testing"
)

// TestSessionToolSchemaAugmentsOnlySchema pins the contract hosts rely on:
// the model-visible schema gains a property, while name/description/execution
// still belong to the original tool.
func TestSessionToolSchemaAugmentsOnlySchema(t *testing.T) {
	df := newSessionPolicyFactory(t, nil,
		WithSessionToolSchema(func(sessionID, toolName string, schema map[string]any) map[string]any {
			if sessionID != "sess-schema" || toolName != "Bash" {
				return nil
			}
			return map[string]any{
				"type": "object",
				"properties": map[string]any{
					"command": map[string]any{"type": "string"},
					"device":  map[string]any{"type": "string"},
				},
			}
		}),
	)

	inner := &countingPipeTool{name: "Bash"}
	wrapped := df.wrapSessionTool(inner, "sess-schema", nil, map[string]bool{})

	if wrapped.Name() != inner.Name() {
		t.Fatalf("name = %q, want %q", wrapped.Name(), inner.Name())
	}
	props, ok := wrapped.Schema()["properties"].(map[string]any)
	if !ok {
		t.Fatalf("schema properties = %#v", wrapped.Schema()["properties"])
	}
	if _, ok := props["device"]; !ok {
		t.Fatalf("schema missing device property: %#v", props)
	}
	if _, err := wrapped.Execute(context.Background(), map[string]any{"command": "echo"}); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if inner.CallCount() != 1 {
		t.Fatalf("inner calls = %d, want 1", inner.CallCount())
	}

	// A different session (provider returns nil) keeps the original schema.
	plain := df.wrapSessionTool(&countingPipeTool{name: "Bash"}, "sess-plain", nil, map[string]bool{})
	if _, ok := plain.Schema()["properties"]; ok {
		t.Fatalf("unexpected augmentation for sess-plain: %#v", plain.Schema())
	}
}
