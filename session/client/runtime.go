package client

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/xichan96/cortex/agent/types"
	sessionQueue "github.com/xichan96/cortex/session/queue"
	"github.com/xichan96/cortex/session/runtime"
)

// SessionRuntime adapts a session ClientSession to the transport-neutral
// sessionruntime.Runtime contract. It owns one session and translates the
// session's event stream into runtime events.
//
// This is the bridge used by transports: the transports speak
// sessionruntime.Runtime, while existing session sessions keep their current
// execution path. Queue delivery is best-effort (session's Session.Enqueue),
// and Entries is backed by the session's MemoryProvider until live transcripts
// are wired.
type SessionRuntime struct {
	cs *ClientSession

	mu       sync.Mutex
	closed   bool
	running  bool
	settled  chan struct{}
	settleOK bool
	seq      int64
	subs     map[uint64]func(sessionruntime.Event)
	nextSub  uint64

	messageStarted bool
	lastText       string
	pendingTools   int
	lastErr        string
}

// NewSessionRuntime starts the event translation loop for cs.
func NewSessionRuntime(cs *ClientSession) *SessionRuntime {
	a := &SessionRuntime{
		cs:   cs,
		subs: make(map[uint64]func(sessionruntime.Event)),
		seq:  0,
		settled: func() chan struct{} {
			ch := make(chan struct{})
			close(ch)
			return ch
		}(),
		settleOK: true,
	}
	go a.loop()
	return a
}

// Compile-time check.
var _ sessionruntime.Runtime = (*SessionRuntime)(nil)

func (a *SessionRuntime) loop() {
	for ev := range a.cs.Output() {
		a.handle(ev)
	}
	a.finish(false, "")
}

func (a *SessionRuntime) handle(ev *Event) {
	if ev == nil {
		return
	}
	switch ev.Type {
	case EventTypeMessage:
		a.mu.Lock()
		started := a.messageStarted
		a.messageStarted = true
		a.lastText += ev.Content
		text := ev.Content
		a.mu.Unlock()
		if !started {
			a.emit(sessionruntime.EventMessageStart, sessionruntime.MessagePayload{
				Message: sessionruntime.Message{Role: "assistant"},
			})
		}
		if text != "" {
			a.emit(sessionruntime.EventMessageUpdate, sessionruntime.MessageUpdatePayload{
				Role:         "assistant",
				ContentIndex: 0,
				Delta:        text,
			})
		}
	case EventTypeThinking:
		if ev.Thinking == "" {
			return
		}
		a.emit(sessionruntime.EventMessageUpdate, sessionruntime.MessageUpdatePayload{
			Role:         "assistant",
			ContentIndex: 1,
			Delta:        ev.Thinking,
		})
	case EventTypeToolStart, EventTypeToolCall:
		a.mu.Lock()
		a.pendingTools++
		a.mu.Unlock()
		args, _ := json.Marshal(ev.ToolInput)
		a.emit(sessionruntime.EventToolExecutionStart, sessionruntime.ToolExecutionStartPayload{
			ToolCallID: ev.ToolCallID,
			ToolName:   ev.ToolName,
			Args:       args,
		})
	case EventTypeToolResult:
		a.mu.Lock()
		if a.pendingTools > 0 {
			a.pendingTools--
		}
		a.mu.Unlock()
		result, _ := json.Marshal(ev.ToolOutput)
		a.emit(sessionruntime.EventToolExecutionEnd, sessionruntime.ToolExecutionEndPayload{
			ToolCallID: ev.ToolCallID,
			ToolName:   ev.ToolName,
			Result:     result,
		})
	case EventTypeError:
		a.finish(false, ev.Error)
	case EventTypeDone:
		a.finish(false, "")
	}
}

func (a *SessionRuntime) finish(aborted bool, errMsg string) {
	a.mu.Lock()
	if !a.running {
		a.mu.Unlock()
		return
	}
	a.running = false
	a.pendingTools = 0
	if errMsg != "" {
		a.lastErr = errMsg
	}
	settled := a.settled
	closeSettled := !a.settleOK
	if closeSettled {
		a.settleOK = true
	}
	text := a.lastText
	lastErr := a.lastErr
	a.mu.Unlock()

	payload := sessionruntime.AgentEndPayload{Aborted: aborted, Error: errMsg}
	if text != "" {
		payload.Messages = []sessionruntime.Message{{Role: "assistant", Text: text}}
	}
	if lastErr != "" && payload.Error == "" {
		payload.Error = lastErr
	}
	a.emit(sessionruntime.EventAgentEnd, payload)
	a.emit(sessionruntime.EventAgentSettled, sessionruntime.AgentSettledPayload{Aborted: aborted})

	// Publish settled only after the terminal events were delivered, so a
	// waiter that wakes on Settled can already observe the full event stream.
	if closeSettled {
		a.mu.Lock()
		if a.settled == settled {
			close(settled)
		}
		a.mu.Unlock()
	}
}

func (a *SessionRuntime) emit(t sessionruntime.EventType, payload any) {
	var raw json.RawMessage
	if payload != nil {
		if data, err := json.Marshal(payload); err == nil {
			raw = data
		}
	}
	a.mu.Lock()
	a.seq++
	ev := sessionruntime.Event{
		Type:      t,
		SessionID: a.cs.ID(),
		Seq:       a.seq,
		Timestamp: time.Now().UTC(),
		Payload:   raw,
	}
	subs := make([]func(sessionruntime.Event), 0, len(a.subs))
	for _, fn := range a.subs {
		subs = append(subs, fn)
	}
	a.mu.Unlock()
	for _, fn := range subs {
		fn(ev)
	}
}

// Prompt implements sessionruntime.Runtime.
func (a *SessionRuntime) Prompt(ctx context.Context, in sessionruntime.PromptInput) (sessionruntime.Disposition, error) {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return "", sessionruntime.ErrClosed
	}
	if a.running {
		switch in.StreamingBehavior {
		case sessionruntime.BehaviorSteer:
			a.mu.Unlock()
			if err := a.Steer(ctx, sessionruntime.Message{Text: in.Text, Images: in.Images}); err != nil {
				return "", err
			}
			return sessionruntime.DispositionQueued, nil
		case sessionruntime.BehaviorFollowUp:
			a.mu.Unlock()
			if err := a.FollowUp(ctx, sessionruntime.Message{Text: in.Text, Images: in.Images}); err != nil {
				return "", err
			}
			return sessionruntime.DispositionQueued, nil
		default:
			a.mu.Unlock()
			return "", sessionruntime.ErrBusy
		}
	}
	a.running = true
	a.messageStarted = false
	a.lastText = ""
	a.pendingTools = 0
	a.lastErr = ""
	a.settled = make(chan struct{})
	a.settleOK = false
	a.mu.Unlock()

	a.emit(sessionruntime.EventAgentStart, nil)
	a.emit(sessionruntime.EventTurnStart, nil)

	if err := a.cs.Send(ctx, types.AgentInput{Text: in.Text, Parts: imagesToParts(in.Images)}); err != nil {
		a.finish(false, err.Error())
		return "", err
	}
	return sessionruntime.DispositionStarted, nil
}

func imagesToParts(images []sessionruntime.Image) []types.MessagePart {
	if len(images) == 0 {
		return nil
	}
	parts := make([]types.MessagePart, 0, len(images))
	for _, img := range images {
		if len(img.Data) > 0 {
			parts = append(parts, types.ImageDataPart{Data: img.Data, MIMEType: img.MIMEType})
			continue
		}
		if img.URL != "" {
			parts = append(parts, types.ImageURLPart{URL: img.URL, Detail: img.Detail})
		}
	}
	return parts
}

// Steer implements sessionruntime.Runtime: the message is injected into the
// running turn before the model's next iteration (or submitted as a new turn
// when the session is idle), without cancelling in-flight work.
func (a *SessionRuntime) Steer(_ context.Context, m sessionruntime.Message) error {
	return a.cs.Steer(types.NewAgentInput(m.Text))
}

// FollowUp implements sessionruntime.Runtime.
func (a *SessionRuntime) FollowUp(_ context.Context, m sessionruntime.Message) error {
	_, err := a.cs.Enqueue(m.Text, sessionQueue.PriorityNormal)
	return err
}

// Abort implements sessionruntime.Runtime.
func (a *SessionRuntime) Abort(ctx context.Context) error {
	a.cs.CancelCurrentTurn()
	a.mu.Lock()
	settled := a.settled
	a.mu.Unlock()
	select {
	case <-settled:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Subscribe implements sessionruntime.Runtime.
func (a *SessionRuntime) Subscribe(fn func(sessionruntime.Event)) sessionruntime.Unsubscribe {
	if fn == nil {
		return func() {}
	}
	a.mu.Lock()
	id := a.nextSub
	a.nextSub++
	a.subs[id] = fn
	a.mu.Unlock()
	return func() {
		a.mu.Lock()
		delete(a.subs, id)
		a.mu.Unlock()
	}
}

// State implements sessionruntime.Runtime.
func (a *SessionRuntime) State() sessionruntime.StateSnapshot {
	a.mu.Lock()
	defer a.mu.Unlock()
	return sessionruntime.StateSnapshot{
		SessionID:        a.cs.ID(),
		IsStreaming:      a.running,
		PendingToolCalls: a.pendingTools,
		Error:            a.lastErr,
	}
}

// Entries implements sessionruntime.Runtime using the session's chat history. Live
// transcript entries are a later integration step.
func (a *SessionRuntime) Entries(ctx context.Context, q sessionruntime.EntryQuery) (*sessionruntime.EntriesResult, error) {
	mem := a.cs.GetMemory()
	if mem == nil {
		return &sessionruntime.EntriesResult{}, nil
	}
	msgs, err := mem.GetChatHistory(ctx)
	if err != nil {
		return nil, err
	}
	entries := make([]sessionruntime.Entry, 0, len(msgs))
	base := time.Now().UTC()
	for i, msg := range msgs {
		entries = append(entries, sessionruntime.Entry{
			Type:      sessionruntime.EntryMessage,
			ID:        fmt.Sprintf("msg-%d", i+1),
			Timestamp: base,
			Message:   &sessionruntime.Message{Role: msg.Role, Text: msg.Content, Source: "memory"},
		})
	}
	switch {
	case q.Since != "":
		idx := -1
		for i, e := range entries {
			if e.ID == q.Since {
				idx = i
				break
			}
		}
		if idx >= 0 {
			entries = entries[idx+1:]
		}
	case q.Limit > 0 && len(entries) > q.Limit:
		entries = entries[len(entries)-q.Limit:]
	}
	return &sessionruntime.EntriesResult{Entries: entries}, nil
}

// Settled implements sessionruntime.Runtime.
func (a *SessionRuntime) Settled() <-chan struct{} {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.settled
}

// Close implements sessionruntime.Runtime.
func (a *SessionRuntime) Close(ctx context.Context) error {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return nil
	}
	a.closed = true
	a.mu.Unlock()
	a.cs.Close()
	a.finish(false, "")
	return nil
}
