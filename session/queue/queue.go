// Package queue provides a bounded, three-tier priority task queue.
package queue

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

const (
	PriorityLow    = 0
	PriorityNormal = 1
	PriorityHigh   = 2

	// priorityLevels 是三档优先级的数量（Low/Normal/High）。
	priorityLevels = int(PriorityHigh) - int(PriorityLow) + 1
)

type Priority int

type Item struct {
	ID        string
	Content   string
	Priority  Priority
	CreatedAt time.Time
	Ch        chan *Result
}

type Result struct {
	Output   string
	Error    error
	Duration time.Duration
}

type Config struct {
	MaxSize    int
	MaxPending int
	Timeout    time.Duration
	// DisableProcessor 是否禁用后台消费协程（默认 false = 正常启动 run()）。
	// 测试置 true 可稳定验证 MaxSize 满队列语义（避免 run() 消费时序导致的 flaky）。
	DisableProcessor bool
}

func DefaultConfig() *Config {
	return &Config{
		MaxSize:    1000,
		MaxPending: 10,
		Timeout:    5 * time.Minute,
	}
}

// Interface 是任务队列的对外契约。
//
// 调度策略（Starvation policy）：严格优先级 High > Normal > Low，
// 同档 FIFO。run() 每次取当前最高非空档位的队首，因此只要 High/Normal
// 持续有任务到达，Low 就可能饥饿；当前不实现 aging/配额公平调度。
type Interface interface {
	Enqueue(ctx context.Context, content string, priority Priority) (<-chan *Result, error)
	EnqueueBatch(ctx context.Context, items []string, priority Priority) ([]<-chan *Result, error)
	OutputChan() <-chan *Item
	Complete(item *Item, result *Result)
	Size() int
	Pending() int
	GetStats() Stats
	Clear()
	Close()
}

type Stats struct {
	Size           int           `json:"size"`
	Pending        int           `json:"pending"`
	TotalEnqueued  int64         `json:"total_enqueued"`
	TotalProcessed int64         `json:"total_processed"`
	AvgWaitTime    time.Duration `json:"avg_wait_time"`
}

type queue struct {
	config *Config
	// queues 保存各档待消费条目；下标 = Priority - PriorityLow。每档独立 FIFO。
	queues [priorityLevels][]*Item
	// size 是 queues 中所有档位条目总数，用于一次性判断 MaxSize。
	size          int
	outputChan    chan *Item
	processing    map[string]*Item
	mu            sync.RWMutex
	closed        bool
	stats         Stats
	waitTimesMu   sync.Mutex
	totalWaitTime int64
	waitTimeCount int64
	// wake 在 Enqueue 后非阻塞唤醒 run()；容量 1 即可（有信号就会重新尝试出队）。
	wake   chan struct{}
	done   chan struct{}
	doneWg sync.WaitGroup
}

func New(cfg *Config) Interface {
	if cfg == nil {
		cfg = DefaultConfig()
	}
	// 拷贝后再填默认值：调用方可能复用同一个 *Config，不能被 New 修改。
	copied := *cfg
	if copied.MaxSize <= 0 {
		copied.MaxSize = 1000
	}
	if copied.MaxPending <= 0 {
		copied.MaxPending = 10
	}
	if copied.Timeout <= 0 {
		copied.Timeout = 5 * time.Minute
	}

	q := &queue{
		config:     &copied,
		outputChan: make(chan *Item, copied.MaxPending),
		processing: make(map[string]*Item),
		stats:      Stats{},
		wake:       make(chan struct{}, 1),
		done:       make(chan struct{}),
	}
	if !copied.DisableProcessor {
		q.doneWg.Add(1)
		go q.run()
	}

	return q
}

// normalizePriority 把越界的 Priority 收敛到三档之一，避免数组越界。
func normalizePriority(p Priority) Priority {
	switch {
	case p >= PriorityHigh:
		return PriorityHigh
	case p <= PriorityLow:
		return PriorityLow
	default:
		return PriorityNormal
	}
}

func (q *queue) run() {
	defer q.doneWg.Done()
	for {
		if q.isClosed() {
			return
		}

		item, ok := q.popAndClaim()
		if !ok {
			select {
			case <-q.done:
				return
			case <-q.wake:
				continue
			}
		}

		select {
		case q.outputChan <- item:
		case <-q.done:
			q.mu.Lock()
			delete(q.processing, item.ID)
			q.mu.Unlock()
			return
		}
	}
}

// popAndClaim 按严格优先级从高到低取队首条目，并在同一把锁内登记到
// processing，保证并发 Enqueue 观察到的 Size/Pending 与 MaxSize/MaxPending
// 判断一致。
func (q *queue) popAndClaim() (*Item, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()

	if q.closed {
		return nil, false
	}
	for level := len(q.queues) - 1; level >= 0; level-- {
		entries := q.queues[level]
		if len(entries) == 0 {
			continue
		}
		item := entries[0]
		entries[0] = nil // 允许 GC 回收已出队的条目
		q.queues[level] = entries[1:]
		if len(q.queues[level]) == 0 {
			q.queues[level] = nil
		}
		q.size--
		q.processing[item.ID] = item
		return item, true
	}
	return nil, false
}

func (q *queue) isClosed() bool {
	q.mu.RLock()
	defer q.mu.RUnlock()
	return q.closed
}

func (q *queue) Enqueue(ctx context.Context, content string, priority Priority) (<-chan *Result, error) {
	q.mu.Lock()
	defer q.mu.Unlock()

	if q.closed {
		return nil, ErrClosed
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}

	if q.config.MaxSize > 0 && q.size >= q.config.MaxSize {
		return nil, ErrFull
	}

	if q.config.MaxPending > 0 && len(q.processing) >= q.config.MaxPending {
		return nil, ErrFull
	}

	item := &Item{
		ID:        generateID(),
		Content:   content,
		Priority:  normalizePriority(priority),
		CreatedAt: time.Now(),
		Ch:        make(chan *Result, 1),
	}

	q.stats.TotalEnqueued++

	level := int(item.Priority) - int(PriorityLow)
	q.queues[level] = append(q.queues[level], item)
	q.size++

	select {
	case q.wake <- struct{}{}:
	default:
	}

	return item.Ch, nil
}

func (q *queue) EnqueueBatch(ctx context.Context, contents []string, priority Priority) ([]<-chan *Result, error) {
	results := make([]<-chan *Result, 0, len(contents))

	for _, content := range contents {
		ch, err := q.Enqueue(ctx, content, priority)
		if err != nil {
			return results, err
		}
		results = append(results, ch)
	}

	return results, nil
}

func (q *queue) OutputChan() <-chan *Item {
	return q.outputChan
}

func (q *queue) Complete(item *Item, result *Result) {
	q.mu.Lock()
	defer q.mu.Unlock()

	waitTime := time.Since(item.CreatedAt)
	q.stats.TotalProcessed++

	q.waitTimesMu.Lock()
	q.totalWaitTime += waitTime.Nanoseconds()
	q.waitTimeCount++
	q.stats.AvgWaitTime = time.Duration(q.totalWaitTime / q.waitTimeCount)
	q.waitTimesMu.Unlock()

	delete(q.processing, item.ID)
	q.stats.Pending = len(q.processing)

	select {
	case item.Ch <- result:
	default:
	}
}

func (q *queue) Size() int {
	q.mu.RLock()
	defer q.mu.RUnlock()
	return q.size
}

func (q *queue) Pending() int {
	q.mu.RLock()
	defer q.mu.RUnlock()
	return len(q.processing)
}

func (q *queue) GetStats() Stats {
	q.mu.RLock()
	defer q.mu.RUnlock()
	stats := q.stats
	stats.Size = q.size
	stats.Pending = len(q.processing)
	return stats
}

// drainQueuedLocked 清空所有优先级档位的待消费条目（调用方必须持有 q.mu）。
func (q *queue) drainQueuedLocked(err error) {
	for level := range q.queues {
		for _, item := range q.queues[level] {
			select {
			case item.Ch <- &Result{Error: err}:
			default:
			}
		}
		q.queues[level] = nil
	}
	q.size = 0
}

// drainProcessingLocked 清空处理中条目（调用方必须持有 q.mu）。
func (q *queue) drainProcessingLocked(err error) {
	for _, item := range q.processing {
		select {
		case item.Ch <- &Result{Error: err}:
		default:
		}
	}
	q.processing = make(map[string]*Item)
}

func (q *queue) Clear() {
	q.mu.Lock()
	defer q.mu.Unlock()

	q.drainQueuedLocked(ErrCleared)
	q.drainProcessingLocked(ErrCleared)
	q.stats = Stats{}
}

func (q *queue) Close() {
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return
	}
	q.closed = true
	close(q.done)
	q.mu.Unlock()

	q.doneWg.Wait()
	close(q.outputChan)

	q.mu.Lock()
	q.drainQueuedLocked(ErrClosed)
	q.drainProcessingLocked(ErrClosed)
	q.mu.Unlock()
}

type Error string

func (e Error) Error() string {
	return string(e)
}

var (
	ErrClosed  = Error("queue closed")
	ErrFull    = Error("queue is full")
	ErrEmpty   = Error("queue is empty")
	ErrCleared = Error("queue was cleared")
)

var queueIDCounter uint64

func generateID() string {
	return fmt.Sprintf("%d-%d", time.Now().UnixNano(), atomic.AddUint64(&queueIDCounter, 1))
}
