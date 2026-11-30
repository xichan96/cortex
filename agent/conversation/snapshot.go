package conversation

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	proto "github.com/xichan96/cortex/dino/session/proto"
)

// 上下文快照（P1 前置）：只读聚合，不新增数据库表/迁移。
//
// 数据源是**已持久化的协议消息分片**（agent_messages.origin=chat 的
// parts JSON）。tool_call 分片里已经带着工具名、args、result 与状态，
// image 分片带着 data URL；因此旧会话不需要补数据也能直接生成快照。
//
// 为什么不做 events.go 顺带写快照：那需要为每一轮新落一份 JSON（新表或
// 对象存储），旧会话仍然没有。本实现先把「能读到的历史」变成结构化数据，
// 等画布真正需要低延迟刷新时再决定是否缓存。
const (
	// contextDefaultLimit 模型上下文窗口的保守默认值（Claude 系列 200K）。
	// P1 不从 LLM 模型注册表读取（agent 模块没有该依赖），因此用固定值 +
	// context_limit_source=default 明确标注。
	contextDefaultLimit int64 = 200000
	// contextEstimateMethod 估算口径。没有精确 tokenizer 时给前端一个
	// 可解释、稳定的算法说明。
	contextEstimateMethod = "approx:ascii/4+non_ascii+image*1600"
	contextLimitSource    = "default"

	maxContextRecentFiles = 12
	maxContextFolders     = 12
	maxContextSkills      = 32
	maxContextReferences  = 20
	maxContextResearch    = 8
	maxContextAgents      = 16
	// researchSnippetRunes 检索摘要截断长度（字符）。
	researchSnippetRunes = 240
	// imageEstimateTokens 单张图片进入上下文的粗略 token 数。
	imageEstimateTokens int64 = 1600
	// turnSearchPageSize 查找轮次边界时每次翻页的条数。
	turnSearchPageSize = 200
)

// normalizeToolName 把历史消息里的旧工具名映射到 cortex v1.12 的
// Claude Code 风格工具名，让旧会话的 context snapshot 继续可用。
func NormalizeToolName(name string) string {
	switch name {
	case "read_file":
		return "Read"
	case "write_file":
		return "Write"
	case "edit_file":
		return "Edit"
	case "grep":
		return "Grep"
	case "glob":
		return "Glob"
	case "bash":
		return "Bash"
	case "web_fetch":
		return "WebFetch"
	case "web_search":
		return "WebSearch"
	case "list_directory":
		return "Glob"
	default:
		return name
	}
}

// skillCommandName 从用户文本里提取「/skill:name args」的技能名；不是命令时
// 返回空串。快照用它把显式调用记为已使用技能（没有对应的 tool_call 分片）。
func skillCommandName(text string) string {
	trimmed := strings.TrimSpace(text)
	if !strings.HasPrefix(trimmed, "/skill:") {
		return ""
	}
	rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "/skill:"))
	if rest == "" {
		return ""
	}
	if i := strings.IndexAny(rest, " \t\r\n"); i >= 0 {
		rest = rest[:i]
	}
	return strings.TrimSpace(rest)
}

// ContextSnapshotMessage 纯聚合函数的输入：只依赖协议消息里与快照相关的
// 字段，测试可以直接构造，不需要数据库。
type ContextSnapshotMessage struct {
	ID        string
	Role      string
	CreatedAt int64 // 毫秒
	Parts     []proto.AgentMessagePart
}

// ContextSnapshotInput BuildContextSnapshot 的入参。
type ContextSnapshotInput struct {
	// WorkspacePath 会话工作区展示路径（<root>/<session_id>）。
	WorkspacePath string
	// TurnMessages 当前轮的消息（用户消息 + 助手回复），按 seq 升序。
	TurnMessages []ContextSnapshotMessage
	// EstimateMessages 用于 usage 估算的消息窗口（通常是最近 memory_window
	// 条）。为空时退化为 TurnMessages。
	EstimateMessages []ContextSnapshotMessage
	// ContextLimit 上下文窗口；<=0 时用 contextDefaultLimit。
	ContextLimit int64
}

// BuildContextSnapshot 纯聚合：messages/parts → 快照。
//
// 解析失败一律降级（跳过字段 / 截断文本），不返回错误——快照是展示用，
// 一条脏数据不能把整张画布打空。
func BuildContextSnapshot(in ContextSnapshotInput) AgentContextSnapshot {
	limit := in.ContextLimit
	if limit <= 0 {
		limit = contextDefaultLimit
	}
	estimateSrc := in.EstimateMessages
	if len(estimateSrc) == 0 {
		estimateSrc = in.TurnMessages
	}
	snap := AgentContextSnapshot{
		Workspace: AgentContextWorkspace{
			Path:        in.WorkspacePath,
			RecentFiles: make([]string, 0),
		},
		Folders:    make([]AgentContextFolder, 0),
		Skills:     make([]AgentContextSkill, 0),
		References: make([]AgentContextReference, 0),
		Research:   make([]AgentContextResearch, 0),
		Agents:     make([]AgentContextAgent, 0),
		Usage: AgentContextUsage{
			ContextEstimate:    estimateContextTokens(estimateSrc),
			ContextLimit:       limit,
			EstimateMethod:     contextEstimateMethod,
			ContextLimitSource: contextLimitSource,
			MessageCount:       len(estimateSrc),
		},
	}

	// 分片按消息顺序展开；最近优先的列表稍后从尾部倒序取。
	var toolParts []contextToolPart
	var explicitSkills []string
	for _, msg := range in.TurnMessages {
		for idx, part := range msg.Parts {
			if msg.Role == "user" && part.Type == proto.AgentPartTypeText {
				if name := skillCommandName(part.Content); name != "" {
					explicitSkills = append(explicitSkills, name)
				}
			}
			switch part.Type {
			case proto.AgentPartTypeToolCall:
				toolParts = append(toolParts, contextToolPart{message: msg, idx: idx, part: part})
			case proto.AgentPartTypeImage:
				// 引用列表天然按「最近在前」展示，后面倒序后再截断。
				snap.References = append(snap.References, AgentContextReference{
					Type:      "image",
					MessageID: msg.ID,
					PartIdx:   partIdx(part, idx),
				})
			}
		}
	}

	// —— 工作区/目录/技能/检索/子智能体：倒序（最近优先）——
	seenFiles := make(map[string]struct{})
	folderIndex := make(map[string]int)
	seenSkills := make(map[string]struct{})
	for _, name := range explicitSkills {
		if _, ok := seenSkills[name]; ok {
			continue
		}
		seenSkills[name] = struct{}{}
		if len(snap.Skills) < maxContextSkills {
			snap.Skills = append(snap.Skills, AgentContextSkill{Name: name, Used: true})
		}
	}
	seenResearch := make(map[string]struct{})
	agentIndex := make(map[string]int)

	// addRecent 记录最近访问项（去重，最近在前），返回规范化后的路径。
	addRecent := func(raw string) string {
		path := normalizeContextPath(raw, in.WorkspacePath)
		if path == "" || path == "." || path == "/" {
			return ""
		}
		if _, ok := seenFiles[path]; !ok {
			seenFiles[path] = struct{}{}
			if len(snap.Workspace.RecentFiles) < maxContextRecentFiles {
				snap.Workspace.RecentFiles = append(snap.Workspace.RecentFiles, path)
			}
		}
		return path
	}
	// addFile 文件路径：目录计数 +1。
	addFile := func(raw string) {
		path := addRecent(raw)
		if path == "" {
			return
		}
		dir := contextDir(path)
		if idx, ok := folderIndex[dir]; ok {
			snap.Folders[idx].Files++
		} else if len(snap.Folders) < maxContextFolders {
			folderIndex[dir] = len(snap.Folders)
			snap.Folders = append(snap.Folders, AgentContextFolder{Path: dir, Files: 1})
		}
	}
	// addDir 目录路径：作为目录出现，文件数由 read_file 累加（可能为 0）。
	addDir := func(raw string) {
		path := addRecent(raw)
		if path == "" {
			return
		}
		if _, ok := folderIndex[path]; ok {
			return
		}
		if len(snap.Folders) < maxContextFolders {
			folderIndex[path] = len(snap.Folders)
			snap.Folders = append(snap.Folders, AgentContextFolder{Path: path, Files: 0})
		}
	}

	for i := len(toolParts) - 1; i >= 0; i-- {
		call := toolParts[i]
		name := NormalizeToolName(strings.TrimSpace(call.part.Content))
		args := DecodeToolArgs(call.part)

		switch name {
		case "Read":
			addFile(FirstArgString(args, "path", "file_path", "file"))
		case "Glob", "Grep":
			// 设计 §10：path / pattern 都可能承载用户关心的位置。path 是搜索
			// 根目录，按目录展示；只有 pattern 时只放进最近项，不造出
			// `**` 这种伪目录。
			if path := FirstArgString(args, "path"); path != "" {
				addDir(path)
			} else {
				addRecent(FirstArgString(args, "pattern"))
			}
		}

		switch name {
		case "skill":
			skill := FirstArgString(args, "skill_name", "skillName", "name")
			if skill == "" {
				skill = skillFromResult(call.part)
			}
			if skill == "" {
				continue
			}
			if _, ok := seenSkills[skill]; ok {
				continue
			}
			seenSkills[skill] = struct{}{}
			if len(snap.Skills) < maxContextSkills {
				snap.Skills = append(snap.Skills, AgentContextSkill{Name: skill, Used: true})
			}

		case "WebSearch", "WebFetch":
			entry, ok := buildResearchEntry(name, args, call.part)
			if !ok {
				continue
			}
			key := entry.URL + "\x00" + entry.Title
			if _, ok := seenResearch[key]; ok {
				continue
			}
			seenResearch[key] = struct{}{}
			if len(snap.Research) < maxContextResearch {
				snap.Research = append(snap.Research, entry)
			}

		case "spawn_agent", "wait_agent", "delegate_to_agent":
			action := subagentActionFromTool(name, args)
			// list 的结果是任务清单，没有单张卡片可对应。
			if action == subagentActionList {
				continue
			}
			agent, ok := buildAgentEntry(action, name, call.message, call.idx, call.part, args)
			if !ok {
				continue
			}
			if idx, ok := agentIndex[agent.TaskID]; ok {
				// 同一 task_id 的 wait/cancel 合并到已有卡片：wait 只更新终态，
				// 不能把 spawn 的角色/开始时间覆盖成默认值。
				snap.Agents[idx] = mergeAgentEntry(snap.Agents[idx], agent, action)
				continue
			}
			// cancel 只更新已有卡片，不新增；wait 允许在没有 spawn 分片时
			// （例如上一轮派发）单独呈现终态。
			if action == subagentActionCancel {
				continue
			}
			if len(snap.Agents) < maxContextAgents {
				agentIndex[agent.TaskID] = len(snap.Agents)
				snap.Agents = append(snap.Agents, agent)
			}
		}
	}

	// 引用列表也是最近优先（上面按正序收集）。
	reverseReferences(snap.References)
	if len(snap.References) > maxContextReferences {
		snap.References = snap.References[:maxContextReferences]
	}
	return snap
}

// contextToolPart 聚合过程中保留「分片属于哪条消息」的中间结构。
type contextToolPart struct {
	message ContextSnapshotMessage
	idx     int
	part    proto.AgentMessagePart
}

func partIdx(part proto.AgentMessagePart, fallback int) int {
	if part.Idx > 0 || fallback == 0 {
		return part.Idx
	}
	return fallback
}

func reverseReferences(items []AgentContextReference) {
	for i, j := 0, len(items)-1; i < j; i, j = i+1, j-1 {
		items[i], items[j] = items[j], items[i]
	}
}

// ---------- 工具参数/结果解析 ----------

func DecodeToolArgs(part proto.AgentMessagePart) map[string]any {
	if part.Args == nil || strings.TrimSpace(*part.Args) == "" {
		return nil
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(*part.Args), &args); err != nil {
		return nil
	}
	return args
}

func FirstArgString(args map[string]any, keys ...string) string {
	for _, key := range keys {
		if raw, ok := args[key]; ok {
			if value, ok := raw.(string); ok {
				if value = strings.TrimSpace(value); value != "" {
					return value
				}
			}
		}
	}
	return ""
}

// decodeToolResult 工具结果的两种持久化形态：
//   - 结构化工具（web_search/web_fetch/spawn/delegate）→ JSON object；
//   - skill 等返回字符串的工具 → 原文。
//
// 兼容被 JSON 字符串再包一层的形态（部分 pipeline 会重新编码）。
func decodeToolResult(part proto.AgentMessagePart) (map[string]any, string) {
	if part.Result == nil {
		return nil, ""
	}
	raw := strings.TrimSpace(*part.Result)
	if raw == "" {
		return nil, ""
	}
	if obj := decodeJSONObject(raw); obj != nil {
		return obj, raw
	}
	var text string
	if err := json.Unmarshal([]byte(raw), &text); err == nil {
		if obj := decodeJSONObject(text); obj != nil {
			return obj, text
		}
		return nil, text
	}
	return nil, raw
}

func decodeJSONObject(raw string) map[string]any {
	if !strings.HasPrefix(strings.TrimSpace(raw), "{") {
		return nil
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(raw), &obj); err != nil {
		return nil
	}
	return obj
}

func resultString(obj map[string]any, keys ...string) string {
	for _, key := range keys {
		if raw, ok := obj[key]; ok {
			if value, ok := raw.(string); ok {
				if value = strings.TrimSpace(value); value != "" {
					return value
				}
			}
		}
	}
	return ""
}

// skillFromResult skill 工具输出以 `Skill: <name>` 开头；args 缺失时兜底。
func skillFromResult(part proto.AgentMessagePart) string {
	_, text := decodeToolResult(part)
	const prefix = "Skill:"
	line := strings.TrimSpace(strings.SplitN(text, "\n", 2)[0])
	if !strings.HasPrefix(line, prefix) {
		return ""
	}
	return strings.TrimSpace(strings.TrimPrefix(line, prefix))
}

// ---------- 检索 ----------

var urlPattern = regexp.MustCompile(`https?://[^\s<>"')\]]+`)

func buildResearchEntry(tool string, args map[string]any, part proto.AgentMessagePart) (AgentContextResearch, bool) {
	obj, text := decodeToolResult(part)
	output := resultString(obj, "output", "content", "text")
	if output == "" {
		output = text
	}
	title := resultString(obj, "title")
	url := ""
	query := ""
	if tool == "WebFetch" {
		url = FirstArgString(args, "url")
	} else {
		query = FirstArgString(args, "query", "q")
	}

	if tool == "WebFetch" {
		title = stripContentTypeSuffix(title)
	}
	// 从正文里再挖一次标题/URL：Exa 的搜索结果既有 `Title:` 行也有
	// markdown 链接，web_fetch 的正文里则可能引用上游页面 URL。
	extractedTitle, extractedURL := researchHints(output)
	if url == "" {
		url = extractedURL
	}
	if tool == "WebSearch" {
		// web_search 的 title 只是「Web search: <query>」，正文里的结果标题
		// 更有信息量，优先用提取值。
		title = firstNonEmpty(extractedTitle, title, query)
	} else {
		title = firstNonEmpty(title, extractedTitle)
	}
	if title == "" {
		title = firstNonEmpty(query, url)
	}
	snippet := truncateRunes(flattenWhitespace(output), researchSnippetRunes)
	if snippet == "" {
		// 结果被截断/为空时，至少有参数可展示。
		snippet = truncateRunes(flattenWhitespace(firstNonEmpty(query, url)), researchSnippetRunes)
	}
	if title == "" && url == "" && snippet == "" {
		return AgentContextResearch{}, false
	}
	return AgentContextResearch{Title: title, URL: url, Snippet: snippet}, true
}

func researchHints(output string) (title, url string) {
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if url == "" {
			url = strings.TrimRight(urlPattern.FindString(line), ".,;:")
		}
		if title == "" {
			lower := strings.ToLower(line)
			switch {
			case strings.HasPrefix(line, "# "):
				title = strings.TrimSpace(line[2:])
			case strings.HasPrefix(lower, "title:"):
				title = strings.TrimSpace(line[len("title:"):])
			}
		}
		if title != "" && url != "" {
			return title, url
		}
	}
	return title, url
}

func stripContentTypeSuffix(title string) string {
	// web_fetch 的 title 是 `<url> (<content-type>)`。
	if idx := strings.LastIndex(title, " ("); idx > 0 && strings.HasSuffix(title, ")") {
		return title[:idx]
	}
	return title
}

// ---------- 子智能体 ----------

// subagentActionFromTool 从工具名与参数还原子代理动作。
//
// 新会话只有一个 delegate_to_agent，action 缺省/未知时按 run（兼容旧会话里
// 没有 action 的同步调用）；旧版本产生的 spawn_agent / wait_agent 分片仍然
// 要能被回放，所以保留这两个名字的分支。
func subagentActionFromTool(name string, args map[string]any) string {
	switch name {
	case "spawn_agent":
		return subagentActionSpawn
	case "wait_agent":
		return subagentActionWait
	case subagentDelegateToolName:
		switch action := strings.ToLower(FirstArgString(args, "action")); action {
		case subagentActionSpawn, subagentActionWait, subagentActionList, subagentActionCancel:
			return action
		default:
			return subagentActionRun
		}
	}
	return ""
}

func isTerminalAgentStatus(status string) bool {
	switch status {
	case "done", "failed", "cancelled":
		return true
	}
	return false
}

// mergeAgentEntry 把同一 task_id 的后到分片合并进已有卡片。
//
// 快照是**倒序**遍历的：先看到 wait/cancel，后看到 spawn。因此：
//   - wait 只合并终态，保留 spawn 记录的 Role 与 StartedAt（否则卡片会变成
//     空 agent、开始时间漂到 wait 那一刻）；
//   - 终态不被随后回放的 spawn（running）覆盖。
func mergeAgentEntry(prev, next AgentContextAgent, action string) AgentContextAgent {
	// wait/cancel 只带 task_id，不能把它们的时间与默认角色写回卡片。
	if action == subagentActionWait || action == subagentActionCancel {
		next.StartedAt = prev.StartedAt
	}
	if prev.Role != "" && (next.Role == "" || next.Role == "general") {
		next.Role = prev.Role
	}
	if next.Role == "" {
		next.Role = prev.Role
	}
	if isTerminalAgentStatus(prev.Status) && !isTerminalAgentStatus(next.Status) {
		next.Status = prev.Status
	}
	return next
}

// buildAgentEntry 由单个工具分片生成卡片；ok=false 表示这张分片不该建卡。
func buildAgentEntry(
	action, tool string, msg ContextSnapshotMessage, idx int,
	part proto.AgentMessagePart, args map[string]any,
) (AgentContextAgent, bool) {
	obj, _ := decodeToolResult(part)
	// spawn 的 task_id 在结果里；历史/半截分片可能只在参数里。
	taskID := resultString(obj, "task_id")
	if taskID == "" {
		taskID = FirstArgString(args, "task_id", "taskId")
	}
	if taskID == "" {
		if action == subagentActionWait || action == subagentActionCancel {
			// 连 task_id 都没有的 wait/cancel 是错误调用，不建卡。
			return AgentContextAgent{}, false
		}
		// 结果还没回来（或失败）时用消息+分片生成稳定标识，保证刷新前后
		// 是同一张卡。
		taskID = tool + ":" + msg.ID + ":" + strconv.Itoa(idx)
	}
	// wait 的参数里没有 agent，结果信封里有；不能因此把卡片覆盖成空角色。
	role := FirstArgString(args, "agent", "role")
	if role == "" {
		role = resultString(obj, "agent")
	}
	if role == "" {
		role = "general"
	}
	return AgentContextAgent{
		TaskID:    taskID,
		Role:      role,
		Status:    agentStatus(part, obj),
		StartedAt: msg.CreatedAt,
	}, true
}

func agentStatus(part proto.AgentMessagePart, obj map[string]any) string {
	// 优先看工具结果里的终态（delegate_to_agent 的 DelegateResult 信封）。
	switch strings.ToLower(resultString(obj, "status")) {
	case "completed", "done", "success":
		return "done"
	case "error", "failed", "timeout":
		return "failed"
	case "cancelled", "canceled":
		return "cancelled"
	case "spawned", "running", "pending", "cancel_requested":
		// spawn 返回 status=spawned，工具本身已完成但子任务在跑；
		// cancel_requested 只是请求已发出，任务此刻仍在收尾。
		return "running"
	}
	if part.Status != nil {
		switch strings.ToLower(strings.TrimSpace(*part.Status)) {
		case "completed":
			return "done"
		case "failed":
			return "failed"
		case "pending", "running":
			return "running"
		}
	}
	return "running"
}

// ---------- 用量估算 ----------

// estimateContextTokens 近似估算上下文 token：
//   - ASCII 字符 4 个 ≈ 1 token（英文/代码）；
//   - 非 ASCII 字符 1 个 ≈ 1 token（中文等 CJK）；
//   - 图片 data URL 不计 base64 长度，按固定 imageEstimateTokens 计。
//
// 这个口径**故意保守**（中文略偏高），用于 UI 预算提示而不是计费。
func estimateContextTokens(messages []ContextSnapshotMessage) int64 {
	var ascii, nonASCII, images int64
	for _, msg := range messages {
		for _, part := range msg.Parts {
			switch part.Type {
			case proto.AgentPartTypeText:
				c := countTextChars(part.Content)
				ascii += c.ascii
				nonASCII += c.nonASCII
			case proto.AgentPartTypeToolCall:
				c := countTextChars(part.Content)
				ascii += c.ascii
				nonASCII += c.nonASCII
				if part.Args != nil {
					c = countTextChars(*part.Args)
					ascii += c.ascii
					nonASCII += c.nonASCII
				}
				if part.Result != nil {
					c = countTextChars(*part.Result)
					ascii += c.ascii
					nonASCII += c.nonASCII
				}
			case proto.AgentPartTypeImage:
				images++
			}
		}
	}
	return ascii/4 + nonASCII + images*imageEstimateTokens
}

type textCharCount struct {
	ascii    int64
	nonASCII int64
}

func countTextChars(s string) textCharCount {
	var out textCharCount
	for _, r := range s {
		if r < utf8.RuneSelf {
			out.ascii++
		} else {
			out.nonASCII++
		}
	}
	return out
}

// ---------- 字符串/路径工具 ----------

func normalizeContextPath(raw, workspace string) string {
	path := strings.TrimSpace(raw)
	if path == "" {
		return ""
	}
	path = filepath.ToSlash(path)
	if ws := filepath.ToSlash(strings.TrimRight(workspace, "/")); ws != "" {
		switch {
		case path == ws:
			return "."
		case strings.HasPrefix(path, ws+"/"):
			path = strings.TrimPrefix(path, ws+"/")
		}
	}
	for strings.HasPrefix(path, "./") {
		path = strings.TrimPrefix(path, "./")
	}
	return path
}

func contextDir(path string) string {
	if idx := strings.LastIndex(path, "/"); idx >= 0 {
		if idx == 0 {
			return "/"
		}
		return path[:idx]
	}
	return "."
}

func flattenWhitespace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			return value
		}
	}
	return ""
}

// ---------- 业务层入口 ----------

// GetConversationContext 读取某一轮的上下文快照。turnID 为空时取最新一轮。
//
// 权限：只读调用者自己的会话。会话不存在与不属于当前用户一律
// AgentConversationNotFound（避免存在性探测）；turn 给了但不在该会话里
// 返回 AgentMessageNotFound。
//
// 数据只来自已持久化消息：轮次边界 = 目标消息所在的那次用户输入。
//   - turn 是用户消息 → [该消息, 下一条用户消息)
//   - turn 是助手消息 → [最近的前一条用户消息, 下一条用户消息)
//   - turn 为空 → [最后一条用户消息, 会话末尾]
//
// usage 按 memory 行 + 摘要估算（压缩后的真实上下文；见
// estimateMemoryContextTokens）。

// Subagent tool/action names mirrored from the agent tool surface. They are
// protocol-level strings, not a dependency on the tool implementation.
const (
	subagentDelegateToolName = "delegate_to_agent"
	subagentActionRun        = "run"
	subagentActionSpawn      = "spawn"
	subagentActionWait       = "wait"
	subagentActionList       = "list"
	subagentActionCancel     = "cancel"
)

func truncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}

// Exported constants/helpers for host tests and diagnostics.
const (
	ContextEstimateMethod = contextEstimateMethod
	ContextLimitSource    = contextLimitSource
)

func EstimateContextTokens(messages []ContextSnapshotMessage) int64 {
	return estimateContextTokens(messages)
}
