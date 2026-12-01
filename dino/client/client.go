package client

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"github.com/xichan96/cortex/agent/question"
	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/pkg/logger"
)

// Client owns a set of named sessions created from one factory. It is safe
// for concurrent use.
type Client struct {
	factory  DinoFactory
	cfg      *clientConfig
	mu       sync.RWMutex
	sessions map[string]*ClientSession
}

// ClientOption mutates the client configuration during construction.
type ClientOption func(*clientConfig)

type clientConfig struct {
	sessionBufferSize int
	enableQueue       bool
	queueMaxSize      int
	queueMaxPending   int
}

// WithSessionBufferSize sets the event buffer size for sessions created by
// the client.
func WithSessionBufferSize(size int) ClientOption {
	return func(c *clientConfig) {
		c.sessionBufferSize = size
	}
}

// WithSessionQueueEnabled turns on the turn queue for sessions created by the
// client.
func WithSessionQueueEnabled(maxSize, maxPending int) ClientOption {
	return func(c *clientConfig) {
		c.enableQueue = true
		c.queueMaxSize = maxSize
		c.queueMaxPending = maxPending
	}
}

// NewClient returns a client that creates sessions through factory.
func NewClient(factory DinoFactory, opts ...ClientOption) *Client {
	cfg := &clientConfig{
		sessionBufferSize: 100,
		enableQueue:       false,
	}
	for _, opt := range opts {
		opt(cfg)
	}

	return &Client{
		factory:  factory,
		cfg:      cfg,
		sessions: make(map[string]*ClientSession),
	}
}

func (c *Client) CreateSession(ctx context.Context, sessionID string) (*ClientSession, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if session, exists := c.sessions[sessionID]; exists {
		return session, nil
	}

	var opts []SessionOption
	opts = append(opts, WithInputBufferSize(c.getConfig().sessionBufferSize))
	opts = append(opts, WithOutputBufferSize(c.getConfig().sessionBufferSize))

	if c.getConfig().enableQueue {
		opts = append(opts, WithQueueEnabled(c.getConfig().queueMaxSize, c.getConfig().queueMaxPending))
	}

	session, err := c.factory.CreateSession(ctx, sessionID, opts...)
	if err != nil {
		return nil, err
	}

	bufSize := c.getConfig().sessionBufferSize
	clientSession := &ClientSession{
		Session:    session,
		inputChan:  make(chan interface{}, bufSize),
		outputChan: make(chan *Event, bufSize),
		doneChan:   make(chan struct{}),
		errChan:    make(chan error, 1),
		wg:         sync.WaitGroup{},
	}

	clientSession.wg.Add(1)
	go clientSession.forwardOutput()
	clientSession.wg.Add(1)
	go clientSession.handleInput()

	c.sessions[sessionID] = clientSession

	return clientSession, nil
}

func (c *Client) GetSession(sessionID string) *ClientSession {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.sessions[sessionID]
}

func (c *Client) CloseSession(sessionID string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if session, exists := c.sessions[sessionID]; exists {
		session.Close()
		delete(c.sessions, sessionID)
	}
}

func (c *Client) CloseAll() {
	c.mu.Lock()
	defer c.mu.Unlock()

	for _, session := range c.sessions {
		session.Close()
	}
	c.sessions = make(map[string]*ClientSession)
}

func (c *Client) getConfig() *clientConfig {
	return c.cfg
}

// SessionLister reports the session IDs held by a host.
type SessionLister interface {
	ListSessions() []string
}

func (c *Client) ListSessions() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()

	sessions := make([]string, 0, len(c.sessions))
	for id := range c.sessions {
		sessions = append(sessions, id)
	}
	return sessions
}

// NewAgentInput wraps plain user text as an agent input.
func NewAgentInput(text string) types.AgentInput {
	return types.NewAgentInput(text)
}

// ClientSession is a Session owned by a Client, with buffered input/output
// channels and event fan-out. Close it through the owning Client.
type ClientSession struct {
	*Session

	inputChan  chan interface{}
	outputChan chan *Event
	doneChan   chan struct{}
	errChan    chan error
	wg         sync.WaitGroup
	closeOnce  sync.Once

	// sendMu guards closed and the inputChan send: Close closes inputChan
	// after draining the forwarding goroutines, so Send must stop touching it
	// once Close has begun. Without this, Send after Close panics with
	// "send on closed channel".
	sendMu sync.Mutex
	closed bool
}

func (cs *ClientSession) Input() chan<- interface{} {
	return cs.inputChan
}

func (cs *ClientSession) Output() <-chan *Event {
	return cs.outputChan
}

func (cs *ClientSession) Done() <-chan struct{} {
	return cs.doneChan
}

func (cs *ClientSession) Err() <-chan error {
	return cs.errChan
}

func (cs *ClientSession) Send(ctx context.Context, input types.AgentInput) error {
	cs.sendMu.Lock()
	defer cs.sendMu.Unlock()
	if cs.closed {
		return errors.New("session closed")
	}
	select {
	case cs.inputChan <- input:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-cs.doneChan:
		return errors.New("session closed")
	}
}

func (cs *ClientSession) SendAndWait(ctx context.Context, input types.AgentInput) (*Event, error) {
	if err := cs.Send(ctx, input); err != nil {
		return nil, err
	}

	for {
		select {
		case event, ok := <-cs.outputChan:
			if !ok {
				return nil, errors.New("session closed")
			}
			if event.IsDone() || event.IsError() {
				var err error
				if event.Error != "" {
					err = errors.New(event.Error)
				}
				return event, err
			}
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-cs.doneChan:
			return nil, errors.New("session closed")
		}
	}
}

func (cs *ClientSession) Subscribe(observer Observer) string {
	return cs.Session.Subscribe(observer)
}

func (cs *ClientSession) Unsubscribe(id string) {
	cs.Session.Unsubscribe(id)
}

func (cs *ClientSession) SubscribeFunc(fn func(*Event)) string {
	return cs.Session.Subscribe(ObserverFunc(fn))
}

func (cs *ClientSession) Close() {
	cs.closeOnce.Do(func() {
		close(cs.doneChan)

		// Stop new sends before the channels below are closed. An in-flight
		// Send is already selecting on doneChan, so this lock is bounded.
		cs.sendMu.Lock()
		cs.closed = true
		cs.sendMu.Unlock()

		if cs.Session != nil {
			cs.Session.Close()
		}
		cs.wg.Wait()

		close(cs.inputChan)
		close(cs.outputChan)
		close(cs.errChan)
	})
}

func (cs *ClientSession) handleInput() {
	defer cs.wg.Done()

	defer func() {
		if r := recover(); r != nil {
			err := fmt.Errorf("handleInput panic: %v", r)
			logger.Error("[ClientSession]", slog.String("error", err.Error()))
			select {
			case cs.errChan <- err:
			case <-cs.doneChan:
			}
		}
	}()

	if cs.Session == nil {
		return
	}

	input := cs.Session.Input()
	ctx := cs.Session.Context()

	for {
		select {
		case msg, ok := <-cs.inputChan:
			if !ok {
				return
			}
			// The session run loop may have exited (session Close cancels ctx)
			// while a message is in flight; a bare send would block Close
			// forever at wg.Wait.
			select {
			case input <- msg:
			case <-ctx.Done():
				return
			case <-cs.doneChan:
				return
			}
		case <-ctx.Done():
			return
		}
	}
}

func (cs *ClientSession) sendError(err error) {
	select {
	case cs.errChan <- err:
	default:
	}
}

func (cs *ClientSession) forwardOutput() {
	defer cs.wg.Done()

	defer func() {
		if r := recover(); r != nil {
			err := fmt.Errorf("forwardOutput panic: %v", r)
			logger.Error("[ClientSession]", slog.String("error", err.Error()))
			select {
			case cs.errChan <- err:
			case <-cs.doneChan:
			}
		}
	}()

	if cs.Session == nil {
		return
	}

	output := cs.Session.Output()
	ctx := cs.Session.Context()

	var pending []*Event
	for {
		if len(pending) == 0 {
			select {
			case <-cs.doneChan:
				return
			case <-ctx.Done():
				return
			case ev, ok := <-output:
				if !ok {
					return
				}
				pending = append(pending, ev)
			}
			continue
		}

		select {
		case cs.outputChan <- pending[0]:
			pending = pending[1:]
		case <-cs.doneChan:
			return
		case <-ctx.Done():
			return
		case ev, ok := <-output:
			if !ok {
				for _, e := range pending {
					select {
					case cs.outputChan <- e:
					case <-cs.doneChan:
						return
					case <-ctx.Done():
						return
					}
				}
				return
			}
			pending = append(pending, ev)
		}
	}
}

// EventHandler consumes one session event.
type EventHandler func(event *Event)

// HandlerBuilder collects per-event-type callbacks and subscribes them to a
// session as a single handler.
type HandlerBuilder struct {
	session           *ClientSession
	onMessage         func(content string)
	onSubagentMessage func(content string) // S4/B2：Source=subagent 的幽灵消息，按需折叠
	onThinking        func(thinking string)
	onToolCall        func(toolName string, input map[string]interface{})
	onToolResult      func(toolName string, output interface{})
	onError           func(err string)
	onDone            func()
	onApproval        func(toolName string, approved bool)
	onQuestion        func(question string, toolCallID string)
	onQuestions       func(questionID, toolCallID string, questions []question.Spec)
}

func (hb *HandlerBuilder) OnMessage(fn func(content string)) *HandlerBuilder {
	hb.onMessage = fn
	return hb
}

// OnSubagentMessage 注册子代理完成唤醒注入消息的回调（S4/B2）。不注册时这些
// "幽灵消息"被折叠（默认不喷 UI）；注册后由调用方决定如何展示。
func (hb *HandlerBuilder) OnSubagentMessage(fn func(content string)) *HandlerBuilder {
	hb.onSubagentMessage = fn
	return hb
}

func (hb *HandlerBuilder) OnThinking(fn func(thinking string)) *HandlerBuilder {
	hb.onThinking = fn
	return hb
}

func (hb *HandlerBuilder) OnToolCall(fn func(toolName string, input map[string]interface{})) *HandlerBuilder {
	hb.onToolCall = fn
	return hb
}

func (hb *HandlerBuilder) OnToolResult(fn func(toolName string, output interface{})) *HandlerBuilder {
	hb.onToolResult = fn
	return hb
}

func (hb *HandlerBuilder) OnError(fn func(err string)) *HandlerBuilder {
	hb.onError = fn
	return hb
}

func (hb *HandlerBuilder) OnDone(fn func()) *HandlerBuilder {
	hb.onDone = fn
	return hb
}

func (hb *HandlerBuilder) OnApproval(fn func(toolName string, approved bool)) *HandlerBuilder {
	hb.onApproval = fn
	return hb
}

// OnQuestion 注册 question 工具提问回调（P2.1）。question 工具被调用且返回
// SentinelQuestionResult 时触发，调用方可把问题展示给用户。
// 同轮阻塞模式下答案应通过 OnQuestions 拿到的请求 ID 调用
// Session.AnswerQuestionWithData；本回调的 toolCallID 只适合旧模式。
func (hb *HandlerBuilder) OnQuestion(fn func(question string, toolCallID string)) *HandlerBuilder {
	hb.onQuestion = fn
	return hb
}

// OnQuestions 注册结构化提问回调。questionID 是同轮阻塞模式的请求 ID（用
// Session.AnswerQuestionWithData 回灌）；旧模式下它为空，答案走 AnswerQuestion。
// OnQuestion 仍会同时触发（携带首题文本），方便未迁移的调用方。
func (hb *HandlerBuilder) OnQuestions(fn func(questionID, toolCallID string, questions []question.Spec)) *HandlerBuilder {
	hb.onQuestions = fn
	return hb
}

func (hb *HandlerBuilder) Build() string {
	handler := func(event *Event) {
		switch event.Type {
		case EventTypeMessage:
			// S4/B2（评审 O-3）：唤醒注入 turn 以 Source=subagent 标记，onMessage
			// 消费方按需折叠（幽灵用户消息不喷 UI）。默认源（user）行为不变。
			if event.Source == EventSourceSubagent {
				if hb.onSubagentMessage != nil {
					hb.onSubagentMessage(event.Content)
				}
				break
			}
			if hb.onMessage != nil {
				hb.onMessage(event.Content)
			}
		case EventTypeThinking:
			if hb.onThinking != nil {
				// dino's engine path carries reasoning text in Content (see
				// session.forwardStreamResult); Thinking stays for producers
				// that set it explicitly.
				thinking := event.Thinking
				if thinking == "" {
					thinking = event.Content
				}
				hb.onThinking(thinking)
			}
		case EventTypeToolCall:
			if hb.onToolCall != nil {
				hb.onToolCall(event.ToolName, event.ToolInput)
			}
		case EventTypeToolResult:
			if hb.onToolResult != nil {
				hb.onToolResult(event.ToolName, event.ToolOutput)
			}
		case EventTypeError:
			if hb.onError != nil {
				hb.onError(event.Error)
			}
		case EventTypeDone:
			if hb.onDone != nil {
				hb.onDone()
			}
		case EventTypeApproval, EventTypeApproved:
			if hb.onApproval != nil {
				hb.onApproval(event.ToolName, event.Approved)
			}
		case EventTypeQuestion:
			if hb.onQuestions != nil && len(event.Questions) > 0 {
				hb.onQuestions(event.QuestionID, event.ToolCallID, event.Questions)
			}
			if hb.onQuestion != nil {
				hb.onQuestion(event.Question, event.ToolCallID)
			}
		}
	}
	return hb.session.SubscribeFunc(handler)
}

func (cs *ClientSession) Handler() *HandlerBuilder {
	return &HandlerBuilder{session: cs}
}
