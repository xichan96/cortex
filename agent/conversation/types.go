package conversation

// AgentContextSnapshot 某一会话某一轮的上下文快照。
type AgentContextSnapshot struct {
	Workspace  AgentContextWorkspace   `json:"workspace"`
	Folders    []AgentContextFolder    `json:"folders"`
	Skills     []AgentContextSkill     `json:"skills"`
	References []AgentContextReference `json:"references"`
	Research   []AgentContextResearch  `json:"research"`
	Agents     []AgentContextAgent     `json:"agents"`
	Usage      AgentContextUsage       `json:"usage"`
}

// AgentContextWorkspace 会话工作区与最近访问的文件。
//
// Path 是「本会话工作区」的展示路径（<workspace_root>/<session_id>）。
// 注意：当前 cortex 的工具在工厂构造期绑定共享根，真正的读写仍落在共享根；
// 这里的 per-session 路径是设计 §7.1 的目标形态，也是画布展示用的标识。
type AgentContextWorkspace struct {
	Path        string   `json:"path"`
	RecentFiles []string `json:"recent_files"`
}

// AgentContextFolder 目录及其在本轮出现过的文件数（按 args.path 去重计数）。
type AgentContextFolder struct {
	Path  string `json:"path"`
	Files int    `json:"files"`
}

// AgentContextSkill 本轮通过 skill 工具加载过的技能。
// 技能集是全局的（设计 §7.3），P1 不做 per-session 勾选，所以只有 used。
type AgentContextSkill struct {
	Name string `json:"name"`
	Used bool   `json:"used"`
}

// AgentContextReference 消息里的多模态引用。P1 只有图片。
type AgentContextReference struct {
	Type      string `json:"type"` // "image"
	MessageID string `json:"message_id"`
	PartIdx   int    `json:"part_idx"`
}

// AgentContextResearch 检索工具的尽力结构化结果。
// 解析失败时 title/snippet 退化为截断文本，url 可能为空——前端按可达性展示。
type AgentContextResearch struct {
	Title   string `json:"title"`
	URL     string `json:"url"`
	Snippet string `json:"snippet"`
}

// AgentContextAgent 子智能体只读卡片。
//
// 当前 Subagent.Enabled=false，因此线上通常返回 []；聚合逻辑已按
// delegate_to_agent（action=run/spawn/wait）的工具分片写好；旧会话里的
// spawn_agent / wait_agent 分片同样识别，开启后无需改接口。
type AgentContextAgent struct {
	TaskID string `json:"task_id"`
	Role   string `json:"role"`
	// Status: running | done | failed | cancelled。cortex 没有面向 UI 的
	// 百分比进度，这里只给阶段状态。
	Status string `json:"status"`
	// StartedAt 毫秒时间戳（工具调用所在消息的创建时间）。
	StartedAt int64 `json:"started_at"`
}

// AgentContextUsage 上下文用量估算。
//
// 没有与所选模型匹配的精确 tokenizer，所以 context_estimate 是近似值：
// ASCII 字符按 4 字符 1 token、非 ASCII（中文等）按 1 字符 1 token，
// 图片按固定 1600 token 计入。estimate_method / context_limit_source
// 显式告诉前端「这是估算」，避免被当成计费口径。
type AgentContextUsage struct {
	ContextEstimate int64 `json:"context_estimate"`
	// ContextLimit 当前模型的上下文窗口。P1 没有从模型注册表读取，
	// 用保守默认值并标注来源。
	ContextLimit int64 `json:"context_limit"`
	// EstimateMethod 估算口径（稳定字符串，便于前端展示 tooltip）。
	EstimateMethod string `json:"estimate_method"`
	// ContextLimitSource 上下文窗口的来源：default（默认值）。
	ContextLimitSource string `json:"context_limit_source"`
	// MessageCount 参与估算的消息条数（按 memory_window 截取）。
	MessageCount int `json:"message_count"`
}
