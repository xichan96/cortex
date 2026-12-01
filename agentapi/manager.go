package agentapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	cortexsession "github.com/xichan96/cortex/dino/session"
	"github.com/xichan96/cortex/dino/session/proto"
	"github.com/xichan96/cortex/dino/session/runtime"
	"github.com/xichan96/cortex/dino/session/transport"
)

// Manager is the generic conversation runtime used by the server package. It
// owns message persistence, per-conversation event pumps, the EventMapper and
// the WebSocket broker; the host supplies the LLM runtime factory, system
// prompt, authorization and product extensions.
type Manager struct {
	opts      Options
	mu        sync.Mutex
	live      map[string]*liveSession
	broker    sync.Map // conversation id -> *sessionproto.Broker
	now       func() time.Time
	idleLimit time.Duration
	stop      chan struct{}
	stopOnce  sync.Once
	// baseCtx is cancelled by Close. Mapper callbacks and the async usage
	// write derive from it so in-flight store work is cancelled instead of
	// racing a host that tears its store down after Close returns.
	baseCtx context.Context
	cancel  context.CancelFunc
	// usageWG tracks async usage writes; usageMu guards closing so no new
	// write is spawned once Close has started draining.
	usageMu        sync.Mutex
	usageWG        sync.WaitGroup
	closing        bool
	debugMu        sync.Mutex
	debugEvents    int64
	debugLast      string
	debugProcessed string
	debugFinal     int64
}

type liveSession struct {
	conv   *Conversation
	userID string
	rt     SessionRuntime
	state  *sessionruntime.State
	broker *sessionproto.Broker
}

// NewManager builds a generic manager. Options.Store and Options.Runtime are
// required.
func NewManager(opts Options) (*Manager, error) {
	if opts.Store == nil {
		return nil, fmt.Errorf("agentapi: Store is required")
	}
	if opts.Runtime == nil {
		return nil, fmt.Errorf("agentapi: Runtime is required")
	}
	idle := opts.RoundIdleTimeout
	if idle <= 0 {
		idle = 12 * time.Minute
	}
	baseCtx, cancel := context.WithCancel(context.Background())
	m := &Manager{
		opts:      opts,
		live:      make(map[string]*liveSession),
		now:       time.Now,
		idleLimit: idle,
		stop:      make(chan struct{}),
		baseCtx:   baseCtx,
		cancel:    cancel,
	}
	go m.watchdog()
	return m, nil
}

// baseContext is the cancel-on-Close context used by mapper callbacks. It
// tolerates a zero-value Manager so hosts/tests that build one directly do not
// panic.
func (m *Manager) baseContext() context.Context {
	if m.baseCtx != nil {
		return m.baseCtx
	}
	return context.Background()
}

// spawnUsage runs one async usage write. Writes are refused once Close has
// begun, and Close waits for the ones already running (M7): a host may close
// its store as soon as Close returns.
func (m *Manager) spawnUsage(fn func(context.Context)) {
	m.usageMu.Lock()
	if m.closing {
		m.usageMu.Unlock()
		return
	}
	m.usageWG.Add(1)
	m.usageMu.Unlock()
	go func() {
		defer m.usageWG.Done()
		fn(m.baseContext())
	}()
}

// Close stops all live runtimes and drains in-flight async writes.
func (m *Manager) Close(ctx context.Context) {
	if m == nil {
		return
	}
	m.usageMu.Lock()
	m.closing = true
	m.usageMu.Unlock()
	if m.cancel != nil {
		m.cancel()
	}
	m.mu.Lock()
	live := make([]*liveSession, 0, len(m.live))
	for _, ls := range m.live {
		live = append(live, ls)
	}
	m.live = make(map[string]*liveSession)
	m.mu.Unlock()
	m.stopOnce.Do(func() { close(m.stop) })
	for _, ls := range live {
		_ = ls.rt.Close(ctx)
		ls.state.Close()
	}
	m.usageWG.Wait()
}

func (m *Manager) watchdog() {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-m.stop:
			return
		case now := <-ticker.C:
			m.mu.Lock()
			items := make([]*liveSession, 0, len(m.live))
			for _, ls := range m.live {
				items = append(items, ls)
			}
			m.mu.Unlock()
			for _, ls := range items {
				round := ls.state.Current()
				if round == nil {
					continue
				}
				idle, ok := round.TryIdleFor(now)
				if !ok || idle <= m.idleLimit {
					continue
				}
				if round.FinalizeIfIdle(now, m.idleLimit, ls.broker.Publish,
					sessionproto.AgentMessageStateFailed, sessionproto.AgentFailReasonTimeout) {
					_ = ls.rt.Cancel(context.Background())
				}
			}
		}
	}
}

// Stats is a snapshot of runtime gauges for host diagnostics.
type Stats struct {
	LiveSessions  int
	ActiveTurns   int
	Events        int64
	RoundEnds     int64
	LastEvent     string
	LastProcessed string
}

// Stats returns current manager gauges.
func (m *Manager) Stats() Stats {
	if m == nil {
		return Stats{}
	}
	m.mu.Lock()
	live := len(m.live)
	active := 0
	for _, ls := range m.live {
		if ls.state.Busy() {
			active++
		}
	}
	m.mu.Unlock()
	m.debugMu.Lock()
	defer m.debugMu.Unlock()
	return Stats{
		LiveSessions: live, ActiveTurns: active,
		Events: m.debugEvents, RoundEnds: m.debugFinal,
		LastEvent: m.debugLast, LastProcessed: m.debugProcessed,
	}
}

// Debug returns protocol-loop counters for diagnostics.
func (m *Manager) Debug() map[string]any {
	if m == nil {
		return nil
	}
	m.debugMu.Lock()
	defer m.debugMu.Unlock()
	return map[string]any{
		"live": m.liveCount(), "events": m.debugEvents,
		"last_event": m.debugLast, "last_processed": m.debugProcessed,
		"round_ends": m.debugFinal,
	}
}

func (m *Manager) liveCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.live)
}

// BrokerFor returns the conversation broker. Hosts use it to share one broker
// between managers (see Options.Broker).
func (m *Manager) BrokerFor(convID string) *sessionproto.Broker { return m.brokerFor(convID) }

func (m *Manager) brokerFor(convID string) *sessionproto.Broker {
	if m.opts.Broker != nil {
		return m.opts.Broker(convID)
	}
	if v, ok := m.broker.Load(convID); ok {
		return v.(*sessionproto.Broker)
	}
	b, _ := m.broker.LoadOrStore(convID, sessionproto.NewBroker())
	return b.(*sessionproto.Broker)
}

func (m *Manager) liveFor(ctx context.Context, conv *Conversation, userID string) (*liveSession, error) {
	m.mu.Lock()
	if ls := m.live[conv.ID]; ls != nil {
		m.mu.Unlock()
		return ls, nil
	}
	m.mu.Unlock()

	prompt := conv.SystemPrompt
	if m.opts.SystemPrompt != nil {
		if p := m.opts.SystemPrompt(ctx, conv); p != "" {
			prompt = p
		}
	}
	rt, err := m.opts.Runtime.NewSession(ctx, SessionConfig{
		Conversation: conv, UserID: userID, SystemPrompt: prompt,
	})
	if err != nil {
		return nil, err
	}
	ls := &liveSession{
		conv: conv, userID: userID, rt: rt,
		state: sessionruntime.NewState(), broker: m.brokerFor(conv.ID),
	}
	m.mu.Lock()
	if existing := m.live[conv.ID]; existing != nil {
		m.mu.Unlock()
		_ = rt.Close(ctx)
		return existing, nil
	}
	m.live[conv.ID] = ls
	m.mu.Unlock()
	go m.pump(ls)
	return ls, nil
}

func (m *Manager) pump(ls *liveSession) {
	for ev := range ls.rt.Events() {
		m.debugMu.Lock()
		m.debugEvents++
		m.debugLast = string(ev.Type)
		m.debugMu.Unlock()
		if round := ls.state.Current(); round != nil {
			round.MapEvent(ev, ls.broker.Publish)
		}
		m.debugMu.Lock()
		m.debugProcessed = string(ev.Type)
		m.debugMu.Unlock()
	}
	ls.state.Close()
	m.mu.Lock()
	if m.live[ls.conv.ID] == ls {
		delete(m.live, ls.conv.ID)
	}
	m.mu.Unlock()
}

func (m *Manager) mapper(ls *liveSession, regenerateOf string) *sessionproto.EventMapper {
	mapper := sessionproto.NewEventMapper(ls.conv.ID, ls.userID)
	mapper.RegenerateOf = regenerateOf
	suppress, scope := m.opts.SuppressApprovalUI, m.opts.ApprovalScope
	if as, ok := m.opts.Extensions.(ApprovalSettingsExtension); ok {
		suppress, scope = as.ApprovalSettings()
	}
	mapper.SuppressApprovalUI = suppress
	mapper.ApprovalScope = scope
	mapper.Bind(sessionproto.MapperContext{
		Create: func(parts []sessionproto.AgentMessagePart) (*sessionproto.OutboundMessage, error) {
			row := &sessionproto.Message{
				ConversationID: ls.conv.ID,
				Role:           "assistant",
				Parts:          sessionproto.MustMarshalParts(parts),
				State:          sessionproto.AgentMessageStateStreaming,
				RegenerateOf:   regenerateOf,
				CreatedAt:      m.now(),
				UpdatedAt:      m.now(),
			}
			if err := m.opts.Store.Append(m.baseContext(), ls.conv.ID, row); err != nil {
				return nil, err
			}
			ls.state.SetRoundMessage(ls.state.Current(), row.ID, row.Seq)
			return &sessionproto.OutboundMessage{ID: row.ID, Seq: row.Seq}, nil
		},
		Persist: func(id, content, parts, state, reason string) error {
			ctx, cancel := context.WithTimeout(m.baseContext(), 10*time.Second)
			defer cancel()
			if err := m.opts.Store.UpdateContent(ctx, id, content, parts); err != nil {
				return err
			}
			return m.opts.Store.UpdateState(ctx, id, state, reason)
		},
		OnUsage: func(tokens int64) {
			// Do not call Round.MessageID here: MapEvent already holds the
			// mapper lock and MessageID would self-deadlock.
			msgID, _ := ls.state.RoundMessage()
			if msgID != "" {
				// Never write usage synchronously inside the mapper lock: a slow
				// DB write would block the pump before the Done event. The write
				// is tracked so Close drains it (M7).
				id := msgID
				n := tokens
				m.spawnUsage(func(ctx context.Context) {
					raw, err := json.Marshal(map[string]any{"tokens": n})
					if err != nil {
						return
					}
					ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
					defer cancel()
					_ = m.opts.Store.UpdateUsage(ctx, id, string(raw))
				})
			}
			if m.opts.Extensions != nil {
				m.opts.Extensions.OnUsage(m.baseContext(), ls.conv, Usage{Tokens: tokens})
			}
		},
		OnRoundStart: func(messageID string) {
			if te, ok := m.opts.Extensions.(TurnExtension); ok {
				te.OnTurnStart(m.baseContext(), ls.conv, ls.userID, messageID)
			}
		},
		OnRoundEnd: func(state, reason string) {
			m.debugMu.Lock()
			m.debugFinal++
			m.debugMu.Unlock()
			messageID, _ := ls.state.RoundMessage()
			release := ls.state.End(ls.state.Current())
			if release != nil {
				release()
			}
			if te, ok := m.opts.Extensions.(TurnExtension); ok {
				te.OnTurnEnd(m.baseContext(), ls.conv, ls.userID, messageID, state, reason)
			}
		},
		ClearQuestions: func(messageID string) {},
	})
	return mapper
}

func (m *Manager) SendMessage(ctx context.Context, userID, convID string, req *sessionproto.MessageSendData) (*sessionproto.AckData, error) {
	if req == nil || len(req.Parts) == 0 {
		return nil, fmt.Errorf("%w: parts", ErrInvalid)
	}
	conv, err := m.opts.Store.GetConversation(ctx, userID, convID)
	if err != nil {
		return nil, err
	}
	if req.ClientMsgID != "" {
		if existing, err := m.opts.Store.GetByClientMsgID(ctx, convID, req.ClientMsgID); err == nil && existing != nil {
			return &sessionproto.AckData{ClientMsgID: req.ClientMsgID, Seq: existing.Seq, MessageID: existing.ID, Ts: existing.CreatedAt.UnixMilli()}, nil
		} else if err != nil && !errors.Is(err, ErrNotFound) {
			return nil, err
		}
	}
	row := &sessionproto.Message{
		ConversationID: convID,
		ClientMsgID:    req.ClientMsgID,
		Role:           "user",
		Content:        sessionproto.ContentOfParts(req.Parts),
		Parts:          sessionproto.MustMarshalParts(req.Parts),
		State:          sessionproto.AgentMessageStateFinal,
		CreatedAt:      m.now(),
		UpdatedAt:      m.now(),
	}
	if err := m.opts.Store.Append(ctx, convID, row); err != nil {
		return nil, err
	}
	ack := &sessionproto.AckData{ClientMsgID: req.ClientMsgID, Seq: row.Seq, MessageID: row.ID, Ts: row.CreatedAt.UnixMilli()}
	broker := m.brokerFor(convID)
	broker.Publish(sessionproto.AckEnvelope(convID, *ack))
	broker.Publish(sessionproto.Persistent(sessionproto.AgentEventMessageNew, convID, row.Seq,
		sessionproto.MessageNewData{Message: protocolMessage(row, userID)}))

	if err := m.startRound(ctx, conv, userID, req.Parts, ""); err != nil {
		return ack, err
	}
	return ack, nil
}

// startRound prepares and feeds one model turn. regenerateOf marks the new
// assistant message when this is a retry; it is empty for a normal send.
func (m *Manager) startRound(ctx context.Context, conv *Conversation, userID string, parts []sessionproto.AgentMessagePart, regenerateOf string) error {
	modelParts := parts
	var release func()
	if te, ok := m.opts.Extensions.(TurnExtension); ok {
		var err error
		modelParts, release, err = te.PrepareTurn(ctx, conv, userID, parts)
		if err != nil {
			return err
		}
	}
	ls, err := m.liveFor(ctx, conv, userID)
	if err != nil {
		if release != nil {
			release()
		}
		return err
	}
	if !ls.state.Busy() {
		if ac, ok := ls.rt.(interface{ AutoCompact(context.Context) error }); ok {
			_ = ac.AutoCompact(ctx)
		}
	}
	mapper := m.mapper(ls, regenerateOf)
	broker := m.brokerFor(conv.ID)
	if !ls.state.Begin(mapper, release) {
		if release != nil {
			release()
		}
		return fmt.Errorf("%w: conversation is busy", ErrConflict)
	}
	mapper.StartRound(broker.Publish)
	if _, err := ls.rt.Send(ctx, modelParts); err != nil {
		mapper.AbortRound(broker.Publish, sessionproto.AgentFailReasonUnknown)
		if r := ls.state.End(mapper); r != nil {
			r()
		}
		return err
	}
	return nil
}

// Busy reports whether a turn is currently running for the conversation.
func (m *Manager) Busy(convID string) bool {
	m.mu.Lock()
	ls := m.live[convID]
	m.mu.Unlock()
	return ls != nil && ls.state.Busy()
}

// CloseConversation stops and forgets the conversation runtime. The persisted
// conversation is untouched; the next Send creates a fresh runtime.
func (m *Manager) CloseConversation(ctx context.Context, convID string) error {
	m.mu.Lock()
	ls := m.live[convID]
	delete(m.live, convID)
	m.mu.Unlock()
	var broker *sessionproto.Broker
	if m.opts.Broker == nil {
		if v, ok := m.broker.LoadAndDelete(convID); ok {
			broker = v.(*sessionproto.Broker)
		}
	}
	if ls != nil {
		_ = ls.rt.Close(ctx)
		ls.state.Close()
	}
	if broker != nil {
		broker.Close()
	}
	return nil
}

// Publish sends one transient protocol frame to the conversation's
// subscribers. Hosts use it for product events (cost backfill, compaction)
// without reaching into the broker.
func (m *Manager) Publish(convID, eventType string, data any) {
	if m == nil || convID == "" || eventType == "" {
		return
	}
	m.brokerFor(convID).Publish(sessionproto.Transient(eventType, convID, data))
}

// ClearMemoryRuntime is implemented by runtimes that can drop their in-memory
// (and provider-backed) conversation summary after a product-level clear.
type ClearMemoryRuntime interface {
	ClearMemory(ctx context.Context) error
}

// ClearMemory clears the live runtime's memory. A conversation without a live
// runtime is already clean from the manager's point of view; the host clears
// its persisted summary separately.
func (m *Manager) ClearMemory(ctx context.Context, userID, convID string) error {
	if _, err := m.opts.Store.GetConversation(ctx, userID, convID); err != nil {
		return err
	}
	m.mu.Lock()
	ls := m.live[convID]
	m.mu.Unlock()
	if ls == nil {
		return nil
	}
	if rt, ok := ls.rt.(ClearMemoryRuntime); ok {
		return rt.ClearMemory(ctx)
	}
	return nil
}

// CompactRuntime is implemented by runtimes that can compact their context on
// demand. The manager uses it for the manual /compact path.
type CompactRuntime interface {
	Compact(ctx context.Context, instructions string) (*cortexsession.CompactResult, error)
}

// CompactConversation compacts the conversation context. A live runtime is
// created on demand, so manual compaction works after a process restart too.
func (m *Manager) CompactConversation(ctx context.Context, userID, convID, instructions string) (*cortexsession.CompactResult, error) {
	conv, err := m.opts.Store.GetConversation(ctx, userID, convID)
	if err != nil {
		return nil, err
	}
	ls, err := m.liveFor(ctx, conv, userID)
	if err != nil {
		return nil, err
	}
	if ls.state.Busy() {
		return nil, fmt.Errorf("%w: conversation is busy", ErrConflict)
	}
	rt, ok := ls.rt.(CompactRuntime)
	if !ok {
		return nil, ErrNotImplemented
	}
	return rt.Compact(ctx, instructions)
}

func (m *Manager) MarkRead(ctx context.Context, userID, convID string, seq int64) error {
	return m.opts.Store.MarkRead(ctx, userID, convID, seq)
}

func (m *Manager) CancelTurn(ctx context.Context, userID, convID string) error {
	if _, err := m.opts.Store.GetConversation(ctx, userID, convID); err != nil {
		return err
	}
	m.mu.Lock()
	ls := m.live[convID]
	m.mu.Unlock()
	if ls == nil {
		return nil
	}
	if round := ls.state.Current(); round != nil {
		if c, ok := round.(interface{ MarkCancelled() }); ok {
			c.MarkCancelled()
		}
	}
	return ls.rt.Cancel(ctx)
}

// Regenerate starts a new assistant message for the turn that produced or
// belonged to messageID. The original row is kept; the new assistant row gets
// regenerate_of=messageID and a fresh seq.
func (m *Manager) Regenerate(ctx context.Context, userID, convID, messageID string) error {
	conv, err := m.opts.Store.GetConversation(ctx, userID, convID)
	if err != nil {
		return err
	}
	original, err := m.opts.Store.GetByID(ctx, convID, messageID)
	if err != nil {
		return err
	}
	parts, err := m.regenerateParts(ctx, convID, original)
	if err != nil {
		return err
	}
	return m.startRound(ctx, conv, userID, parts, original.ID)
}

// regenerateParts picks the input that should be replayed: a user message
// replays itself, while retrying an assistant (usually failed) message replays
// the nearest preceding user message. Without that, a retry would feed the
// model its own partial answer.
func (m *Manager) regenerateParts(ctx context.Context, convID string, original *sessionproto.Message) ([]sessionproto.AgentMessagePart, error) {
	parts := sessionproto.UnrollParts(original.Parts)
	if original.Role != "user" {
		before := original.Seq
		rows, _, err := m.opts.Store.GetPage(ctx, convID, nil, &before, 200)
		if err != nil {
			return nil, err
		}
		for i := len(rows) - 1; i >= 0; i-- {
			if rows[i].Role == "user" {
				parts = sessionproto.UnrollParts(rows[i].Parts)
				break
			}
		}
	}
	if len(parts) == 0 && original.Content != "" {
		parts = []sessionproto.AgentMessagePart{{Idx: 0, Type: sessionproto.AgentPartTypeText, Content: original.Content}}
	}
	if len(parts) == 0 {
		return nil, fmt.Errorf("%w: message has no content", ErrInvalid)
	}
	return parts, nil
}

// RecallMessage keeps the seq slot and only changes state, then broadcasts the
// recall to every subscriber of the conversation.
func (m *Manager) RecallMessage(ctx context.Context, userID, convID, messageID string) error {
	if _, err := m.opts.Store.GetConversation(ctx, userID, convID); err != nil {
		return err
	}
	row, err := m.opts.Store.GetByID(ctx, convID, messageID)
	if err != nil {
		return err
	}
	if row.State == sessionproto.AgentMessageStateRecalled {
		return nil
	}
	if err := m.opts.Store.UpdateState(ctx, messageID, sessionproto.AgentMessageStateRecalled, ""); err != nil {
		return err
	}
	m.brokerFor(convID).Publish(sessionproto.RecallEnvelope(convID, messageID, row.Seq))
	return nil
}

func (m *Manager) RespondApproval(requestID string, approved bool) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, ls := range m.live {
		if r, ok := ls.rt.(interface{ RespondApproval(string, bool) bool }); ok {
			if r.RespondApproval(requestID, approved) {
				return true
			}
		}
	}
	return false
}

func (m *Manager) RespondQuestion(ctx context.Context, userID, convID string, req *sessionproto.QuestionRespondData) error {
	if req == nil {
		return ErrInvalid
	}
	if _, err := m.opts.Store.GetConversation(ctx, userID, convID); err != nil {
		return err
	}
	m.mu.Lock()
	ls := m.live[convID]
	m.mu.Unlock()
	if ls == nil {
		return ErrNotFound
	}
	r, ok := ls.rt.(interface {
		RespondQuestion(context.Context, *sessionproto.QuestionRespondData) error
	})
	if !ok {
		return ErrNotImplemented
	}
	return r.RespondQuestion(ctx, req)
}

func (m *Manager) ConversationIDs(ctx context.Context, userID string) ([]string, error) {
	convs, err := m.opts.Store.ListConversations(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(convs))
	for _, c := range convs {
		out = append(out, c.ID)
	}
	return out, nil
}

func (m *Manager) Subscribe(ctx context.Context, userID, convID string) (<-chan sessionproto.AgentEnvelope, func(), error) {
	if _, err := m.opts.Store.GetConversation(ctx, userID, convID); err != nil {
		return nil, nil, err
	}
	ch, unsub := m.brokerFor(convID).Subscribe()
	return ch, unsub, nil
}

func (m *Manager) SnapshotAll(ctx context.Context, userID string) []sessionproto.AgentEnvelope {
	convs, err := m.opts.Store.ListConversations(ctx, userID)
	if err != nil {
		return nil
	}
	out := make([]sessionproto.AgentEnvelope, 0, len(convs))
	for _, c := range convs {
		maxSeq, err := m.opts.Store.MaxSeq(ctx, c.ID)
		if err != nil {
			continue
		}
		out = append(out, sessionproto.SnapshotFrame(c.ID, maxSeq))
	}
	return out
}

func (m *Manager) ListMessagesPage(ctx context.Context, userID, convID string, sinceSeq, beforeSeq *int64, limit int) (*sessionproto.AgentMessagesPage, error) {
	if _, err := m.opts.Store.GetConversation(ctx, userID, convID); err != nil {
		return nil, err
	}
	rows, hasMore, err := m.opts.Store.GetPage(ctx, convID, sinceSeq, beforeSeq, limit)
	if err != nil {
		return nil, err
	}
	msgs := make([]sessionproto.AgentMessage, 0, len(rows))
	for _, row := range rows {
		msgs = append(msgs, protocolMessage(row, userID))
	}
	next := int64(1)
	if len(rows) > 0 {
		next = rows[len(rows)-1].Seq + 1
	} else if sinceSeq != nil {
		next = *sinceSeq + 1
	}
	return &sessionproto.AgentMessagesPage{Messages: msgs, NextSeq: next, HasMore: hasMore}, nil
}

func (m *Manager) ErrorFrame(convID *string, err error, ref *string) sessionproto.AgentEnvelope {
	code := 500
	msg := "服务端内部错误"
	switch {
	case errors.Is(err, ErrUnauthorized):
		code, msg = 401, "未登录"
	case errors.Is(err, ErrForbidden):
		code, msg = 403, "无权访问"
	case errors.Is(err, ErrNotFound):
		code, msg = 404, "资源不存在"
	case errors.Is(err, ErrInvalid):
		code, msg = 400, "参数不合法"
	case errors.Is(err, ErrConflict):
		code, msg = 409, "会话正在生成"
	}
	if err != nil && code >= 500 {
		msg = err.Error()
	}
	return sessionproto.ErrorEnvelope(convID, code, msg, ref)
}

func protocolMessage(row *sessionproto.Message, userID string) sessionproto.AgentMessage {
	parts := sessionproto.UnrollParts(row.Parts)
	if parts == nil {
		parts = []sessionproto.AgentMessagePart{}
	}
	sender := sessionproto.AgentPrincipal{Type: sessionproto.AgentPrincipalUser, ID: userID}
	if row.Role == "assistant" {
		sender = sessionproto.AgentPrincipal{Type: sessionproto.AgentPrincipalAgent, ID: "agent"}
	}
	clientMsgID := row.ClientMsgID
	if clientMsgID == "" {
		clientMsgID = "srv:" + row.ID
	}
	msg := sessionproto.AgentMessage{
		ID: row.ID, ConvID: row.ConversationID, Seq: row.Seq,
		Sender: sender, ClientMsgID: clientMsgID, Parts: parts, State: row.State,
		CreatedAt: row.CreatedAt.UnixMilli(), UpdatedAt: row.UpdatedAt.UnixMilli(),
	}
	if row.Reason != "" {
		reason := row.Reason
		msg.Reason = &reason
	}
	if row.ReplyTo != "" {
		v := row.ReplyTo
		msg.ReplyTo = &v
	}
	if row.RegenerateOf != "" {
		v := row.RegenerateOf
		msg.RegenerateOf = &v
	}
	return msg
}

var _ transport.WSHost = (*Manager)(nil)
