package csync

import (
	"sync"
	"testing"
)

// TestNewMapFromCopiesInput pins that NewMapFrom takes a snapshot instead of
// adopting the caller's map. Before the fix, mutating the source map after
// construction (or writing through the csync Map) was visible on the other
// side and could race with concurrent readers.
func TestNewMapFromCopiesInput(t *testing.T) {
	cases := []struct {
		name string
		src  map[string]int
	}{
		{"populated", map[string]int{"a": 1, "b": 2}},
		{"empty", map[string]int{}},
		{"nil", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srcLen := len(tc.src)
			wantValues := make(map[string]int, srcLen)
			for k, v := range tc.src {
				wantValues[k] = v
			}

			m := NewMapFrom(tc.src)

			// Mutating the source afterwards must not change the csync map.
			if tc.src != nil {
				tc.src["late"] = 99
			}
			if got, ok := m.Get("late"); ok {
				t.Fatalf("source mutation leaked into cloned map: got %d", got)
			}

			// Writing through the csync map must not touch the source.
			m.Set("from-map", 7)
			if _, ok := tc.src["from-map"]; ok {
				t.Fatal("csync Map writes leaked into the caller's map")
			}

			// Values present at construction are preserved.
			for k, want := range wantValues {
				got, ok := m.Get(k)
				if !ok || got != want {
					t.Fatalf("Get(%q) = (%d, %v), want (%d, true)", k, got, ok, want)
				}
			}

			// A nil/empty source still yields a usable map.
			if got, want := m.Len(), srcLen+1; got != want {
				t.Fatalf("Len() = %d, want %d", got, want)
			}
		})
	}
}

// TestNewMapFromConcurrentReads exercises the clone under -race: concurrent
// reads of the csync map while the caller still owns and mutates the source.
func TestNewMapFromConcurrentReads(t *testing.T) {
	src := map[int]int{1: 1, 2: 2, 3: 3}
	m := NewMapFrom(src)

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 1000; i++ {
			src[i%5] = i
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 1000; i++ {
			if _, ok := m.Get(i % 5); !ok && i%5 >= 1 && i%5 <= 3 {
				t.Errorf("missing key %d", i%5)
				return
			}
		}
	}()
	wg.Wait()
}
