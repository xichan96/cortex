package queue

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"
)

func newTestQueue(t *testing.T, cfg *Config) *queue {
	t.Helper()
	iface := New(cfg)
	q, ok := iface.(*queue)
	if !ok {
		t.Fatalf("New returned %T, want *queue", iface)
	}
	return q
}

// startProcessor 在 DisableProcessor 队列上手动启动 run()，用于先批量入队、
// 再确定性地验证出队顺序。
func startProcessor(q *queue) {
	q.doneWg.Add(1)
	go q.run()
}

func mustEnqueue(t *testing.T, q Interface, content string, priority Priority) <-chan *Result {
	t.Helper()
	ch, err := q.Enqueue(context.Background(), content, priority)
	if err != nil {
		t.Fatalf("Enqueue(%q, %d) failed: %v", content, priority, err)
	}
	return ch
}

func mustRecvItem(t *testing.T, ch <-chan *Item) *Item {
	t.Helper()
	select {
	case item, ok := <-ch:
		if !ok {
			t.Fatal("output channel closed while waiting for item")
		}
		return item
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for queue item")
		return nil
	}
}

func mustRecvResult(t *testing.T, ch <-chan *Result) *Result {
	t.Helper()
	select {
	case res, ok := <-ch:
		if !ok {
			t.Fatal("result channel closed unexpectedly")
		}
		return res
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for result")
		return nil
	}
}

func TestQueuePriorityOrder(t *testing.T) {
	type enqueue struct {
		content  string
		priority Priority
	}

	tests := []struct {
		name   string
		inputs []enqueue
		want   []string
	}{
		{
			name: "high before normal before low",
			inputs: []enqueue{
				{"low-1", PriorityLow},
				{"normal-1", PriorityNormal},
				{"high-1", PriorityHigh},
				{"low-2", PriorityLow},
				{"normal-2", PriorityNormal},
				{"high-2", PriorityHigh},
			},
			want: []string{"high-1", "high-2", "normal-1", "normal-2", "low-1", "low-2"},
		},
		{
			name: "same priority keeps FIFO",
			inputs: []enqueue{
				{"n1", PriorityNormal},
				{"n2", PriorityNormal},
				{"n3", PriorityNormal},
			},
			want: []string{"n1", "n2", "n3"},
		},
		{
			name: "out of range priorities are clamped",
			inputs: []enqueue{
				{"low", PriorityLow},
				{"too-low", Priority(-5)},
				{"too-high", Priority(99)},
			},
			want: []string{"too-high", "low", "too-low"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			q := newTestQueue(t, &Config{MaxSize: 100, MaxPending: 20, DisableProcessor: true})
			defer q.Close()

			for _, in := range tc.inputs {
				mustEnqueue(t, q, in.content, in.priority)
			}
			if got := q.Size(); got != len(tc.inputs) {
				t.Fatalf("Size() = %d, want %d", got, len(tc.inputs))
			}
			if got := q.GetStats().TotalEnqueued; got != int64(len(tc.inputs)) {
				t.Fatalf("TotalEnqueued = %d, want %d", got, len(tc.inputs))
			}

			startProcessor(q)

			got := make([]string, 0, len(tc.inputs))
			for range tc.inputs {
				item := mustRecvItem(t, q.OutputChan())
				got = append(got, item.Content)
				q.Complete(item, &Result{Output: item.Content})
			}

			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("dequeue order = %v, want %v", got, tc.want)
			}
			if got := q.Pending(); got != 0 {
				t.Errorf("Pending() = %d, want 0 after completing all items", got)
			}
			if got := q.Size(); got != 0 {
				t.Errorf("Size() = %d, want 0 after draining all items", got)
			}
		})
	}
}

func TestQueueEnqueueBatchPreservesOrder(t *testing.T) {
	q := newTestQueue(t, &Config{MaxSize: 100, MaxPending: 10, DisableProcessor: true})
	defer q.Close()

	contents := []string{"a", "b", "c"}
	chans, err := q.EnqueueBatch(context.Background(), contents, PriorityNormal)
	if err != nil {
		t.Fatalf("EnqueueBatch failed: %v", err)
	}
	if len(chans) != len(contents) {
		t.Fatalf("EnqueueBatch returned %d channels, want %d", len(chans), len(contents))
	}
	if got := q.Size(); got != len(contents) {
		t.Fatalf("Size() = %d, want %d", got, len(contents))
	}

	startProcessor(q)

	for i, want := range contents {
		item := mustRecvItem(t, q.OutputChan())
		if item.Content != want {
			t.Errorf("item %d content = %q, want %q", i, item.Content, want)
		}
		q.Complete(item, &Result{Output: want})
	}

	for i, ch := range chans {
		res := mustRecvResult(t, ch)
		if res.Error != nil {
			t.Errorf("channel %d got error %v, want nil", i, res.Error)
		}
		if res.Output != contents[i] {
			t.Errorf("channel %d output = %q, want %q", i, res.Output, contents[i])
		}
	}
}

func TestQueueMaxSizeFull(t *testing.T) {
	tests := []struct {
		name   string
		inputs []Priority
	}{
		{name: "same tier", inputs: []Priority{PriorityNormal, PriorityNormal}},
		{name: "mixed tiers", inputs: []Priority{PriorityLow, PriorityHigh}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			q := newTestQueue(t, &Config{MaxSize: 2, MaxPending: 10, DisableProcessor: true})
			defer q.Close()

			for i, priority := range tc.inputs {
				mustEnqueue(t, q, fmt.Sprintf("msg-%d", i), priority)
			}

			_, err := q.Enqueue(context.Background(), "overflow", PriorityHigh)
			if !errors.Is(err, ErrFull) {
				t.Fatalf("Enqueue beyond MaxSize error = %v, want ErrFull", err)
			}
			if got := q.Size(); got != len(tc.inputs) {
				t.Errorf("Size() = %d, want %d", got, len(tc.inputs))
			}
		})
	}
}

func TestQueueMaxPendingFull(t *testing.T) {
	q := newTestQueue(t, &Config{MaxSize: 100, MaxPending: 1})
	defer q.Close()

	first := mustEnqueue(t, q, "first", PriorityNormal)

	// run() 取走 first 并登记为 processing 后才投递到 OutputChan。
	item := mustRecvItem(t, q.OutputChan())
	if got := q.Pending(); got != 1 {
		t.Fatalf("Pending() = %d, want 1", got)
	}

	if _, err := q.Enqueue(context.Background(), "second", PriorityHigh); !errors.Is(err, ErrFull) {
		t.Fatalf("Enqueue while MaxPending full error = %v, want ErrFull", err)
	}

	q.Complete(item, &Result{Output: "first"})
	if got := q.Pending(); got != 0 {
		t.Fatalf("Pending() = %d, want 0 after Complete", got)
	}
	mustRecvResult(t, first)

	second := mustEnqueue(t, q, "second", PriorityHigh)
	next := mustRecvItem(t, q.OutputChan())
	q.Complete(next, &Result{Output: "second"})
	mustRecvResult(t, second)
}

func TestQueueEnqueueAfterClose(t *testing.T) {
	tests := []struct {
		name             string
		disableProcessor bool
	}{
		{name: "processor enabled", disableProcessor: false},
		{name: "processor disabled", disableProcessor: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			q := newTestQueue(t, &Config{
				MaxSize:          10,
				MaxPending:       5,
				DisableProcessor: tc.disableProcessor,
			})

			queued := mustEnqueue(t, q, "queued", PriorityHigh)
			q.Close()

			if _, err := q.Enqueue(context.Background(), "late", PriorityNormal); !errors.Is(err, ErrClosed) {
				t.Fatalf("Enqueue after Close error = %v, want ErrClosed", err)
			}

			// Close 必须给所有未完成条目（排队中或处理中）回 ErrClosed。
			res := mustRecvResult(t, queued)
			if !errors.Is(res.Error, ErrClosed) {
				t.Errorf("queued result error = %v, want ErrClosed", res.Error)
			}
			if got := q.Size(); got != 0 {
				t.Errorf("Size() = %d after Close, want 0", got)
			}
			if got := q.Pending(); got != 0 {
				t.Errorf("Pending() = %d after Close, want 0", got)
			}
		})
	}
}

func TestQueueEnqueueContextCanceled(t *testing.T) {
	canceled := func() context.Context {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		return ctx
	}

	tests := []struct {
		name     string
		ctx      func() context.Context
		wantErr  error
		wantSize int
	}{
		{name: "canceled context rejects enqueue", ctx: canceled, wantErr: context.Canceled, wantSize: 0},
		{name: "active context enqueues", ctx: context.Background, wantErr: nil, wantSize: 1},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			q := newTestQueue(t, &Config{MaxSize: 10, MaxPending: 10, DisableProcessor: true})
			defer q.Close()

			if _, err := q.Enqueue(tc.ctx(), "msg", PriorityNormal); !errors.Is(err, tc.wantErr) {
				t.Fatalf("Enqueue error = %v, want %v", err, tc.wantErr)
			}
			if got := q.Size(); got != tc.wantSize {
				t.Errorf("Size() = %d, want %d", got, tc.wantSize)
			}
		})
	}
}

func TestQueueClearDrainsAllPriorities(t *testing.T) {
	q := newTestQueue(t, &Config{MaxSize: 10, MaxPending: 10, DisableProcessor: true})
	defer q.Close()

	chans := []<-chan *Result{
		mustEnqueue(t, q, "high", PriorityHigh),
		mustEnqueue(t, q, "normal", PriorityNormal),
		mustEnqueue(t, q, "low", PriorityLow),
	}

	q.Clear()

	if got := q.Size(); got != 0 {
		t.Errorf("Size() = %d after Clear, want 0", got)
	}
	if got := q.GetStats().TotalEnqueued; got != 0 {
		t.Errorf("TotalEnqueued = %d after Clear, want 0", got)
	}
	for i, ch := range chans {
		res := mustRecvResult(t, ch)
		if !errors.Is(res.Error, ErrCleared) {
			t.Errorf("channel %d error = %v, want ErrCleared", i, res.Error)
		}
	}
}

func TestQueueNewDoesNotMutateConfig(t *testing.T) {
	cfg := &Config{}
	before := *cfg

	q := newTestQueue(t, cfg)
	defer q.Close()

	if *cfg != before {
		t.Errorf("New mutated caller config: got %+v, want %+v", *cfg, before)
	}
	if q.config.MaxSize != 1000 {
		t.Errorf("internal MaxSize = %d, want default 1000", q.config.MaxSize)
	}
	if q.config.MaxPending != 10 {
		t.Errorf("internal MaxPending = %d, want default 10", q.config.MaxPending)
	}
	if q.config.Timeout != 5*time.Minute {
		t.Errorf("internal Timeout = %v, want default 5m", q.config.Timeout)
	}
}

func TestQueueConcurrentEnqueueComplete(t *testing.T) {
	const (
		producers   = 8
		perProducer = 50
		total       = producers * perProducer
	)

	q := newTestQueue(t, &Config{MaxSize: total * 2, MaxPending: total * 2})

	consumeErr := make(chan error, 1)
	go func() {
		for i := 0; i < total; i++ {
			select {
			case item, ok := <-q.OutputChan():
				if !ok {
					consumeErr <- errors.New("output channel closed before all items were consumed")
					return
				}
				q.Complete(item, &Result{Output: item.Content})
			case <-time.After(10 * time.Second):
				consumeErr <- fmt.Errorf("consumer timed out after %d items", i)
				return
			}
		}
		consumeErr <- nil
	}()

	var wg sync.WaitGroup
	producerErrs := make(chan error, total)
	for p := 0; p < producers; p++ {
		wg.Add(1)
		go func(producer int) {
			defer wg.Done()
			for i := 0; i < perProducer; i++ {
				content := fmt.Sprintf("p%d-%d", producer, i)
				ch, err := q.Enqueue(context.Background(), content, Priority(i%priorityLevels))
				if err != nil {
					producerErrs <- fmt.Errorf("enqueue %q: %w", content, err)
					return
				}
				select {
				case res, ok := <-ch:
					if !ok || res == nil {
						producerErrs <- fmt.Errorf("%q: result channel closed", content)
						return
					}
					if res.Error != nil {
						producerErrs <- fmt.Errorf("%q: result error: %w", content, res.Error)
						return
					}
				case <-time.After(10 * time.Second):
					producerErrs <- fmt.Errorf("%q: timed out waiting for result", content)
					return
				}
			}
		}(p)
	}

	wg.Wait()
	close(producerErrs)
	for err := range producerErrs {
		t.Error(err)
	}

	if err := <-consumeErr; err != nil {
		t.Fatal(err)
	}

	stats := q.GetStats()
	if stats.TotalEnqueued != total {
		t.Errorf("TotalEnqueued = %d, want %d", stats.TotalEnqueued, total)
	}
	if stats.TotalProcessed != total {
		t.Errorf("TotalProcessed = %d, want %d", stats.TotalProcessed, total)
	}
	if got := q.Size(); got != 0 {
		t.Errorf("Size() = %d, want 0", got)
	}
	if got := q.Pending(); got != 0 {
		t.Errorf("Pending() = %d, want 0", got)
	}

	q.Close()
}
