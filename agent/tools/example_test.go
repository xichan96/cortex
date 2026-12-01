package tools_test

import (
	"context"
	"fmt"

	"github.com/xichan96/cortex/agent/tools"
	"github.com/xichan96/cortex/agent/types"
)

// echoTool is a tiny types.Tool used to demonstrate registration and lookup.
type echoTool struct{}

func (echoTool) Name() string        { return "echo" }
func (echoTool) Description() string { return "echoes the text argument" }
func (echoTool) Schema() map[string]interface{} {
	return map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"text": map[string]interface{}{"type": "string"},
		},
	}
}

func (echoTool) Execute(_ context.Context, input map[string]interface{}) (interface{}, error) {
	text, _ := input["text"].(string)
	return "echo: " + text, nil
}

func (echoTool) Metadata() types.ToolMetadata {
	return types.ToolMetadata{ToolType: "builtin"}
}

// ExampleRegistry_Register registers a tool, looks it up by name and invokes it
// through the registry.
func ExampleRegistry_Register() {
	registry := tools.NewRegistry()
	if err := registry.Register(echoTool{}); err != nil {
		fmt.Println("error:", err)
		return
	}

	tool, err := registry.Get("echo")
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	out, err := tool.Execute(context.Background(), map[string]interface{}{"text": "hi"})
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	fmt.Println(registry.Size(), registry.Has("echo"), out)
	// Output: 1 true echo: hi
}
