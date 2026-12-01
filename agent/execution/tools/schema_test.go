package tools

import "testing"

func baseSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"command": map[string]any{"type": "string"},
		},
		"required": []string{"command"},
	}
}

func TestSessionToolSchema(t *testing.T) {
	for _, name := range []string{"Bash", "Read", "Write", "Edit", "Glob", "Grep"} {
		t.Run(name, func(t *testing.T) {
			out := SessionToolSchema(name, baseSchema())
			if out == nil {
				t.Fatalf("SessionToolSchema(%q) = nil, want schema with device", name)
			}
			props, ok := out["properties"].(map[string]any)
			if !ok {
				t.Fatalf("properties type = %T", out["properties"])
			}
			if _, ok := props["device"]; !ok {
				t.Fatalf("device property missing: %v", props)
			}
		})
	}

	for _, name := range []string{"", "bash", "WebFetch", "Task", "Bash "} {
		t.Run("non-universal "+name, func(t *testing.T) {
			if got := SessionToolSchema(name, baseSchema()); got != nil {
				t.Fatalf("SessionToolSchema(%q) = %v, want nil", name, got)
			}
		})
	}
}

func TestWithDeviceSchema(t *testing.T) {
	t.Run("adds device without mutating input", func(t *testing.T) {
		in := baseSchema()
		out := WithDeviceSchema(in)
		if out == nil {
			t.Fatal("WithDeviceSchema = nil")
		}
		if out["type"] != "object" {
			t.Fatalf("type lost: %v", out)
		}
		props := out["properties"].(map[string]any)
		device, ok := props["device"].(map[string]any)
		if !ok || device["type"] != "string" {
			t.Fatalf("device = %#v", props["device"])
		}
		if _, ok := props["command"]; !ok {
			t.Fatalf("existing property lost: %v", props)
		}
		if _, mutated := in["properties"].(map[string]any)["device"]; mutated {
			t.Fatal("input schema was mutated")
		}
		if out["required"].([]string)[0] != "command" {
			t.Fatalf("required changed: %v", out["required"])
		}

		// The properties map itself must be a copy.
		props["extra"] = true
		if _, leaked := in["properties"].(map[string]any)["extra"]; leaked {
			t.Fatal("properties map is shared with the input")
		}
	})

	t.Run("already declared device is respected", func(t *testing.T) {
		in := map[string]any{
			"properties": map[string]any{"device": map[string]any{"type": "string"}},
		}
		if got := WithDeviceSchema(in); got != nil {
			t.Fatalf("WithDeviceSchema = %v, want nil for existing device", got)
		}
	})

	t.Run("nil schema", func(t *testing.T) {
		out := WithDeviceSchema(nil)
		if out == nil {
			t.Fatal("WithDeviceSchema(nil) = nil")
		}
		if _, ok := out["properties"].(map[string]any)["device"]; !ok {
			t.Fatalf("device missing: %v", out)
		}
	})

	t.Run("non-map properties", func(t *testing.T) {
		out := WithDeviceSchema(map[string]any{"properties": "nope"})
		if out == nil {
			t.Fatal("WithDeviceSchema = nil")
		}
		if _, ok := out["properties"].(map[string]any)["device"]; !ok {
			t.Fatalf("device missing: %v", out)
		}
	})
}
