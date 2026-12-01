package pipeline_test

import (
	"context"
	"fmt"
	"strings"

	"github.com/xichan96/cortex/agent/pipeline"
	"github.com/xichan96/cortex/agent/types"
)

// upperTool is a types.Tool that uppercases its "text" argument.
type upperTool struct{}

func (upperTool) Name() string        { return "upper" }
func (upperTool) Description() string { return "uppercases text" }
func (upperTool) Schema() map[string]interface{} {
	return map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"text": map[string]interface{}{"type": "string"},
		},
	}
}

func (upperTool) Execute(_ context.Context, input map[string]interface{}) (interface{}, error) {
	text, _ := input["text"].(string)
	return strings.ToUpper(text), nil
}

func (upperTool) Metadata() types.ToolMetadata { return types.ToolMetadata{} }

// ExamplePipeline_ExecuteOne drives one tool call through
// validate -> authorize -> execute -> sanitize. Denying every call is the
// pipeline's fail-closed default, so the example installs AllowAllAuthorizer
// explicitly.
func ExamplePipeline_ExecuteOne() {
	p := pipeline.New(pipeline.Config{Authorizer: pipeline.AllowAllAuthorizer{}})

	result, err := p.ExecuteOne(context.Background(), &pipeline.Call{
		ID:   "call-1",
		Name: "upper",
		Tool: upperTool{},
		Args: map[string]interface{}{"text": "hello"},
	})
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	fmt.Println(result.Text(), result.IsError)
	// Output: HELLO false
}
