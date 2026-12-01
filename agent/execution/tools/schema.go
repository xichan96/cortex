package tools

// universalExecutionTools 会被执行面按工具名接管的通用工具。它们的模型可见
// schema 在 execution_backend=local 时补一个可选 device 参数，用来显式指定
// 会话绑定的非默认边缘设备。
var universalExecutionTools = map[string]struct{}{
	"Bash":  {},
	"Read":  {},
	"Write": {},
	"Edit":  {},
	"Glob":  {},
	"Grep":  {},
}

// SessionToolSchema is the session WithSessionToolSchema provider：只给通用执行
// 工具追加 device 参数，其余工具保持原 schema（返回 nil）。
//
// 只在 execution_backend=local 时安装（见 newFactory）：legacy 模式下通用工具
// 不经过执行面，advertise device 会把命令悄悄跑在本机。
func SessionToolSchema(toolName string, schema map[string]any) map[string]any {
	if _, ok := universalExecutionTools[toolName]; !ok {
		return nil
	}
	return WithDeviceSchema(schema)
}

// withDeviceSchema 返回一份追加了可选 device 属性的新 schema。输入 schema 由
// 所有会话共享，绝不能原地修改；properties 复制一层即可，未改动的子 schema
// 可以安全共享。
func WithDeviceSchema(schema map[string]any) map[string]any {
	out := make(map[string]any, len(schema)+1)
	for k, v := range schema {
		out[k] = v
	}
	props := make(map[string]any)
	if raw, ok := schema["properties"].(map[string]any); ok {
		for k, v := range raw {
			props[k] = v
		}
	}
	if _, exists := props["device"]; exists {
		// 工具自己已经声明了 device：尊重原定义。
		return nil
	}
	props["device"] = map[string]any{
		"type": "string",
		"description": "目标边缘设备别名或 device_id；省略 = 会话默认设备。" +
			"仅在会话绑定了边缘设备时使用；可选设备用 edge_envs 查询。",
	}
	out["properties"] = props
	return out
}
