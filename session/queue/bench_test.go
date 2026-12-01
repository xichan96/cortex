package queue

import (
	"context"
	"testing"
	"time"
)

// benchQueue returns a processor-disabled queue so Enqueue/Complete benchmark
// only the data structure, without a background run() consuming items.
func benchQueue() *queue {
	return New(&Config{
		MaxSize:          1 << 20,
		MaxPending:       1 << 20,
		DisableProcessor: true,
	}).(*queue)
}

// BenchmarkEnqueue measures single-item and batched enqueue at each priority.
// The queue is drained periodically so the benchmark does not accumulate
// millions of live items; the drain is excluded from the measured time.
func BenchmarkEnqueue(b *testing.B) {
	priorities := []struct {
		name string
		p    Priority
	}{
		{"High", PriorityHigh},
		{"Normal", PriorityNormal},
		{"Low", PriorityLow},
	}
	ctx := context.Background()

	for _, pr := range priorities {
		b.Run("single/"+pr.name, func(b *testing.B) {
			q := benchQueue()
			defer q.Close()
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if i > 0 && i%4096 == 0 {
					b.StopTimer()
					q.Clear()
					b.StartTimer()
				}
				if _, err := q.Enqueue(ctx, "payload", pr.p); err != nil {
					b.Fatalf("Enqueue: %v", err)
				}
			}
		})

		b.Run("batch16/"+pr.name, func(b *testing.B) {
			q := benchQueue()
			defer q.Close()
			payloads := make([]string, 16)
			for i := range payloads {
				payloads[i] = "payload"
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if i > 0 && i%256 == 0 {
					b.StopTimer()
					q.Clear()
					b.StartTimer()
				}
				if _, err := q.EnqueueBatch(ctx, payloads, pr.p); err != nil {
					b.Fatalf("EnqueueBatch: %v", err)
				}
			}
		})
	}
}

// benchRefill prepares a fixed ring of items and re-registers them as
// in-flight, outside the timed section. Resetting Ch keeps the Complete
// channel send non-blocking on every timed iteration.
func benchRefill(q *queue, items []*Item) {
	q.mu.Lock()
	for _, it := range items {
		it.Ch = make(chan *Result, 1)
		it.CreatedAt = time.Now()
		q.processing[it.ID] = it
	}
	q.mu.Unlock()
}

// benchmarkComplete measures Complete with batch completions per operation.
func benchmarkComplete(b *testing.B, batch int) {
	const chunk = 1024
	q := benchQueue()
	defer q.Close()

	items := make([]*Item, chunk)
	for i := range items {
		items[i] = &Item{ID: "bench-" + itoa(i), CreatedAt: time.Now(), Ch: make(chan *Result, 1)}
	}
	benchRefill(q, items)
	result := &Result{Output: "ok"}
	cursor := 0

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if cursor+batch > len(items) {
			b.StopTimer()
			benchRefill(q, items)
			b.StartTimer()
			cursor = 0
		}
		for j := 0; j < batch; j++ {
			q.Complete(items[cursor], result)
			cursor++
		}
	}
}

func BenchmarkComplete(b *testing.B) {
	b.Run("single", func(b *testing.B) { benchmarkComplete(b, 1) })
	b.Run("batch16", func(b *testing.B) { benchmarkComplete(b, 16) })
}

// itoa avoids pulling strconv/fmt into the benchmark's imports for a test-only
// ID generator.
func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var buf [20]byte
	pos := len(buf)
	for i > 0 {
		pos--
		buf[pos] = byte('0' + i%10)
		i /= 10
	}
	return string(buf[pos:])
}
