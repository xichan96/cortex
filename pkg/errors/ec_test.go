package errors

import "testing"

// The EC_* variables are package-level mutable *Error values for historical
// reasons. This table pins every public code's wire-facing fields so that an
// accidental reassignment or in-place mutation anywhere in the package (or an
// init hook) fails the test suite instead of silently changing error codes at
// runtime. Treat EC_* as immutable: never assign to them or to their fields.
func TestECTableIsStable(t *testing.T) {
	type want struct {
		code         int
		message      string
		retryable    bool
		retryAfterMs int
	}
	registry := map[string]struct {
		got  *Error
		want want
	}{
		"EC_AGENT_BUSY":              {EC_AGENT_BUSY, want{1001, "agent is already running", false, 0}},
		"EC_CHAT_FAILED":             {EC_CHAT_FAILED, want{1002, "failed to chat with tools", false, 0}},
		"EC_STREAM_CHAT_FAILED":      {EC_STREAM_CHAT_FAILED, want{1003, "failed to chat with tools in stream", false, 0}},
		"EC_STREAM_ERROR":            {EC_STREAM_ERROR, want{1004, "stream error occurred", false, 0}},
		"EC_STREAM_ITERATION_FAILED": {EC_STREAM_ITERATION_FAILED, want{1005, "stream iteration failed", false, 0}},
		"EC_STREAM_PANIC":            {EC_STREAM_PANIC, want{1006, "panic in stream execution", false, 0}},
		"EC_PREPARE_MESSAGES_FAILED": {EC_PREPARE_MESSAGES_FAILED, want{1007, "failed to prepare messages", false, 0}},
		"EC_ITERATION_FAILED":        {EC_ITERATION_FAILED, want{1008, "iteration failed", false, 0}},
		"EC_BLOCKING_CHAT_FAILED":    {EC_BLOCKING_CHAT_FAILED, want{1009, "failed to get tool calls in blocking mode", false, 0}},
		"EC_MEMORY_HISTORY_FAILED":   {EC_MEMORY_HISTORY_FAILED, want{1010, "failed to get chat history", false, 0}},
		"EC_HOOK_FAILED":             {EC_HOOK_FAILED, want{1011, "hook execution failed", false, 0}},

		"EC_TOOL_EXECUTION_FAILED":   {EC_TOOL_EXECUTION_FAILED, want{2001, "tool execution failed", false, 0}},
		"EC_TOOL_NOT_FOUND":          {EC_TOOL_NOT_FOUND, want{2002, "tool not found", false, 0}},
		"EC_TOOL_VALIDATION_FAILED":  {EC_TOOL_VALIDATION_FAILED, want{2003, "tool validation failed", false, 0}},
		"EC_TOOL_PARAMETER_INVALID":  {EC_TOOL_PARAMETER_INVALID, want{2004, "tool parameter invalid", false, 0}},
		"EC_TOOL_EXECUTION_TIMEOUT":  {EC_TOOL_EXECUTION_TIMEOUT, want{2005, "tool execution timeout", true, 5000}},
		"EC_TOOL_ALREADY_REGISTERED": {EC_TOOL_ALREADY_REGISTERED, want{2006, "tool already registered", false, 0}},
		"EC_TOOL_INPUT_ERROR":        {EC_TOOL_INPUT_ERROR, want{2400, "tool input invalid", false, 0}},
		"EC_TOOL_AUTH_ERROR":         {EC_TOOL_AUTH_ERROR, want{2403, "tool authorization denied", false, 0}},

		"EC_INVALID_CONFIG":           {EC_INVALID_CONFIG, want{3001, "invalid configuration", false, 0}},
		"EC_MISSING_CONFIG":           {EC_MISSING_CONFIG, want{3002, "missing configuration", false, 0}},
		"EC_CONFIG_PARSE_FAILED":      {EC_CONFIG_PARSE_FAILED, want{3003, "configuration parse failed", false, 0}},
		"EC_CONFIG_VALIDATION_FAILED": {EC_CONFIG_VALIDATION_FAILED, want{3004, "configuration validation failed", false, 0}},

		"EC_MEMORY_ERROR":             {EC_MEMORY_ERROR, want{4001, "memory error", false, 0}},
		"EC_CACHE_ERROR":              {EC_CACHE_ERROR, want{4002, "cache error", false, 0}},
		"EC_CACHE_FULL":               {EC_CACHE_FULL, want{4003, "cache full", false, 0}},
		"EC_MEMORY_ALLOCATION_FAILED": {EC_MEMORY_ALLOCATION_FAILED, want{4004, "memory allocation failed", false, 0}},

		"EC_NETWORK_ERROR":       {EC_NETWORK_ERROR, want{5001, "network error", true, 2000}},
		"EC_CONNECTION_FAILED":   {EC_CONNECTION_FAILED, want{5002, "connection failed", true, 3000}},
		"EC_TIMEOUT":             {EC_TIMEOUT, want{5003, "operation timeout", true, 2000}},
		"EC_CONNECTION_TIMEOUT":  {EC_CONNECTION_TIMEOUT, want{5004, "connection timeout", true, 3000}},
		"EC_NETWORK_UNREACHABLE": {EC_NETWORK_UNREACHABLE, want{5005, "network unreachable", true, 2000}},

		"EC_VALIDATION_FAILED": {EC_VALIDATION_FAILED, want{6001, "validation failed", false, 0}},
		"EC_INVALID_INPUT":     {EC_INVALID_INPUT, want{6002, "invalid input", false, 0}},
		"EC_INVALID_STATE":     {EC_INVALID_STATE, want{6003, "invalid state", false, 0}},
		"EC_PARAMETER_MISSING": {EC_PARAMETER_MISSING, want{6004, "parameter missing", false, 0}},
		"EC_PARAMETER_INVALID": {EC_PARAMETER_INVALID, want{6005, "parameter invalid", false, 0}},

		"EC_INTERNAL_ERROR":     {EC_INTERNAL_ERROR, want{7001, "internal error", false, 0}},
		"EC_RESOURCE_EXHAUSTED": {EC_RESOURCE_EXHAUSTED, want{7002, "resource exhausted", false, 0}},
		"EC_NOT_IMPLEMENTED":    {EC_NOT_IMPLEMENTED, want{7003, "not implemented", false, 0}},
		"EC_UNKNOWN_ERROR":      {EC_UNKNOWN_ERROR, want{7004, "unknown error", false, 0}},
		"EC_SYSTEM_OVERLOAD":    {EC_SYSTEM_OVERLOAD, want{7005, "system overload", true, 1000}},
		"ErrRateLimitExceeded":  {ErrRateLimitExceeded, want{7006, "rate limit exceeded", false, 0}},

		"EC_DATA_CORRUPTION":     {EC_DATA_CORRUPTION, want{8001, "data corruption", false, 0}},
		"EC_DATA_NOT_FOUND":      {EC_DATA_NOT_FOUND, want{8002, "data not found", false, 0}},
		"EC_DATA_FORMAT_INVALID": {EC_DATA_FORMAT_INVALID, want{8003, "data format invalid", false, 0}},
		"EC_DATA_SIZE_EXCEEDED":  {EC_DATA_SIZE_EXCEEDED, want{8004, "data size exceeded", false, 0}},

		"EC_UNAUTHORIZED":          {EC_UNAUTHORIZED, want{9001, "unauthorized", false, 0}},
		"EC_FORBIDDEN":             {EC_FORBIDDEN, want{9002, "forbidden", false, 0}},
		"EC_AUTHENTICATION_FAILED": {EC_AUTHENTICATION_FAILED, want{9003, "authentication failed", false, 0}},
		"EC_PERMISSION_DENIED":     {EC_PERMISSION_DENIED, want{9004, "permission denied", false, 0}},

		"EC_LLM_NO_RESPONSE":          {EC_LLM_NO_RESPONSE, want{10001, "no response content", false, 0}},
		"EC_LLM_CALL_FAILED":          {EC_LLM_CALL_FAILED, want{10002, "LLM call failed", false, 0}},
		"EC_LLM_API_KEY_REQUIRED":     {EC_LLM_API_KEY_REQUIRED, want{10003, "API key is required", false, 0}},
		"EC_LLM_CLIENT_CREATE_FAILED": {EC_LLM_CLIENT_CREATE_FAILED, want{10004, "failed to create LLM client", false, 0}},

		"EC_MCP_UNSUPPORTED_TRANSPORT": {EC_MCP_UNSUPPORTED_TRANSPORT, want{11001, "unsupported transport", false, 0}},
		"EC_MCP_CLIENT_CREATE_FAILED":  {EC_MCP_CLIENT_CREATE_FAILED, want{11002, "failed to create MCP client", false, 0}},
		"EC_MCP_CLIENT_START_FAILED":   {EC_MCP_CLIENT_START_FAILED, want{11003, "failed to start MCP client", false, 0}},
		"EC_MCP_CLIENT_INIT_FAILED":    {EC_MCP_CLIENT_INIT_FAILED, want{11004, "failed to initialize MCP client", false, 0}},
		"EC_MCP_REFRESH_TOOLS_FAILED":  {EC_MCP_REFRESH_TOOLS_FAILED, want{11005, "failed to refresh tools", false, 0}},
		"EC_MCP_NOT_CONNECTED":         {EC_MCP_NOT_CONNECTED, want{11006, "not connected to MCP server", false, 0}},
		"EC_MCP_CALL_TOOL_FAILED":      {EC_MCP_CALL_TOOL_FAILED, want{11007, "failed to call tool", false, 0}},
		"EC_MCP_TOOL_RETURNED_ERROR":   {EC_MCP_TOOL_RETURNED_ERROR, want{11008, "tool returned error", false, 0}},
		"EC_MCP_NO_ACTIVE_CLIENT":      {EC_MCP_NO_ACTIVE_CLIENT, want{11009, "no active client", false, 0}},
		"EC_MCP_GET_TOOLS_FAILED":      {EC_MCP_GET_TOOLS_FAILED, want{11010, "failed to get tools from server", false, 0}},
		"EC_MCP_TOOL_NOT_CONNECTED":    {EC_MCP_TOOL_NOT_CONNECTED, want{11011, "tool not connected", false, 0}},

		"EC_HTTP_REQUEST_FAILED": {EC_HTTP_REQUEST_FAILED, want{12001, "HTTP request failed", false, 0}},
		"EC_HTTP_MARSHAL_FAILED": {EC_HTTP_MARSHAL_FAILED, want{12002, "failed to marshal request body", false, 0}},
		"EC_HTTP_STATUS_ERROR":   {EC_HTTP_STATUS_ERROR, want{12003, "request failed with status error", false, 0}},

		"EC_HTTP_INVALID_REQUEST":       {EC_HTTP_INVALID_REQUEST, want{12004, "invalid request parameters", false, 0}},
		"EC_HTTP_MESSAGE_EMPTY":         {EC_HTTP_MESSAGE_EMPTY, want{12005, "message parameter cannot be empty", false, 0}},
		"EC_HTTP_EXECUTE_FAILED":        {EC_HTTP_EXECUTE_FAILED, want{12006, "failed to execute agent engine", false, 0}},
		"EC_HTTP_STREAM_EXECUTE_FAILED": {EC_HTTP_STREAM_EXECUTE_FAILED, want{12007, "failed to execute agent engine in stream", false, 0}},
		"EC_HTTP_INVALID_METHOD":        {EC_HTTP_INVALID_METHOD, want{12008, "invalid HTTP method", false, 0}},
		"EC_HTTP_INVALID_SESSION_ID":    {EC_HTTP_INVALID_SESSION_ID, want{12009, "invalid session ID", false, 0}},
		"EC_HTTP_SESSION_NOT_FOUND":     {EC_HTTP_SESSION_NOT_FOUND, want{12010, "session not found", false, 0}},

		"EC_EMAIL_SEND_FAILED": {EC_EMAIL_SEND_FAILED, want{13001, "failed to send email", false, 0}},
		"EC_CACHE_NO_FOUND":    {EC_CACHE_NO_FOUND, want{14001, "cache not found", false, 0}},

		"EC_SQL_NOT_FOUND":        {EC_SQL_NOT_FOUND, want{15001, "record not found", false, 0}},
		"EC_SQL_DUPLICATE_KEY":    {EC_SQL_DUPLICATE_KEY, want{15002, "duplicate key error", false, 0}},
		"EC_SQL_DB_KEY_ERROR":     {EC_SQL_DB_KEY_ERROR, want{15003, "ctx dbkey type error", false, 0}},
		"EC_SQL_DEFAULT_DB_ERROR": {EC_SQL_DEFAULT_DB_ERROR, want{15004, "empty default db", false, 0}},
		"EC_SQL_ERROR":            {EC_SQL_ERROR, want{15005, "SQL error", false, 0}},
	}

	seen := make(map[int]string, len(registry))
	for name, entry := range registry {
		if entry.got == nil {
			t.Fatalf("%s is nil", name)
		}
		if entry.got.Code != entry.want.code {
			t.Errorf("%s.Code = %d, want %d", name, entry.got.Code, entry.want.code)
		}
		if entry.got.Message != entry.want.message {
			t.Errorf("%s.Message = %q, want %q", name, entry.got.Message, entry.want.message)
		}
		if entry.got.Retryable != entry.want.retryable {
			t.Errorf("%s.Retryable = %v, want %v", name, entry.got.Retryable, entry.want.retryable)
		}
		if entry.got.RetryAfterMs != entry.want.retryAfterMs {
			t.Errorf("%s.RetryAfterMs = %d, want %d", name, entry.got.RetryAfterMs, entry.want.retryAfterMs)
		}
		if prev, dup := seen[entry.got.Code]; dup {
			t.Errorf("%s and %s share code %d", prev, name, entry.got.Code)
		}
		seen[entry.got.Code] = name
	}
}
