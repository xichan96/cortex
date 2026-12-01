package queue

import (
	"context"
	"fmt"
)

// ExampleNew_priorityOrder shows the three-tier scheduler: regardless of
// insertion order, popAndClaim always takes the highest-priority non-empty
// tier, FIFO within a tier. The background processor is disabled so the
// example can drive the scheduler directly and stay deterministic.
func ExampleNew_priorityOrder() {
	q := New(&Config{MaxSize: 10, MaxPending: 4, DisableProcessor: true}).(*queue)
	defer q.Close()

	for _, item := range []struct {
		content  string
		priority Priority
	}{
		{"low", PriorityLow},
		{"normal", PriorityNormal},
		{"high", PriorityHigh},
	} {
		if _, err := q.Enqueue(context.Background(), item.content, item.priority); err != nil {
			fmt.Println("error:", err)
			return
		}
	}

	for i := 0; i < 3; i++ {
		item, ok := q.popAndClaim()
		if !ok {
			fmt.Println("queue empty")
			return
		}
		fmt.Println(item.Content)
	}
	// Output:
	// high
	// normal
	// low
}
