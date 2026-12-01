package session

import (
	"time"

	agentutils "github.com/xichan96/cortex/agent/utils"
	sessionQueue "github.com/xichan96/cortex/session/queue"
)

// Enqueue submits one item to the session queue at the given priority.
func (s *Session) Enqueue(content string, priority sessionQueue.Priority) (<-chan *sessionQueue.Result, error) {
	return s.queue.Enqueue(s.ctx, content, priority)
}

// EnqueueBatch submits several items and returns one result channel per item.
func (s *Session) EnqueueBatch(contents []string, priority sessionQueue.Priority) ([]<-chan *sessionQueue.Result, error) {
	return s.queue.EnqueueBatch(s.ctx, contents, priority)
}

// QueueSize returns the number of queued, not-yet-dispatched items.
func (s *Session) QueueSize() int {
	return s.queue.Size()
}

// QueuePending returns the number of items currently being processed.
func (s *Session) QueuePending() int {
	return s.queue.Pending()
}

// QueueStats returns a snapshot of queue depth and throughput counters.
func (s *Session) QueueStats() sessionQueue.Stats {
	return s.queue.GetStats()
}

func (s *Session) processQueueItem(item *sessionQueue.Item) {
	startTime := time.Now()
	result := s.processInputWithResult(item.Content)
	duration := time.Since(startTime)

	if s.factory != nil {
		s.factory.RecordLoop(s.id, agentutils.LoopDetectAction{Type: "output", Content: result.Content})
	}
	if result.ToolCalls != nil && s.factory != nil {
		s.factory.RecordTokens(s.ctx, s.id, result.Usage.TotalTokens)
	}

	s.queue.Complete(item, &sessionQueue.Result{
		Output:   result.Content,
		Error:    result.Error,
		Duration: duration,
	})
}
