// Package mcp is a compatibility shim for the MCP client that moved to
// github.com/xichan96/cortex/agent/mcp.
//
// Deprecated: import github.com/xichan96/cortex/agent/mcp instead. This shim
// exists only to keep v1 import paths working; it is excluded from the L1
// layering gate by an explicit, time-boxed exception and will be removed once
// the v1 line reaches end of life.
package mcp

import (
	agentmcp "github.com/xichan96/cortex/agent/mcp"
)

// Client is an alias for agent/mcp.Client.
//
// Deprecated: use agent/mcp.Client.
type Client = agentmcp.Client

// MCPTool is an alias for agent/mcp.MCPTool.
//
// Deprecated: use agent/mcp.MCPTool.
type MCPTool = agentmcp.MCPTool

// NewClient creates an MCP client.
//
// Deprecated: use agent/mcp.NewClient.
func NewClient(url, transport string, headers map[string]string) *Client {
	return agentmcp.NewClient(url, transport, headers)
}

// NewMCPTool creates an MCP tool.
//
// Deprecated: use agent/mcp.NewMCPTool.
func NewMCPTool(name, description string, schema map[string]interface{}) *MCPTool {
	return agentmcp.NewMCPTool(name, description, schema)
}
