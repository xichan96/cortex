// Package sessionproto defines the transport-neutral Dojo-compatible session
// protocol: envelopes, messages, protocol events, approval/question payloads and
// the persistent sequence contract.
//
// The wire shape is copied verbatim from Dojo's agent protocol
// (docs/design/agent-protocol.md and the frontend codec). Hosts may alias these
// types instead of maintaining a second definition.
package sessionproto

import (
	"context"
	"encoding/json"
)

// ---------- 信封与数据结构（protocol §2/§4） ----------

// AgentEnvelope 所有 WS 帧共用的外壳（protocol §2）。
type AgentEnvelope struct {
	// V 协议版本，恒 1。
	V int `json:"v"`
	// Type 事件名，取值见 AgentEvent* 常量。
	Type string `json:"type"`
	// ID 事件 ID，仅日志/去重；**不要当业务主键**。
	ID string `json:"id"`
	// Ts 服务端毫秒时间戳。
	Ts int64 `json:"ts"`
	// ConvID 会话 ID。非会话事件为 nil → 序列化成 null（**不带 omitempty**）。
	ConvID *string `json:"conv_id"`
	// Seq 持久事件必填；瞬时事件为 nil → null（**不带 omitempty**）。
	Seq *int64 `json:"seq"`
	// Data 事件负载。
	Data json.RawMessage `json:"data"`
}

// AgentPrincipal 消息发送者（protocol §4.1）。
type AgentPrincipal struct {
	Type string `json:"type"` // "user" | "agent"
	// ID 指向本系统 User.ID（**不是**飞书账号），或 agent 的内部 id。
	ID string `json:"id"`
}

// AgentMessagePart 消息的一个分片（protocol §4.2）。
// `content` 恒存在（空串合法）；附加字段按 `type` 取用，未使用则缺席。
type AgentMessagePart struct {
	Idx  int    `json:"idx"`  // 分片序号，服务端按数组位置重编号
	Type string `json:"type"` // "text" | "tool_call" | "card" | "image"
	// Content：text=正文；tool_call=工具名；card=卡片 JSON；
	// image=data URL（`data:image/<mime>;base64,<...>`）。
	Content string `json:"content"`
	// Args 仅 tool_call：参数（JSON 字符串），流式中可能不完整。
	Args *string `json:"args,omitempty"`
	// Result 仅 tool_call：输出（服务端截断），终态才有。
	Result *string `json:"result,omitempty"`
	// Status 仅 tool_call：见 AgentToolState*。
	Status *string `json:"status,omitempty"`
}

// AgentMessage 会话内的一条消息（protocol §4.3 的 `Message`）。
type AgentMessage struct {
	ID          string             `json:"id"`
	ConvID      string             `json:"conv_id"`
	Seq         int64              `json:"seq"` // 每会话从 1 递增，排序一律用它
	Sender      AgentPrincipal     `json:"sender"`
	ClientMsgID string             `json:"client_msg_id"` // 幂等去重键
	Parts       []AgentMessagePart `json:"parts"`         // 恒存在；空时序列化成 []
	State       string             `json:"state"`         // 见 AgentMessageState*
	ReplyTo     *string            `json:"reply_to,omitempty"`
	// RegenerateOf 本消息是重新生成的结果（新建消息，不覆盖原消息）。
	RegenerateOf *string `json:"regenerate_of,omitempty"`
	// Reason 仅 state=failed 时有意义。
	Reason *string `json:"reason,omitempty"`
	// Usage 本轮网关用量/成本（助手消息，轮次结束后回填；缺省 = 未知）。
	Usage     *AgentMessageUsage `json:"usage,omitempty"`
	CreatedAt int64              `json:"created_at"` // 毫秒
	UpdatedAt int64              `json:"updated_at"` // 毫秒
}

// AgentMessageUsage 一轮的网关用量快照，持久化在 agent_messages.usage_json。
type AgentMessageUsage struct {
	Tokens           int64   `json:"tokens"`
	PromptTokens     int64   `json:"prompt_tokens,omitempty"`
	CompletionTokens int64   `json:"completion_tokens,omitempty"`
	CachedTokens     int64   `json:"cached_tokens,omitempty"`
	CacheWriteTokens int64   `json:"cache_write_tokens,omitempty"`
	Cost             float64 `json:"cost,omitempty"`
	Currency         string  `json:"currency,omitempty"`
}

// AgentCompactionData is the payload of agent.compaction.
type AgentCompactionData struct {
	Reason       string `json:"reason"` // auto | manual
	Compacted    int    `json:"compacted"`
	Kept         int    `json:"kept"`
	SummaryLen   int    `json:"summary_len"`
	UsedLLM      bool   `json:"used_llm"`
	TokensBefore int    `json:"tokens_before,omitempty"`
}

// AgentMessagesPage 历史 / 补洞的一页（protocol §7.2）。
// 两个方向都按 seq 升序返回，客户端可直接按 seq 合并。
type AgentMessagesPage struct {
	Messages []AgentMessage `json:"messages"`
	NextSeq  int64          `json:"next_seq"`
	HasMore  bool           `json:"has_more"`
}

// ---------- 事件负载（protocol §5） ----------

// MessageSendData `message.send`（C→S，§5.1）。sender 不接受上报。
type MessageSendData struct {
	ClientMsgID string             `json:"client_msg_id"` // 必填，客户端生成的幂等键
	ConvID      string             `json:"conv_id"`       // 必填
	Parts       []AgentMessagePart `json:"parts"`         // 必填，非空
	ReplyTo     *string            `json:"reply_to,omitempty"`
}

// ReadData `read`（C→S，§5.2）。服务端按 last_read_seq = max(...) 写入。
type ReadData struct {
	ConvID string `json:"conv_id"`
	Seq    int64  `json:"seq"` // 已读到的最大 seq
}

// SyncGapData `sync.gap`（C→S，§5.3）。补洞是客户端主动按 seq 分页拉的。
type SyncGapData struct {
	ConvID   string `json:"conv_id"`
	SinceSeq int64  `json:"since_seq"` // 排他：只补 seq > since_seq
	Limit    int64  `json:"limit"`     // 客户端一页条数，默认 200
}

// AckData `ack`（S→C，瞬时，§5.4）。时序：落库 → 分配 seq → ack → 流式。
type AckData struct {
	ClientMsgID string `json:"client_msg_id"`
	Seq         int64  `json:"seq"` // >= 1
	MessageID   string `json:"message_id"`
	Ts          int64  `json:"ts"` // 服务端落库时间（毫秒）
}

// MessageNewData `message.new`（S→C，持久，§5.5）。
type MessageNewData struct {
	Message AgentMessage `json:"message"`
}

// MessageDeltaData `message.delta`（S→C，持久，§5.6）。
// 同一消息的多个 delta 共用该消息的 seq（seq 标识消息，不是帧）。
type MessageDeltaData struct {
	MessageID string `json:"message_id"`
	PartIdx   int64  `json:"part_idx"` // 与 tool_call 同一坐标
	Delta     string `json:"delta"`    // 增量文本（不是全量）
	// Thinking true=思考过程，UI 折叠；普通正文不带此字段。
	Thinking *bool `json:"thinking,omitempty"`
}

// ToolCallData `tool_call`（S→C，持久，§5.7）。
// 发出前该消息的 `message.new` 必须已发（客户端不凭空造幽灵消息）。
// ApprovalRequestData `approval.request` 负载（protocol §10 的审批缺口已补齐）。
type ApprovalRequestData struct {
	ApprovalID string `json:"approval_id"`
	MessageID  string `json:"message_id"`
	PartIdx    int64  `json:"part_idx"`
	Tool       string `json:"tool"`
	Args       string `json:"args"`
	// Scope 这次批准会被记住多久（once/session/workspace/always，来自
	// agent.approval_scope）。UI 据此提示用户，避免「点了允许却不知道
	// 后续同类命令不会再问」。
	Scope string `json:"scope,omitempty"`
}

// ApprovalRespondData `approval.respond` 负载（C→S）。
type ApprovalRespondData struct {
	ApprovalID string `json:"approval_id"`
	Decision   string `json:"decision"` // allow | deny
}

// ---------- 交互式提问（question.request / question.respond） ----------
//
// 形状按未来的 `questions[]` 结构化事件设计：当前 cortex 的 question 工具
// 只有单个字符串（SentinelQuestionResult.Question），Dojo 在这里合成
// 单题（id="question"、无选项、单选自由文本）。cortex 升级为结构化
// 事件后，只有 events.go 的映射与 AnswerQuestion 调用需要改，协议与 UI 不动。

// AgentQuestionOption 一个问题的一个候选选项。
type AgentQuestionOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
	Preview     string `json:"preview,omitempty"`
}

// AgentQuestion 结构化问题（1-3 题，每题 2-4 个选项；无选项 = 自由文本）。
//
// 自由输入 "Other" 由客户端自动追加，模型不要自己加。
type AgentQuestion struct {
	// ID 题目在本轮内的稳定标识（snake_case）；答案 map 以它为键。
	ID string `json:"id"`
	// Header 短标题（≤12 字符），卡片上的分组标签。
	Header string `json:"header"`
	// Question 题目正文。
	Question string `json:"question"`
	// Options 候选项。为空表示自由文本输入。
	Options []AgentQuestionOption `json:"options,omitempty"`
	// MultiSelect 是否允许多选。
	MultiSelect bool `json:"multi_select,omitempty"`
	// IsSecret 答案是否敏感（UI 掩码显示）。
	IsSecret bool `json:"is_secret,omitempty"`
}

// QuestionRequestData `question.request` 负载（S→C，持久）。
//
// 挂在触发提问的 assistant 消息的 seq 上；MessageID/PartIdx 与 question
// 工具的 tool_call 分片共用坐标，答案写回该分片的 Result。
type QuestionRequestData struct {
	// QuestionID 本次请求的唯一标识（question.respond 用它配对）。
	QuestionID string `json:"question_id"`
	// MessageID 触发提问的 assistant 消息。
	MessageID string `json:"message_id"`
	// PartIdx question 工具调用在消息里的分片下标。
	PartIdx int64 `json:"part_idx"`
	// ToolCallID cortex 的 tool_call_id（当前回答回灌要用它）。
	ToolCallID string `json:"tool_call_id,omitempty"`
	// Questions 问题列表；当前 cortex 只有字符串时合成 1 题。
	Questions []AgentQuestion `json:"questions"`
	// QuestionPending 同轮阻塞模式：回答作为 tool result 让本轮继续；
	// false/缺失 = 旧模式（回答新开一轮）。
	QuestionPending bool `json:"question_pending,omitempty"`
	// ExpiresAt 过期时间（毫秒）。过期后服务端拒绝回答；0 = 不过期。
	ExpiresAt int64 `json:"expires_at,omitempty"`
}

// QuestionRespondData `question.respond` 负载（C→S）。
type QuestionRespondData struct {
	QuestionID string              `json:"question_id"`
	Answers    map[string][]string `json:"answers"`
	// Declined 用户显式拒绝回答：此时 Answers 可以为空（也可以被忽略）。
	// 同轮阻塞模式把「用户拒绝回答」作为 question 工具的答案交给模型；
	// 旧模式同样把这段文本注入下一轮，而不是让模型干等一个空答案。
	Declined bool `json:"declined,omitempty"`
}

// 审批决议取值。
const (
	AgentApprovalDecisionAllow = "allow"
	AgentApprovalDecisionDeny  = "deny"
)

type ToolCallData struct {
	MessageID string  `json:"message_id"`
	PartIdx   int64   `json:"part_idx"`
	Name      *string `json:"name,omitempty"`   // 创建时给，后续可省略
	State     string  `json:"state"`            // 必填：pending|running|completed|failed
	Args      *string `json:"args,omitempty"`   // JSON 字符串，流式中可能不完整
	Result    *string `json:"result,omitempty"` // 终态才有
}

// MessageFinalizeData `message.finalize`（S→C，持久，§5.8）。
//
// Parts 是本移植相对 hahaim 新增的字段，且是**必须**的：中间增量不落库，
// finalize 时一次性写入完整正文（含工具调用链）。缺了它，断线期间丢掉的
// 增量永远补不回来——补洞按 seq 拉，而这条消息的 seq 在断线前就存在了。
type MessageFinalizeData struct {
	MessageID string             `json:"message_id"`
	State     string             `json:"state"`            // streaming 之外的终态
	Reason    *string            `json:"reason,omitempty"` // 仅 failed
	Parts     []AgentMessagePart `json:"parts,omitempty"`  // 权威正文，state=final 必须给
}

// MessageRefData `message.cancel` / `message.regenerate` / `message.recall`
// 共用的负载（§5.9）。
type MessageRefData struct {
	MessageID string `json:"message_id"`
}

// AgentUsageData `agent.usage`（S→C，瞬时，§5.10）。
// 缺失时 UI 不展示用量，**不要用 0 冒充已知**。
//
// Tokens 是总量；其余按类别给出（缺省 = 上游没给，omitempty 不传 0）。
// 一次工具循环可能推多条，UI 以后到的为准。
type AgentUsageData struct {
	ConvID           string `json:"conv_id"`
	MessageID        string `json:"message_id"`
	Tokens           int64  `json:"tokens"`
	PromptTokens     int64  `json:"prompt_tokens,omitempty"`
	CompletionTokens int64  `json:"completion_tokens,omitempty"`
	CachedTokens     int64  `json:"cached_tokens,omitempty"`
	CacheWriteTokens int64  `json:"cache_write_tokens,omitempty"`
	ReasoningTokens  int64  `json:"reasoning_tokens,omitempty"`
	// CostUSD 是协议早期的字段，网关按币种计价，恒为 0；新代码用 Cost/Currency。
	CostUSD  float64 `json:"cost_usd"`
	Cost     float64 `json:"cost,omitempty"`
	Currency string  `json:"currency,omitempty"`
}

// AuthExpiredData `auth.expired`（S→C，瞬时，§5.11）。conv_id 为 null。
type AuthExpiredData struct {
	Reason string `json:"reason"` // 可直接展示给用户的短文案
}

// SyncGapDoneData `sync.gap.done`（S→C，瞬时，§5.12）。
// 既是补洞应答的收尾，也是连接建立时每个会话一条的快照；
// next_seq = last_seq + 1（**不是** last_seq）。
type SyncGapDoneData struct {
	ConvID  string `json:"conv_id"`
	NextSeq int64  `json:"next_seq"` // = 已给出/已存在的最大 seq + 1
	HasMore bool   `json:"has_more"`
}

// ErrorData `error`（S→C，瞬时，§5.13）。message 可直接展示给用户。
type ErrorData struct {
	Code    int     `json:"code"`
	Message string  `json:"message"`
	Ref     *string `json:"ref,omitempty"` // client_msg_id 或 event id
}

// ---------- 事件名常量（protocol §3.1） ----------

const (
	// —— C→S ——
	AgentEventMessageSend = "message.send"
	AgentEventRead        = "read"
	AgentEventSyncGap     = "sync.gap"

	// —— S→C ——
	AgentEventAck         = "ack"
	AgentEventMessageNew  = "message.new"
	AgentEventAuthExpired = "auth.expired"
	AgentEventSyncGapDone = "sync.gap.done"
	AgentEventError       = "error"

	// —— 双向同名 ——
	AgentEventMessageDelta      = "message.delta"
	AgentEventMessageFinalize   = "message.finalize"
	AgentEventMessageCancel     = "message.cancel"
	AgentEventMessageRegenerate = "message.regenerate"
	AgentEventMessageRecall     = "message.recall"
	AgentEventToolCall          = "tool_call"
	AgentEventUsage             = "agent.usage"
	// AgentEventCompaction 上下文压缩完成（瞬时；手动/自动压缩时推送）。
	AgentEventCompaction = "agent.compaction"

	// AgentEventApprovalRequest 工具需要人工审批（S→C，持久）。
	// 服务端会**阻塞**在该工具上直到收到 AgentEventApprovalRespond。
	AgentEventApprovalRequest = "approval.request"
	// AgentEventApprovalRespond 人工审批结果（C→S）。
	AgentEventApprovalRespond = "approval.respond"

	// AgentEventQuestionRequest question 工具向用户提问（S→C，持久）。
	// 挂在触发提问的 assistant 消息 seq 上；前端渲染问题卡片。
	AgentEventQuestionRequest = "question.request"
	// AgentEventQuestionRespond 用户回答问题（C→S）。
	AgentEventQuestionRespond = "question.respond"
)

// ---------- 枚举常量 ----------

// 工具调用状态（tool_call 事件的 state 与 AgentMessagePart.status 共用）。
const (
	AgentToolStatePending   = "pending"
	AgentToolStateRunning   = "running"
	AgentToolStateCompleted = "completed"
	AgentToolStateFailed    = "failed"
)

// 消息状态（protocol §4.3）。注意是 `final`，不是旧表的 `ok`。
const (
	AgentMessageStateStreaming = "streaming"
	AgentMessageStateFinal     = "final"
	AgentMessageStateCancelled = "cancelled"
	AgentMessageStateFailed    = "failed"
	AgentMessageStateRecalled  = "recalled"
)

// 失败归因（仅 state=failed 有意义，protocol §4.3）。
const (
	AgentFailReasonTimeout         = "timeout"
	AgentFailReasonDisconnected    = "disconnected"
	AgentFailReasonRateLimited     = "rate_limited"
	AgentFailReasonContextOverflow = "context_overflow"
	AgentFailReasonToolError       = "tool_error"
	AgentFailReasonRefused         = "refused"
	AgentFailReasonUnknown         = "unknown"
)

// 分片类型（protocol §4.2）。
//
// image 的 Content 是 data URL（`data:image/png;base64,...`）：图片随消息
// 一起持久化并随请求发给模型，不依赖对象存储的公网可达性（MinIO 在内网，
// 上游模型服务取不到）。
const (
	AgentPartTypeText     = "text"
	AgentPartTypeToolCall = "tool_call"
	AgentPartTypeCard     = "card"
	AgentPartTypeImage    = "image"
)

// Principal 类型。会话是单人私有，sender 只有这两种。
const (
	AgentPrincipalUser  = "user"
	AgentPrincipalAgent = "agent"
)

// AgentProtocolVersion 与 `?v=` / 信封 `v` 对应。
const AgentProtocolVersion = 1

// WSHost is the host surface required by the generic WebSocket connection.
//
// It lives in the protocol package (not transport) so agents and hosts can
// reference the same interface type without importing the transport
// implementation. Authentication, persistence, runtime and approval policy
// stay in the host.
type WSHost interface {
	ConversationIDs(ctx context.Context, userID string) ([]string, error)
	Subscribe(ctx context.Context, userID, convID string) (<-chan AgentEnvelope, func(), error)
	SnapshotAll(ctx context.Context, userID string) []AgentEnvelope

	SendMessage(ctx context.Context, userID, convID string, req *MessageSendData) (*AckData, error)
	MarkRead(ctx context.Context, userID, convID string, seq int64) error
	CancelTurn(ctx context.Context, userID, convID string) error
	Regenerate(ctx context.Context, userID, convID, messageID string) error
	RecallMessage(ctx context.Context, userID, convID, messageID string) error
	RespondApproval(requestID string, approved bool) bool
	RespondQuestion(ctx context.Context, userID, convID string, req *QuestionRespondData) error
	ListMessagesPage(ctx context.Context, userID, convID string, sinceSeq, beforeSeq *int64, limit int) (*AgentMessagesPage, error)

	// ErrorFrame maps a host error to an error envelope (host owns business
	// error codes and user-facing text).
	ErrorFrame(convID *string, err error, ref *string) AgentEnvelope
}
