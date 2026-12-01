package eventbus

import (
	"fmt"
	"testing"
)

// BenchmarkEmitSync measures a synchronous Emit to N registered handlers.
func BenchmarkEmitSync(b *testing.B) {
	for _, handlers := range []int{1, 10} {
		b.Run(fmt.Sprintf("handlers=%d", handlers), func(b *testing.B) {
			bus := New()
			for i := 0; i < handlers; i++ {
				_ = bus.Slot("bench", func(string) {})
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				bus.Emit("bench", "payload")
			}
		})
	}
}

// BenchmarkEmitAsync measures an asynchronous Emit (one goroutine per handler)
// including WaitAsync, so every scheduled handler completes inside the
// measured operation.
func BenchmarkEmitAsync(b *testing.B) {
	for _, handlers := range []int{1, 10} {
		b.Run(fmt.Sprintf("handlers=%d", handlers), func(b *testing.B) {
			bus := New()
			for i := 0; i < handlers; i++ {
				if err := bus.SlotAsync("bench", func(string) {}, false); err != nil {
					b.Fatalf("SlotAsync: %v", err)
				}
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				bus.Emit("bench", "payload")
				bus.WaitAsync()
			}
		})
	}
}
