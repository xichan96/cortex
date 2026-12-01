package tools

import (
	"context"
	"testing"

	"github.com/xichan96/cortex/agent/types"
)

// typedTool is a minimal Tool carrying an explicit type for index tests.
type typedTool struct {
	name    string
	toolTyp string
}

func (t *typedTool) Name() string                   { return t.name }
func (t *typedTool) Description() string            { return "typed " + t.name }
func (t *typedTool) Schema() map[string]interface{} { return map[string]interface{}{"type": "object"} }
func (t *typedTool) Execute(context.Context, map[string]interface{}) (interface{}, error) {
	return t.name, nil
}
func (t *typedTool) Metadata() types.ToolMetadata {
	return types.ToolMetadata{ToolType: t.toolTyp, SourceNodeName: t.name}
}

func TestRegistryCRUDAndIndexes(t *testing.T) {
	reg := NewRegistry()

	if err := reg.RegisterMultiple([]types.Tool{
		&typedTool{name: "b_tool", toolTyp: "builtin"},
		&typedTool{name: "a_tool", toolTyp: "builtin"},
		&typedTool{name: "m_tool", toolTyp: "mcp"},
	}); err != nil {
		t.Fatalf("RegisterMultiple: %v", err)
	}
	if got := reg.Size(); got != 3 {
		t.Fatalf("Size = %d, want 3", got)
	}

	// Duplicate names are rejected.
	if err := reg.Register(&typedTool{name: "a_tool"}); err == nil {
		t.Fatal("duplicate register must error")
	}

	// Get: found and missing.
	tool, err := reg.Get("a_tool")
	if err != nil || tool.Name() != "a_tool" {
		t.Fatalf("Get = %v, %v", tool, err)
	}
	if _, err := reg.Get("missing"); err == nil {
		t.Fatal("Get(missing) must error")
	}

	// GetAll is sorted by name.
	all := reg.GetAll()
	if len(all) != 3 || all[0].Name() != "a_tool" || all[1].Name() != "b_tool" || all[2].Name() != "m_tool" {
		t.Fatalf("GetAll order = %v", names(all))
	}

	// GetByType returns a copy; mutating it must not corrupt the registry.
	builtins := reg.GetByType("builtin")
	if len(builtins) != 2 {
		t.Fatalf("GetByType(builtin) = %d", len(builtins))
	}
	builtins[0] = nil
	if got := reg.GetByType("builtin"); got[0] == nil {
		t.Fatal("GetByType leaked the internal slice")
	}
	if got := reg.GetByType("unknown"); got == nil || len(got) != 0 {
		t.Fatalf("GetByType(unknown) = %#v", got)
	}

	// Has reflects registration.
	if !reg.Has("m_tool") || reg.Has("nope") {
		t.Fatal("Has mismatch")
	}

	// Remove updates both the map and the type index.
	if err := reg.Remove("m_tool"); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if reg.Has("m_tool") {
		t.Fatal("m_tool still registered")
	}
	if got := reg.GetByType("mcp"); len(got) != 0 {
		t.Fatalf("type index not pruned: %v", names(got))
	}
	if err := reg.Remove("m_tool"); err == nil {
		t.Fatal("Remove(missing) must error")
	}

	// Removing the last tool of a type deletes the index bucket.
	if err := reg.Remove("a_tool"); err != nil {
		t.Fatal(err)
	}
	if err := reg.Remove("b_tool"); err != nil {
		t.Fatal(err)
	}
	if got := reg.GetByType("builtin"); len(got) != 0 {
		t.Fatalf("empty bucket survived: %v", names(got))
	}
}

func TestRegistryClear(t *testing.T) {
	reg := NewRegistry()
	if err := reg.RegisterMultiple([]types.Tool{
		&typedTool{name: "one", toolTyp: "builtin"},
		&typedTool{name: "two", toolTyp: "builtin"},
	}); err != nil {
		t.Fatal(err)
	}
	reg.Clear()
	if got := reg.Size(); got != 0 {
		t.Fatalf("Size after Clear = %d", got)
	}
	if got := reg.GetAll(); len(got) != 0 {
		t.Fatalf("GetAll after Clear = %v", names(got))
	}
	// Clear must also reset the type index; a stale bucket would resurrect
	// removed tools through GetByType.
	if got := reg.GetByType("builtin"); len(got) != 0 {
		t.Fatalf("GetByType after Clear leaked %v", names(got))
	}
}

func TestManagerDelegates(t *testing.T) {
	m := NewManager()
	if err := m.Register(&typedTool{name: "one", toolTyp: "builtin"}); err != nil {
		t.Fatal(err)
	}
	if err := m.RegisterMultiple([]types.Tool{&typedTool{name: "two", toolTyp: "http"}}); err != nil {
		t.Fatal(err)
	}
	if m.Size() != 2 {
		t.Fatalf("Size = %d", m.Size())
	}
	if _, err := m.Get("one"); err != nil {
		t.Fatal(err)
	}
	if got := m.GetAll(); len(got) != 2 {
		t.Fatalf("GetAll = %d", len(got))
	}
	if got := m.GetByType("http"); len(got) != 1 || got[0].Name() != "two" {
		t.Fatalf("GetByType = %v", names(got))
	}
	if err := m.Remove("one"); err != nil {
		t.Fatal(err)
	}
	if m.Size() != 1 {
		t.Fatalf("Size after Remove = %d", m.Size())
	}
	m.Clear()
	if m.Size() != 0 {
		t.Fatalf("Size after Clear = %d", m.Size())
	}
}

func TestManagerToolInfo(t *testing.T) {
	m := NewManager()
	if err := m.Register(&typedTool{name: "info_tool", toolTyp: "builtin"}); err != nil {
		t.Fatal(err)
	}
	info, err := m.GetToolInfo("info_tool")
	if err != nil {
		t.Fatalf("GetToolInfo: %v", err)
	}
	if info.Name != "info_tool" || info.Type != "builtin" || info.Description != "typed info_tool" {
		t.Fatalf("info = %+v", info)
	}
	if info.Schema["type"] != "object" {
		t.Fatalf("schema = %#v", info.Schema)
	}
	if _, err := m.GetToolInfo("missing"); err == nil {
		t.Fatal("GetToolInfo(missing) must error")
	}
	all := m.GetAllToolInfo()
	if len(all) != 1 || all[0].Name != "info_tool" {
		t.Fatalf("GetAllToolInfo = %+v", all)
	}
}
