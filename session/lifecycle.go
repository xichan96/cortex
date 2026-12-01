package session

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/xichan96/cortex/agent/engine"
	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/pkg/logger"
	"github.com/xichan96/cortex/pkg/shell"

	sessionQueue "github.com/xichan96/cortex/session/queue"
)

// Close-drain budgets: every wait on shutdown is bounded, so a wedged memory
// provider or background process delays Close instead of hanging it forever.
const (
	sessionEngineDrainTimeout = engine.DefaultCompressionDrainTimeout
	sessionBackgroundTimeout  = shell.DefaultBackgroundCloseTimeout
)

// Start begins the session run loop.
func (s *Session) Start() {
	s.wg.Add(1)
	go s.run()
}

func (s *Session) run() {
	defer s.wg.Done()
	defer close(s.output)

	queueChan := func() <-chan *sessionQueue.Item {
		if s.queue != nil {
			return s.queue.OutputChan()
		}
		return nil
	}()

	// 新增（S4/B2，subagent-s3s4 §7.3）：mailbox 到达唤醒源。nil = 无唤醒，行为同现状。
	var wakeCh <-chan struct{}
	if s.wake != nil {
		wakeCh = s.wake.Wake()
	}

	for {
		select {
		case <-s.ctx.Done():
			s.mu.Lock()
			s.running = false
			s.mu.Unlock()
			return
		case input, ok := <-s.input:
			if !ok {
				return
			}
			switch in := input.(type) {
			case types.AgentInput:
				s.processInputWithAgentInput(in)
			case *questionAnswerInput:
				s.executeWithInput(s.ctx, types.NewAgentInput(in.text), questionAnswerDisplay)
			case string:
				s.processInput(in)
			default:
				s.processInput(fmt.Sprintf("%v", input))
			}
		case item, ok := <-queueChan:
			if !ok {
				return
			}
			s.processQueueItem(item)
		case _, ok := <-wakeCh:
			if !ok {
				return
			}
			s.onSubagentCompletion()
		}
	}
}

// Stop stops the running turn and releases its cancellation.
func (s *Session) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.running {
		s.cancel()
		s.running = false
	}
}

// Close stops the session loop and releases everything it owns: queued work,
// in-flight asynchronous memory compression, and background shells. It is
// idempotent (every underlying Close is), and every wait is bounded so a
// wedged provider or process cannot hang shutdown.
//
// Compression is drained before the background manager is closed because both
// may touch session resources: the provider must finish its last write before
// callers consider the session gone.
func (s *Session) Close() {
	s.Stop()
	if s.queue != nil {
		s.queue.Close()
	}
	s.wg.Wait()

	if s.agent != nil {
		ctx, cancel := context.WithTimeout(context.Background(), sessionEngineDrainTimeout)
		if err := s.agent.Close(ctx); err != nil {
			logger.Warn("[session] async compression did not drain before close",
				slog.String("session_id", s.id),
				slog.String("error", err.Error()))
		}
		cancel()
	}

	if s.bgManager != nil {
		ctx, cancel := context.WithTimeout(context.Background(), sessionBackgroundTimeout)
		if err := s.bgManager.Close(ctx); err != nil {
			logger.Warn("[session] background shells did not exit before close",
				slog.String("session_id", s.id),
				slog.String("error", err.Error()))
		}
		cancel()
	}

	s.observersMu.Lock()
	for id := range s.observers {
		delete(s.observers, id)
	}
	s.observersMu.Unlock()
}
