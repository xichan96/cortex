package csync

import "testing"

// TestMapResetCopiesInput pins that Reset takes a snapshot instead of adopting
// the caller's map. Without the copy, a caller mutating its map would write
// into the csync Map without holding its lock.
func TestMapResetCopiesInput(t *testing.T) {
	t.Parallel()

	m := NewMap[string, int]()
	src := map[string]int{"a": 1, "b": 2}
	m.Reset(src)

	src["a"] = 99
	src["c"] = 3

	if got, _ := m.Get("a"); got != 1 {
		t.Fatalf("Reset must copy the source map; got a=%d, want 1", got)
	}
	if _, ok := m.Get("c"); ok {
		t.Fatal("Reset must not observe keys added to the source map afterwards")
	}
	if got := m.Len(); got != 2 {
		t.Fatalf("Len = %d, want 2", got)
	}

	// Mutating the csync Map must not write back to the caller's map.
	m.Set("d", 4)
	if _, ok := src["d"]; ok {
		t.Fatal("Set leaked into the caller's source map")
	}
}

// TestMapResetNilReplacesWithEmptyMap keeps Set usable after Reset(nil).
func TestMapResetNilReplacesWithEmptyMap(t *testing.T) {
	t.Parallel()

	m := NewMap[string, int]()
	m.Set("a", 1)
	m.Reset(nil)

	if got := m.Len(); got != 0 {
		t.Fatalf("Len after Reset(nil) = %d, want 0", got)
	}
	m.Set("b", 2)
	if got, ok := m.Get("b"); !ok || got != 2 {
		t.Fatalf("Get(b) = %d, %v; want 2, true", got, ok)
	}
}
