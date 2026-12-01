// Package-level mapper: dino session events -> protocol frames + local
// assistant-message state. Hosts supply persistence and side-effect callbacks
// through MapperContext, so the message.new/delta/tool_call/finalize state
// machine is shared by every host that speaks the session protocol.
package sessionproto

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/xichan96/cortex/agent/types"
	cortexsession "github.com/xichan96/cortex/dino/session"
)

// EventMapper 把一轮 dino 事件翻译成协议帧，并维护「这一轮助手消息」的本地状态。
//
// 为什么需要状态：协议 §5.6/§5.7 要求同一条消息的 delta / tool_call / Finalize
// **共用该消息的 seq**，而 dino 的事件里没有消息 ID / seq。所以：
//
//   - 第一条正文、思考或工具事件到来时才**创建**助手消息（落协议行拿 seq），
//     先发 message.new{state=streaming}，再发 delta / tool_call；
//   - tool_call 首次出现时消息可能还没创建（模型先调工具、后说话），同样先建再发；
//   - Finalize 用汇总的分片整体写库（中间增量不落库，protocol §5.8 / 设计 §5.2）。
//
// 一个 mapper 只对应**一轮**（SendMessage → Done/Error），用完即弃；
// 新一轮换新实例，避免跨轮残留 part_idx 计数。
type EventMapper struct {
	ConvID       string
	UserID       string
	RegenerateOf string

	// msg 当前轮的助手消息（nil = 还没创建）。
	Msg *OutboundMessage

	// parts 分片累积器。正文/思考各占一个 text 分片，工具各占一个 tool_call 分片，
	// 按出现顺序排列（part_idx = 数组下标）。
	Parts []AgentMessagePart
	// toolParts 工具调用在 parts 里的位置：toolCallID → part_idx（空 ID 时按名字）。
	ToolParts map[string]int

	// ctx 落库/用量/收尾回调，由运行时绑定。
	Ctx MapperContext

	// seq 本轮消息的 seq（建消息时拿到）。
	Seq int64
	// finalized 防止 Done 之后又收到迟到事件把状态改回去。
	Finalized bool
	// cancelled 用户点了停止。用原子变量而不是塞进 mu：停止路径必须在事件泵
	// 正持有 mu（例如卡在落库/广播）时也能立即完成，否则「停止」会跟着卡死，
	// 用户只能刷新页面。
	Cancelled atomic.Bool
	// stopCause dino 在 Done 上给出的停止原因（max_iterations / doom_loop）。
	// 有值时表明这一轮是被**截断**的，不是正常完成。
	StopCause string
	// lastTool 本轮最近一次工具调用名，只用于失败时的占位诊断。
	LastTool string

	// suppressApprovalUI auto 模式下策略会立刻裁决，审批请求不该推给前端：
	// 推了就是一张点了会报「已失效」的死卡片。manual 模式必须为 false。
	SuppressApprovalUI bool

	// approvalScope 这次批准会被记住多久（agent.approval_scope）。随
	// approval.request 下发给 UI，让用户知道点「允许」之后还会不会被再问。
	ApprovalScope string

	// toolHookURL 工具终态 HTTP 回调地址（agent.tool_hook_url）。空 = 关闭。
	// 由运行时在构造 mapper 时注入；回调异步、尽力而为，不进入本轮结果。
	ToolHookURL string

	// startedAt / lastEventAt 轮次活跃度，供运行期看门狗判断「有轮次但长时间
	// 没有任何事件」。**不能用 DB 的 updated_at**：流式增量不落库，行的
	// updated_at 只在创建/收尾时变化，看起来永远「很久没动」。
	StartedAt   time.Time
	LastEventAt time.Time

	Mu sync.Mutex
}

func NewEventMapper(convID, userID string) *EventMapper {
	return &EventMapper{
		ConvID:    convID,
		UserID:    userID,
		ToolParts: make(map[string]int),
	}
}

// Bind 注入落库/用量/收尾回调。必须在事件到达前调用。
func (m *EventMapper) Bind(ctx MapperContext) { m.Ctx = ctx }

// NoteStopCause 记录 dino 的截断原因（迭代上限 / 死循环）。
//
// **调用方必须已持有 m.Mu**：MapEvent 在锁内调用它。这里不能再 Lock——sync.Mutex
// 不可重入，Done 撞上限/死循环时会自死锁：事件泵永久占着 mapper 锁，轮次既不
// Finalize 也不释放并发槽，看门狗 2 分钟后才把这一轮误判成 timeout。
func (m *EventMapper) NoteStopCause(cause string) {
	m.StopCause = cause
}

// MarkCancelled 用户主动停止：dino 随后发来的 Done 要落成 cancelled 而非 final。
func (m *EventMapper) MarkCancelled() {
	// 不拿 m.Mu：停止是用户可见的兜底操作，泵卡在锁里时它仍必须返回。
	m.Cancelled.Store(true)
}

// ---------- 消息构建 ----------

// OutboundMessage 本轮助手消息的标识（落库后才有）。
type OutboundMessage struct {
	ID  string
	Seq int64
}

// PendingQuestion is a question waiting for a user answer.
type PendingQuestion struct {
	QuestionID string
	ConvID     string
	UserID     string
	ToolCallID string
	MessageID  string
	PartIdx    int
	Questions  []AgentQuestion
	ExpiresAt  time.Time
	Blocking   bool
	// State is owned by QuestionRegistry: pending | answering.
	State string
}

// FailureInfo is the content-free attribution recorded for a failed round.
type FailureInfo struct {
	At        time.Time `json:"at"`
	SessionID string    `json:"session_id"`
	MessageID string    `json:"message_id,omitempty"`
	Reason    string    `json:"reason"`
	LastTool  string    `json:"last_tool,omitempty"`
	StopCause string    `json:"stop_cause,omitempty"`
}

// StartRound 轮次启动时就创建占位消息并广播 message.new{state=streaming}。
//
// 与 MapEvent 里的 EnsureMessage 是同一个入口，区别只在**调用时机**：
// 在把输入交给 dino 之前调用，让前端在模型吐第一个 token（甚至开始思考）之前
// 就能亮起「正在回复」与「停止」——首 token 延迟可达十几秒，只靠第一条
// delta 才建消息会让这段时间看起来像什么都没发生。
//
// 加锁的原因：此时本轮已经登记到会话上，事件泵可能并发把首个事件送进
// MapEvent；两条路径共用 m.Msg / m.Parts，必须串行。
func (m *EventMapper) StartRound(emit func(AgentEnvelope)) bool {
	m.Mu.Lock()
	defer m.Mu.Unlock()
	now := time.Now()
	m.StartedAt = now
	m.LastEventAt = now
	ok := m.EnsureMessage(emit)
	if ok && m.Msg != nil && m.Ctx.OnRoundStart != nil {
		m.Ctx.OnRoundStart(m.Msg.ID)
	}
	return ok
}

// IdleFor 距最后一次事件的时间；还没有事件时从轮次开始算。
//
// 看门狗用它判断「轮次登记了但泵/上游都不再产出事件」：这种轮次永远等不到
// Done，必须由看门狗 Finalize，否则消息行会停在 streaming、并发槽也不归还。
func (m *EventMapper) IdleFor(now time.Time) time.Duration {
	idle, _ := m.TryIdleFor(now)
	return idle
}

// TryIdleFor 与 IdleFor 相同，但锁被占用时立即返回 ok=false 而不是排队等。
// 诊断/看门狗用它：一个卡在锁内的轮次不能把「检测卡住」的工具也一起卡住。
func (m *EventMapper) TryIdleFor(now time.Time) (time.Duration, bool) {
	if m == nil || !m.Mu.TryLock() {
		return 0, false
	}
	defer m.Mu.Unlock()
	ref := m.LastEventAt
	if ref.IsZero() {
		ref = m.StartedAt
	}
	if ref.IsZero() || now.Before(ref) {
		return 0, true
	}
	return now.Sub(ref), true
}

// MessageID 本轮已创建的助手消息 id；尚未创建时为空。
func (m *EventMapper) MessageID() string {
	m.Mu.Lock()
	defer m.Mu.Unlock()
	if m.Msg == nil {
		return ""
	}
	return m.Msg.ID
}

// FinalizeIfIdle 在看门狗里使用：锁内复核「仍然空闲」再 Finalize。
//
// 复核是必要的：collect 到 Finalize 之间泵可能刚好送来 Done 并完成收尾，
// 此时 finalized=true，Finalize 直接返回；但如果只是有事件到达（还没结束），
// 就应当继续等待，不能按旧快照打断。
func (m *EventMapper) FinalizeIfIdle(
	now time.Time,
	threshold time.Duration,
	emit func(AgentEnvelope),
	state, reason string,
) bool {
	m.Mu.Lock()
	defer m.Mu.Unlock()
	if m.Finalized {
		return false
	}
	ref := m.LastEventAt
	if ref.IsZero() {
		ref = m.StartedAt
	}
	if ref.IsZero() || now.Sub(ref) <= threshold {
		return false
	}
	m.Finalize(emit, state, reason)
	return true
}

// AbortRound 轮次没能真正开始（输入没投递出去）：把刚建的占位消息落成失败。
//
// 占位消息已经占住了 seq，**不能**留在 streaming——它不会再有泵来推进，
// 前端会永远显示「正在回复」，停止按钮也永远不消失（protocol §11 的自检项）。
func (m *EventMapper) AbortRound(emit func(AgentEnvelope), reason string) {
	m.Mu.Lock()
	defer m.Mu.Unlock()
	m.Finalize(emit, AgentMessageStateFailed, reason)
}

// EnsureMessage 保证助手消息已创建：落协议行（state=streaming）→ 广播 message.new。
// 返回 false 表示创建失败，调用方跳过后续帧。
//
// 消息一旦创建就占住 seq，之后同一轮的 delta / tool_call / Finalize 全部复用它。
func (m *EventMapper) EnsureMessage(emit func(AgentEnvelope)) bool {
	if m.Msg != nil {
		return true
	}
	msg, err := m.Ctx.Create(m.NewPartsView())
	if err != nil {
		slog.Warn("agent: create streaming message", slog.String("error", err.Error()))
		return false
	}
	m.Msg = msg
	m.Seq = msg.Seq
	emit(Persistent(AgentEventMessageNew, m.ConvID, m.Seq, MessageNewData{
		Message: m.Snapshot(AgentMessageStateStreaming),
	}))
	return true
}

// NewPartsView 建消息时的分片视图：**至少一个空 text 分片**，否则客户端
// 开不出流式覆盖层（protocol §5.5 第 1 条）。这份视图不进 m.Parts，
// 首个增量到来时再按真实位置分配 part_idx。
func (m *EventMapper) NewPartsView() []AgentMessagePart {
	if len(m.Parts) > 0 {
		// 保留槽位（part_idx 与后续 delta 对齐），但抹掉思考内容。
		return BlankThinkingParts(m.Parts)
	}
	return []AgentMessagePart{{Idx: 0, Type: AgentPartTypeText, Content: ""}}
}

// Snapshot 构造协议 Message。parts 恒非 nil（protocol §0 硬规则 2）。
func (m *EventMapper) Snapshot(state string) AgentMessage {
	// 思考内容不出现在 message.new 快照里（见 BlankThinkingParts 的说明）。
	parts := BlankThinkingParts(m.Parts)
	if len(parts) == 0 {
		parts = []AgentMessagePart{{Idx: 0, Type: AgentPartTypeText, Content: ""}}
	}
	now := time.Now().UnixMilli()
	return AgentMessage{
		ID: m.Msg.ID,
		// 协议 §4.3 的 client_msg_id 是必填非空字段（前端 codec 会整帧拒收空串）。
		// 助手消息没有真正的幂等键，派生一个与行 ID 绑定的稳定值。
		ClientMsgID: serverClientMsgID(m.Msg.ID),
		ConvID:      m.ConvID,
		Seq:         m.Seq,
		Sender:      AgentPrincipal{Type: AgentPrincipalAgent, ID: "agent"},
		Parts:       parts,
		State:       state,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
}

// AppendText 把增量写进正文/思考分片，返回该分片的 part_idx。
//
// ⚠️ **只在最后一个分片是同类文本时才续写，否则新开一个分片**。
//
// 早期实现是「遍历所有分片，找到第一个同类型的就追加」——结果工具调用之后
// 模型说的话全被塞回最前面那个 text 分片，最终渲染成「一大段文字 + 所有工具
// 挤在下面」，与真实发生顺序完全不符。
//
// 分片的语义是**按时间顺序**的片段：文字 → 工具 → 文字 → 工具……，
// 所以只有「刚说完话、还没做别的」才应当续写。
func (m *EventMapper) AppendText(delta string, thinking bool) int {
	marker := TextPartMarker
	if thinking {
		marker = ThinkingPartMarker
	}
	// 只看最后一个分片：它才是「当前正在写的这一段」。
	if n := len(m.Parts); n > 0 {
		last := n - 1
		if m.Parts[last].Type == AgentPartTypeText && m.TextMarker(last) == marker {
			m.Parts[last].Content += delta
			return last
		}
	}
	m.Parts = append(m.Parts, AgentMessagePart{Idx: len(m.Parts), Type: AgentPartTypeText, Content: delta})
	return len(m.Parts) - 1
}

// TextMarker 区分正文与思考分片。协议没有 thinking part 类型（thinking 是
// delta 上的可选字段），所以本地用不可见前缀标记思考分片，落库时剥离。
//
// 思考过程不进权威正文：Finalize 之后 UI 用流式覆盖层里已经拼好的那份，
// 补洞拉回的历史只含正文与工具卡（更符合「思考是临时的」）。

func (m *EventMapper) TextMarker(idx int) string {
	if strings.HasPrefix(m.Parts[idx].Content, ThinkingPrefix) {
		return ThinkingPartMarker
	}
	return TextPartMarker
}

// StripThinkingParts 去掉思考分片并按数组位置重编号。
//
// 落库与读库都走它：思考是**临时的**，既不该进权威正文，也不该在刷新/导出/
// 分叉后被当成回答展示。旧版本或异常中断留下的行也会在这里被清理。

// BlankThinkingParts 保留槽位但清空思考内容。
//
// 流式快照（message.new）不能像落库那样重编号：后续 delta 的 part_idx 是按
// m.Parts 的原始下标发的，删掉槽位会让正文落到错误的分片上。这里只把内容
// 抹掉，客户端既拿不到思考文本，也不会错位。

// ToolPartIdx 给一次工具调用分配 part 位置（同一 toolCallID 复用）。
func (m *EventMapper) ToolPartIdx(toolCallID, name string) int {
	key := toolCallID
	if key == "" {
		key = "name:" + name
	}
	if idx, ok := m.ToolParts[key]; ok {
		if name != "" && m.Parts[idx].Content == "" {
			m.Parts[idx].Content = name
		}
		return idx
	}
	idx := len(m.Parts)
	m.Parts = append(m.Parts, AgentMessagePart{
		Idx:     idx,
		Type:    AgentPartTypeToolCall,
		Content: name,
	})
	m.ToolParts[key] = idx
	return idx
}

// ArgsSoFar 该工具分片当前累积的参数 JSON 原文。
func (m *EventMapper) ArgsSoFar(idx int) string {
	if idx < 0 || idx >= len(m.Parts) {
		return ""
	}
	if p := m.Parts[idx].Args; p != nil {
		return *p
	}
	return ""
}

// SetToolArgs 覆盖工具分片的参数原文（增量拼接 / 完整覆盖共用）。
func (m *EventMapper) SetToolArgs(idx int, args string) {
	if idx < 0 || idx >= len(m.Parts) {
		return
	}
	a := args
	m.Parts[idx].Args = &a
}

// UpdateTool 更新某工具分片的状态/参数/输出。
func (m *EventMapper) UpdateTool(idx int, state, args, result string) {
	if idx < 0 || idx >= len(m.Parts) {
		return
	}
	part := m.Parts[idx]
	status := state
	part.Status = &status
	if args != "" {
		a := args
		part.Args = &a
	}
	if result != "" {
		r := result
		part.Result = &r
	}
	m.Parts[idx] = part
}

// FinalParts 落库用的权威分片：去掉思考分片，重新编号。
func (m *EventMapper) FinalParts() []AgentMessagePart {
	out := StripThinkingParts(m.Parts)
	if len(out) == 0 {
		out = append(out, AgentMessagePart{Idx: 0, Type: AgentPartTypeText, Content: ""})
	}
	return out
}

// MapEvent translates one session event into protocol envelopes and updates the
// mapper's accumulated message state. Event handlers run with m.Mu held.
func (m *EventMapper) MapEvent(ev *cortexsession.Event, emit func(AgentEnvelope)) {
	if ev == nil {
		return
	}
	m.Mu.Lock()
	defer m.Mu.Unlock()
	if m.Finalized {
		return
	}
	// 任何事件（含工具状态、用量）都算「轮次还活着」，看门狗据此判断空闲。
	m.LastEventAt = time.Now()

	switch ev.Type {
	case cortexsession.EventTypeMessage:
		m.mapMessage(ev, emit)
	case cortexsession.EventTypeThinking:
		m.mapThinking(ev, emit)
	case cortexsession.EventTypeToolInputDelta:
		m.mapToolInputDelta(ev, emit)
	case cortexsession.EventTypeToolCall, cortexsession.EventTypeToolStart:
		m.mapToolCall(ev, emit)
	case cortexsession.EventTypeQuestion:
		m.mapQuestion(ev, emit)
	case cortexsession.EventTypeCompaction:
		m.mapCompaction(ev, emit)
	case cortexsession.EventTypeApproval:
		m.mapApproval(ev, emit)
	case cortexsession.EventTypeToolResult:
		m.mapToolResult(ev, emit)
	case cortexsession.EventTypeTokenUsage:
		m.mapTokenUsage(ev, emit)
	case cortexsession.EventTypeError:
		m.mapError(ev, emit)
	case cortexsession.EventTypeDone:
		m.mapDone(ev, emit)
	}
}

func (m *EventMapper) mapMessage(ev *cortexsession.Event, emit func(AgentEnvelope)) {
	// 用户消息的回声：dino 在 turn 开始时 emit 一条 Source=user 的 message，
	// 内容是用户输入。它已经在 send 里落库并 ack 过了，不能再当助手正文发出去。
	if ev.Source == cortexsession.EventSourceUser || ev.Source == cortexsession.EventSourceSubagent {
		return
	}
	if ev.Content == "" || !m.EnsureMessage(emit) {
		return
	}
	idx := m.AppendText(ev.Content, false)
	emit(Persistent(AgentEventMessageDelta, m.ConvID, m.Seq, MessageDeltaData{
		MessageID: m.Msg.ID,
		PartIdx:   int64(idx),
		Delta:     ev.Content,
	}))
}

func (m *EventMapper) mapThinking(ev *cortexsession.Event, emit func(AgentEnvelope)) {
	text := ev.Content
	if text == "" {
		text = ev.Thinking
	}
	if text == "" || !m.EnsureMessage(emit) {
		return
	}
	idx := m.AppendText(ThinkingPrefix+text, true)
	emit(Persistent(AgentEventMessageDelta, m.ConvID, m.Seq, MessageDeltaData{
		MessageID: m.Msg.ID,
		PartIdx:   int64(idx),
		Delta:     text,
		Thinking:  boolPtr(true),
	}))
}

func (m *EventMapper) mapToolInputDelta(ev *cortexsession.Event, emit func(AgentEnvelope)) {
	// 工具参数的增量片段：先确保消息与工具分片存在，再把这段原文推给前端。
	// 前端 ToolCallCard 按 args 累加，卡片边收边长（协议 §5.7 说「流式中
	// 可能不完整」，这里正是那个场景）。
	//
	// 不发 tool_call 的完整 args：等参数收完，content_block_stop 之后的
	// EventTypeToolCall 会带完整参数覆盖一次。
	if ev.Content == "" || !m.EnsureMessage(emit) {
		return
	}
	idx := m.ToolPartIdx(ev.ToolCallID, ev.ToolName)
	if args := m.ArgsSoFar(idx); args != "" {
		m.SetToolArgs(idx, args+ev.Content)
	} else {
		m.SetToolArgs(idx, ev.Content)
	}
	emit(Persistent(AgentEventToolCall, m.ConvID, m.Seq, ToolCallData{
		MessageID: m.Msg.ID,
		PartIdx:   int64(idx),
		Name:      optStr(ev.ToolName),
		State:     AgentToolStatePending,
		Args:      optStr(m.ArgsSoFar(idx)),
	}))
}

func (m *EventMapper) mapToolCall(ev *cortexsession.Event, emit func(AgentEnvelope)) {
	// message.new 必须先于 tool_call（protocol §5.7），EnsureMessage 保证这点。
	if !m.EnsureMessage(emit) {
		return
	}
	if ev.ToolName != "" {
		m.LastTool = ev.ToolName
	}
	state := AgentToolStatePending
	if ev.Type == cortexsession.EventTypeToolStart {
		state = AgentToolStateRunning
	}
	idx := m.ToolPartIdx(ev.ToolCallID, ev.ToolName)
	args := marshalToolInput(ev.ToolInput)
	m.UpdateTool(idx, state, args, "")
	emit(Persistent(AgentEventToolCall, m.ConvID, m.Seq, ToolCallData{
		MessageID: m.Msg.ID,
		PartIdx:   int64(idx),
		Name:      optStr(ev.ToolName),
		State:     state,
		Args:      optStr(args),
	}))
}

func (m *EventMapper) mapQuestion(ev *cortexsession.Event, emit func(AgentEnvelope)) {
	// 模型调了 question 工具：把问题转成持久事件 question.request，并
	// 在 registry 里登记一条待办。当前 cortex 只有单个字符串，这里合成
	// 单题；结构化事件落地后只需改 QuestionsFromEvent。
	//
	// 不 Finalize 消息：question 事件发生在轮次中途，Done 随后会来。
	questions := QuestionsFromEvent(ev)
	if len(questions) == 0 || !m.EnsureMessage(emit) {
		return
	}
	idx := m.ToolPartIdx(ev.ToolCallID, ev.ToolName)
	questionID := QuestionRequestID(ev, fmt.Sprintf("q_%d_%d", m.Seq, idx))
	expiresAt := time.Now().Add(QuestionTTL)
	if m.Ctx.RegisterQuestion != nil {
		m.Ctx.RegisterQuestion(&PendingQuestion{
			QuestionID: questionID,
			ConvID:     m.ConvID,
			UserID:     m.UserID,
			ToolCallID: ev.ToolCallID,
			MessageID:  m.Msg.ID,
			PartIdx:    idx,
			Questions:  questions,
			ExpiresAt:  expiresAt,
			Blocking:   ev.QuestionPending,
		})
	}
	emit(Persistent(AgentEventQuestionRequest, m.ConvID, m.Seq, QuestionRequestData{
		QuestionID:      questionID,
		MessageID:       m.Msg.ID,
		PartIdx:         int64(idx),
		ToolCallID:      ev.ToolCallID,
		Questions:       questions,
		QuestionPending: ev.QuestionPending,
		ExpiresAt:       expiresAt.UnixMilli(),
	}))
}

func (m *EventMapper) mapCompaction(ev *cortexsession.Event, emit func(AgentEnvelope)) {
	// 引擎后台按条数压缩完成（threshold / compact_after_turns）。手动/自动
	// 压缩由宿主自己推；这里只把异步压缩也变成同一种提示事件。
	if ev.Compaction == nil {
		return
	}
	emit(Transient(AgentEventCompaction, m.ConvID, AgentCompactionData{
		Reason:     ev.Compaction.Reason,
		Compacted:  ev.Compaction.Compacted,
		Kept:       ev.Compaction.Kept,
		SummaryLen: ev.Compaction.SummaryLen,
		UsedLLM:    ev.Compaction.UsedLLM,
	}))
}

func (m *EventMapper) mapApproval(ev *cortexsession.Event, emit func(AgentEnvelope)) {
	// 工具需要人工审批（manual 模式）。dino 会**阻塞**在该工具上直到收到
	// approval.respond——没有答复就一直等，不超时也不静默放行。
	//
	// 帧挂在助手消息上（审批是针对"这条消息里的某个工具调用"）。还没有
	// 消息时先建一条：不建的话前端收到一条无主事件，无法定位卡片。
	if !ev.ApprovalPending || m.SuppressApprovalUI {
		// 非「等待中」的 approval 事件是策略已给出结论；
		// auto 模式下策略也会在 emitter 之后立刻裁决，推给前端只会留下
		// 一张点不动的死卡片。两条都不经过 UI。
		return
	}
	if !m.EnsureMessage(emit) {
		return
	}
	idx := m.ToolPartIdx(ev.ToolCallID, ev.ToolName)
	emit(Persistent(AgentEventApprovalRequest, m.ConvID, m.Seq, ApprovalRequestData{
		ApprovalID: ev.RequestID,
		MessageID:  m.Msg.ID,
		PartIdx:    int64(idx),
		Tool:       ev.ToolName,
		Args:       ev.Content,
		Scope:      m.ApprovalScope,
	}))
}

func (m *EventMapper) mapToolResult(ev *cortexsession.Event, emit func(AgentEnvelope)) {
	if m.Msg == nil {
		return
	}
	if ev.ToolName != "" {
		m.LastTool = ev.ToolName
	}
	// question 工具的「结果」有两种：
	//   - 旧模式哨兵 {ok,ask_user,question}：不是真正的答案，跳过（真正的
	//     答案在 question.respond 时写回）；
	//   - 同轮阻塞模式 {ok,answered,answers}：就是答案，必须落成分片结果，
	//     否则历史/补洞会一直显示 pending。
	if ev.ToolName == "question" && !QuestionResultHasAnswers(ev.ToolOutput) {
		return
	}
	idx := m.ToolPartIdx(ev.ToolCallID, ev.ToolName)
	result := TruncateToolOutput(stringifyToolOutput(ev.ToolOutput))
	// 拒绝回答归一化成 `{"declined": true}`：question 工具会把哨兵文本
	// 原样放进 answers，历史卡片应按「用户拒绝回答」渲染而不是一条普通答案。
	if ev.ToolName == "question" && QuestionResultDeclined(ev.ToolOutput) {
		result = MarshalQuestionDeclined()
	}
	m.UpdateTool(idx, AgentToolStateCompleted, "", result)
	m.fireToolHook(ev.ToolName, AgentToolStateCompleted, m.ArgsSoFar(idx))
	// Name 必须随每一帧带：前端按「最新一帧」合并分片，缺名字会让卡片变成
	// 「未知工具」（实测 tool_call 全部显示为 None）。
	emit(Persistent(AgentEventToolCall, m.ConvID, m.Seq, ToolCallData{
		MessageID: m.Msg.ID,
		PartIdx:   int64(idx),
		Name:      optStr(ev.ToolName),
		State:     AgentToolStateCompleted,
		Result:    optStr(result),
	}))
}

func (m *EventMapper) mapTokenUsage(ev *cortexsession.Event, emit func(AgentEnvelope)) {
	if ev.Usage == nil {
		return
	}
	tokens := int64(ev.Usage.TotalTokens)
	if tokens <= 0 {
		tokens = int64(ev.Usage.PromptTokens + ev.Usage.CompletionTokens)
	}
	if tokens <= 0 {
		return
	}
	m.Ctx.OnUsage(tokens)
	msgID := ""
	if m.Msg != nil {
		msgID = m.Msg.ID
	}
	emit(Transient(AgentEventUsage, m.ConvID, AgentUsageData{
		ConvID:           m.ConvID,
		MessageID:        msgID,
		Tokens:           tokens,
		PromptTokens:     int64(ev.Usage.PromptTokens),
		CompletionTokens: int64(ev.Usage.CompletionTokens),
		CachedTokens:     int64(ev.Usage.CachedTokens),
		CacheWriteTokens: int64(ev.Usage.CacheCreationTokens),
		ReasoningTokens:  int64(ev.Usage.ReasoningTokens),
	}))
}

func (m *EventMapper) mapError(ev *cortexsession.Event, emit func(AgentEnvelope)) {
	// 工具失败以 EventTypeError + ToolName 的形式出现（session.go 的 tool_error
	// 分支）：那是**单个工具**失败，不是整轮失败，不能 Finalize。
	if ev.ToolName != "" {
		if m.Msg == nil {
			return
		}
		idx := m.ToolPartIdx(ev.ToolCallID, ev.ToolName)
		text := TruncateToolOutput(ev.Content + ev.Error)
		m.UpdateTool(idx, AgentToolStateFailed, "", text)
		m.fireToolHook(ev.ToolName, AgentToolStateFailed, m.ArgsSoFar(idx))
		emit(Persistent(AgentEventToolCall, m.ConvID, m.Seq, ToolCallData{
			MessageID: m.Msg.ID,
			PartIdx:   int64(idx),
			State:     AgentToolStateFailed,
			Result:    optStr(text),
		}))
		return
	}
	// 用户主动停止时上游通常只发一条 Error（"cancelled"）或 Done，
	// 二者都要落 cancelled 而不是 failed——标记优先于错误文案。
	if m.Cancelled.Load() {
		m.Finalize(emit, AgentMessageStateCancelled, "")
		return
	}
	// 空轮次失败时，上游错误文本是这条消息唯一的线索。丢了它，刷新后
	// 只剩一个空白气泡（实测「回复是空的、像记录没了」）；reason 枚举
	// 只能给 UI 一个笼统标签，救不回具体原因。有正文时不动，避免把
	// 半截回复和错误拼在一起。
	if text := strings.TrimSpace(ev.Content + " " + ev.Error); text != "" && IsEmptyRound(m.FinalParts()) {
		m.AppendText(TruncateToolOutput(text), false)
	}
	m.Finalize(emit, AgentMessageStateFailed, FailReason(ev))
}

func (m *EventMapper) mapDone(ev *cortexsession.Event, emit func(AgentEnvelope)) {
	// 被用户停止的轮次：dino 只发 Done，不带原因，靠 mapper 上的标记。
	if m.Cancelled.Load() {
		m.Finalize(emit, AgentMessageStateCancelled, "")
		return
	}
	// 撞迭代上限 / 死循环：dino 会在 Done 上带 StopCause。此时最后一轮的
	// 工具调用被跳过、正文也常常是空的，用户只看到「停下来了」而不知为何。
	// 显式落成 failed 并给出可读原因，UI 会显示「重试」。
	if ev.StopCause == string(types.AgentStopCauseMaxIterations) ||
		ev.StopCause == string(types.AgentStopCauseDoomLoop) {
		m.NoteStopCause(ev.StopCause)
	}
	m.Finalize(emit, AgentMessageStateFinal, "")
}

// Finalize 收尾：写库（权威正文）→ 发 message.Finalize → 通知轮次结束。
func (m *EventMapper) Finalize(emit func(AgentEnvelope), state, reason string) {
	if m.Finalized {
		return
	}
	m.Finalized = true

	// 一轮没有任何正文/工具（模型直接报错、budget 耗尽）：仍要落一条占位消息，
	// 占住 seq。否则 UI 的"发送中"永远转圈，sync.gap 也补不出这条
	// （设计 §5.2 的「失败占位」、protocol §11 自检项）。
	if m.Msg == nil {
		msg, err := m.Ctx.Create(m.NewPartsView())
		if err != nil {
			m.Ctx.OnRoundEnd(state, reason)
			return
		}
		m.Msg = msg
		m.Seq = msg.Seq
		emit(Persistent(AgentEventMessageNew, m.ConvID, m.Seq, MessageNewData{
			Message: m.Snapshot(AgentMessageStateStreaming),
		}))
	}

	parts := m.FinalParts()
	// 空轮次：模型这一轮既没吐正文、也没调工具（上游偶发的空输出，常见于
	// 上下文被工具错误塞满、或 stop 序列提前触发）。此时 state=final 会让用户
	// 看到一个空白气泡，比失败更糟糕——改成 failed 并给出可读原因，UI 会渲染
	// 「重试」按钮，用户能直接重发（protocol §5.8 的失败占位语义）。
	// ⚠️ reason 必须是 protocol §4.3 的 7 个枚举值之一：前端 codec 会
	// **整帧丢弃**未知归因，加新值等于把消息弄丢，比空白气泡更糟。
	// 所以这里复用 unknown / timeout（UI 文案「生成失败」/「执行超时」）。
	if state == AgentMessageStateFinal {
		switch {
		case IsEmptyRound(parts):
			// 一轮什么都没产出：留 blank 气泡比失败更糟。
			state = AgentMessageStateFailed
			reason = AgentFailReasonUnknown
		case m.StopCause == "max_iterations":
			// 撞迭代上限：模型的话被截断在半路。保留已有正文，但标记失败，
			// 让用户知道「没说完」并能一键重试（否则看起来像答完了）。
			state = AgentMessageStateFailed
			reason = AgentFailReasonTimeout
		case m.StopCause == "doom_loop":
			state = AgentMessageStateFailed
			reason = AgentFailReasonUnknown
		}
	}

	// 失败但没有任何正文/工具分片时，给一条可读占位，并把最近工具写进去。
	// 不能只靠 reason 枚举：用户看到的「生成超时」可能其实是执行面/工具卡住，
	// 空白气泡也无法定位。占位只影响展示，不改变失败状态与重试语义。
	if state == AgentMessageStateFailed && IsEmptyRound(parts) {
		m.AppendText(FailurePlaceholder(reason, m.LastTool, m.StopCause), false)
		parts = m.FinalParts()
	}
	if state == AgentMessageStateFailed {
		if m.Ctx.OnFailure != nil {
			m.Ctx.OnFailure(FailureInfo{
				At:        time.Now(),
				SessionID: m.ConvID,
				MessageID: m.Msg.ID,
				Reason:    reason,
				LastTool:  m.LastTool,
				StopCause: m.StopCause,
			})
		}
		slog.Warn("agent: turn failed",
			slog.String("conversation", m.ConvID),
			slog.String("message", m.Msg.ID),
			slog.String("reason", reason),
			slog.String("last_tool", m.LastTool),
			slog.String("stop_cause", m.StopCause))
	}

	if err := m.Ctx.Persist(m.Msg.ID, ContentOfParts(parts), MustMarshalParts(parts), state, reason); err != nil {
		// 落库失败**不能只记日志**：库里那一行会永远停在 streaming，前端一直
		// 转圈，重启后才由 FailStaleStreaming 兜底。先把状态单独补写成 failed
		// （内容可能太大，但状态必须落地），再发 Finalize 让客户端不吊着。
		//
		// 实测起因：parts 列曾是 TEXT（64KB），一轮几十次工具调用的分片序列化
		// 后超限，写库报 1406 被吞掉。
		slog.Warn("agent: persist finalized message", slog.String("error", err.Error()))
		if fixErr := m.Ctx.Persist(m.Msg.ID, "", "", AgentMessageStateFailed,
			AgentFailReasonUnknown); fixErr != nil {
			slog.Error("agent: mark message failed after persist error",
				slog.String("error", fixErr.Error()))
		}
		state = AgentMessageStateFailed
		reason = AgentFailReasonUnknown
	}
	data := MessageFinalizeData{
		MessageID: m.Msg.ID,
		State:     state,
		Parts:     parts,
	}
	if reason != "" {
		data.Reason = &reason
	}
	emit(Persistent(AgentEventMessageFinalize, m.ConvID, m.Seq, data))

	// 失败/取消的轮次不会再有回答入口：把它携带的待答问题从 registry 清掉，
	// 前端也据此在 message.Finalize 时收卡片。正常收尾（final）不清——旧模式
	// 的提问正是在轮次结束后等待用户回答。
	if state != AgentMessageStateFinal && m.Ctx.ClearQuestions != nil && m.Msg != nil {
		m.Ctx.ClearQuestions(m.Msg.ID)
	}

	m.Ctx.OnRoundEnd(state, reason)
}

// MapperContext 一轮投递所需的回调。把落库与副作用从 mapper 拆出来，
// 便于测试在不碰 DB 的情况下断言帧序列。
type MapperContext struct {
	// create 新建助手消息（协议行，state=streaming），返回带 seq 的标识。
	Create func(parts []AgentMessagePart) (*OutboundMessage, error)
	// persist Finalize 时一次性写完整正文与分片。
	Persist func(id, content, parts, state, reason string) error
	// onUsage 累加日配额。
	OnUsage func(tokens int64)
	// onRoundEnd 轮次结束（清 mapper、释放闸门、touch 会话）。
	OnRoundEnd func(state, reason string)
	// onRoundStart 占位消息建好后回调本轮助手消息 ID（归因头用）。nil = 不回调。
	// 在 mapper.mu 内调用：回调不能反过来调用 mapper 的加锁方法。
	OnRoundStart func(turnID string)
	// registerQuestion 登记一条待答问题（question.request）。nil = 不登记
	// （单测里只关心帧序列时用）。
	RegisterQuestion func(*PendingQuestion)
	// clearQuestions 轮次失败/取消时丢弃该消息携带的待答问题。nil = 不清。
	ClearQuestions func(MessageID string)
	// onFailure 轮次失败时记录诊断归因（不含用户正文）。nil = 不记录。
	OnFailure func(FailureInfo)
}

// ContentOfParts 权威正文：只拼 text 分片。
// IsEmptyRound 一轮是否「什么都没产出」：没有非空正文，也没有工具调用。
// FinalParts 在空轮次时会给一个 content="" 的占位 text 分片（协议要求
// parts 恒非空且至少一个 text），所以要判 content 而不是只判 len。

// UnrollParts 从库里的 parts JSON 解析协议分片（容错：坏 JSON → 空数组）。
//
// 读路径统一过滤思考分片：正常落库不会有它们（Finalize 已剥离），但旧版本、
// 异常中断或手工修过的行可能残留——历史会话、导出、分叉、上下文快照都读这里，
// 在这里挡一次比每个调用方各写一遍可靠。

// marshalToolInput 工具参数统一成 JSON 字符串（protocol §5.7 的 args）。
func marshalToolInput(input map[string]any) string {
	if len(input) == 0 {
		return ""
	}
	encoded, err := json.Marshal(input)
	if err != nil {
		return ""
	}
	return string(encoded)
}

// stringifyToolOutput 工具输出可能是任意类型：字符串原样，其它 JSON 化。
func stringifyToolOutput(output any) string {
	switch v := output.(type) {
	case nil:
		return ""
	case string:
		return v
	default:
		encoded, err := json.Marshal(v)
		if err != nil {
			return fmt.Sprintf("%v", v)
		}
		return string(encoded)
	}
}

// FailReason 把 dino 的错误归到协议枚举（protocol §4.3）。

// protocolPartsToCortex 协议分片 → dino 输入分片（只映射 text：tool_call/card
// 分片是服务端与模型产的，用户不会上报）。

// ParseImageDataURL 解析 `data:image/<mime>;base64,<payload>`。
//
// 只接受内联 base64：对象存储通常在宿主内网，上游模型服务取不到 URL，
// 所以图片必须随请求体一起走。前端上传前已压缩，服务端仍按体积上限兜底。

func (m *EventMapper) fireToolHook(tool, state, args string) {
	if m == nil || m.ToolHookURL == "" || tool == "" {
		return
	}
	messageID := ""
	if m.Msg != nil {
		messageID = m.Msg.ID
	}
	go PostToolHook(m.ToolHookURL, ToolHookPayload{
		SessionID: m.ConvID, MessageID: messageID, Tool: tool, State: state,
		ArgsHash: HashToolArgs(args), Ts: time.Now().UnixMilli(),
	})
}

func serverClientMsgID(id string) string { return "srv:" + id }

func boolPtr(b bool) *bool { return &b }

func optStr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
