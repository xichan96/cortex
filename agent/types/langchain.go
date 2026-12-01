package types

import (
	"context"
	"encoding/json"
	"fmt"
)

// LangChainToolWrapper is a legacy adapter exposing Tool as a JSON-string
// Call method.
//
// Deprecated: use Tool directly. Kept only for v1 source compatibility.
type LangChainToolWrapper struct {
	tool Tool
}

// NewLangChainToolWrapper creates a legacy LangChain tool wrapper.
//
// Deprecated: use Tool directly.
func NewLangChainToolWrapper(tool Tool) *LangChainToolWrapper {
	return &LangChainToolWrapper{tool: tool}
}

// Name returns tool name
func (w *LangChainToolWrapper) Name() string {
	return w.tool.Name()
}

// Description returns tool description
func (w *LangChainToolWrapper) Description() string {
	return w.tool.Description()
}

// Call invokes the tool (LangChain interface)
func (w *LangChainToolWrapper) Call(ctx context.Context, input string) (string, error) {
	// Parse input
	var args map[string]interface{}
	if err := json.Unmarshal([]byte(input), &args); err != nil {
		// If not JSON, try as simple string
		args = map[string]interface{}{"input": input}
	}

	// Execute the tool
	result, err := w.tool.Execute(ctx, args)
	if err != nil {
		return "", err
	}

	// Convert result to string
	return fmt.Sprintf("%v", result), nil
}
