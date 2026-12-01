package csync

import (
	"encoding/json"
	"fmt"
	"sync"
	"testing"
)

func TestMapBasicOperations(t *testing.T) {
	t.Parallel()

	m := NewMap[string, int]()
	if got := m.Len(); got != 0 {
		t.Fatalf("Len() = %d, want 0", got)
	}

	m.Set("a", 1)
	m.Set("b", 2)
	if got, ok := m.Get("a"); !ok || got != 1 {
		t.Fatalf("Get(a) = (%d, %v), want (1, true)", got, ok)
	}
	if _, ok := m.Get("missing"); ok {
		t.Fatal("Get(missing) reported ok")
	}
	if got := m.Len(); got != 2 {
		t.Fatalf("Len() = %d, want 2", got)
	}

	m.Del("a")
	if _, ok := m.Get("a"); ok {
		t.Fatal("Del(a) left the key behind")
	}
	if got := m.Len(); got != 1 {
		t.Fatalf("Len() after Del = %d, want 1", got)
	}
}

func TestMapTake(t *testing.T) {
	t.Parallel()

	m := NewMap[string, int]()
	m.Set("a", 1)

	got, ok := m.Take("a")
	if !ok || got != 1 {
		t.Fatalf("Take(a) = (%d, %v), want (1, true)", got, ok)
	}
	if _, ok := m.Get("a"); ok {
		t.Fatal("Take(a) did not delete the key")
	}
	if _, ok := m.Take("a"); ok {
		t.Fatal("Take(a) on a missing key reported ok")
	}
}

func TestMapGetOrSet(t *testing.T) {
	t.Parallel()

	m := NewMap[string, int]()
	calls := 0
	load := func() int {
		calls++
		return 7
	}

	if got := m.GetOrSet("k", load); got != 7 {
		t.Fatalf("GetOrSet first = %d, want 7", got)
	}
	if got := m.GetOrSet("k", load); got != 7 {
		t.Fatalf("GetOrSet second = %d, want 7", got)
	}
	if calls != 1 {
		t.Fatalf("load called %d times, want 1", calls)
	}
}

func TestMapCopyIsIndependent(t *testing.T) {
	t.Parallel()

	m := NewMap[string, int]()
	m.Set("a", 1)

	cp := m.Copy()
	cp["a"] = 99
	cp["b"] = 2

	if got, _ := m.Get("a"); got != 1 {
		t.Fatalf("mutating copy changed the source: a=%d", got)
	}
	if _, ok := m.Get("b"); ok {
		t.Fatal("mutating copy added a key to the source")
	}
}

func TestMapSeq2(t *testing.T) {
	t.Parallel()

	m := NewMap[string, int]()
	m.Set("a", 1)
	m.Set("b", 2)
	m.Set("c", 3)

	seen := make(map[string]int)
	for k, v := range m.Seq2() {
		seen[k] = v
	}
	if len(seen) != 3 || seen["a"] != 1 || seen["b"] != 2 || seen["c"] != 3 {
		t.Fatalf("Seq2 yielded %v", seen)
	}

	// Early break must stop iteration without deadlocking.
	count := 0
	for range m.Seq2() {
		count++
		break
	}
	if count != 1 {
		t.Fatalf("early break iterated %d times, want 1", count)
	}
}

func TestMapSeq(t *testing.T) {
	t.Parallel()

	m := NewMap[string, int]()
	m.Set("a", 1)
	m.Set("b", 2)

	sum := 0
	for v := range m.Seq() {
		sum += v
	}
	if sum != 3 {
		t.Fatalf("Seq sum = %d, want 3", sum)
	}

	count := 0
	for range m.Seq() {
		count++
		break
	}
	if count != 1 {
		t.Fatalf("early break iterated %d times, want 1", count)
	}
}

func TestMapJSON(t *testing.T) {
	t.Parallel()

	m := NewMap[string, int]()
	m.Set("a", 1)
	m.Set("b", 2)

	data, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}

	var decoded map[string]int
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("Unmarshal to plain map: %v", err)
	}
	if len(decoded) != 2 || decoded["a"] != 1 || decoded["b"] != 2 {
		t.Fatalf("round-tripped map = %v", decoded)
	}

	restored := NewMap[string, int]()
	restored.Set("old", 99)
	if err := json.Unmarshal([]byte(`{"x":10}`), restored); err != nil {
		t.Fatalf("UnmarshalJSON: %v", err)
	}
	if got, ok := restored.Get("x"); !ok || got != 10 {
		t.Fatalf("Get(x) = (%d, %v), want (10, true)", got, ok)
	}
	if _, ok := restored.Get("old"); ok {
		t.Fatal("UnmarshalJSON did not replace the previous contents")
	}

	// Valid JSON with a wrong value type reaches UnmarshalJSON, which resets the
	// map before decoding fails.
	if err := json.Unmarshal([]byte(`{"x":"not-an-int"}`), restored); err == nil {
		t.Fatal("UnmarshalJSON accepted a non-integer value")
	}
	if _, ok := restored.Get("old"); ok {
		t.Fatal("failed UnmarshalJSON left the previous contents behind")
	}

	alias, ok := restored.JSONSchemaAlias().(map[string]int)
	if !ok || len(alias) != 0 {
		t.Fatalf("JSONSchemaAlias() = %#v, want empty map[string]int", alias)
	}
}

func TestNewLazyMap(t *testing.T) {
	t.Parallel()

	m := NewLazyMap(func() map[string]int {
		return map[string]int{"a": 1}
	})
	if got, ok := m.Get("a"); !ok || got != 1 {
		t.Fatalf("lazy Get(a) = (%d, %v), want (1, true)", got, ok)
	}
	if got := m.Len(); got != 1 {
		t.Fatalf("lazy Len() = %d, want 1", got)
	}
}

func TestNewLazyMapConcurrentReaders(t *testing.T) {
	t.Parallel()

	m := NewLazyMap(func() map[int]int {
		out := make(map[int]int, 100)
		for i := 0; i < 100; i++ {
			out[i] = i
		}
		return out
	})

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				if got, ok := m.Get(j); !ok || got != j {
					t.Errorf("Get(%d) = (%d, %v)", j, got, ok)
					return
				}
			}
		}()
	}
	wg.Wait()
}

func TestLazySlice(t *testing.T) {
	t.Parallel()

	s := NewLazySlice(func() []int { return []int{1, 2, 3} })
	var got []int
	for v := range s.Seq() {
		got = append(got, v)
	}
	if len(got) != 3 || got[0] != 1 || got[1] != 2 || got[2] != 3 {
		t.Fatalf("Seq() = %v", got)
	}

	// Early break must not hang.
	count := 0
	for range s.Seq() {
		count++
		break
	}
	if count != 1 {
		t.Fatalf("early break iterated %d times, want 1", count)
	}
}

func TestSliceBasicOperations(t *testing.T) {
	t.Parallel()

	s := NewSlice[int]()
	if got := s.Len(); got != 0 {
		t.Fatalf("Len() = %d, want 0", got)
	}

	s.Append(1, 2)
	s.Append(3)
	if got := s.Len(); got != 3 {
		t.Fatalf("Len() = %d, want 3", got)
	}

	if got, ok := s.Get(1); !ok || got != 2 {
		t.Fatalf("Get(1) = (%d, %v), want (2, true)", got, ok)
	}
	for _, idx := range []int{-1, 3, 100} {
		if got, ok := s.Get(idx); ok || got != 0 {
			t.Fatalf("Get(%d) = (%d, %v), want (0, false)", idx, got, ok)
		}
	}
}

func TestNewSliceFromCopiesInput(t *testing.T) {
	t.Parallel()

	src := []int{1, 2, 3}
	s := NewSliceFrom(src)
	src[0] = 99

	if got, _ := s.Get(0); got != 1 {
		t.Fatalf("NewSliceFrom adopted the caller's slice: got %d", got)
	}

	s.Append(4)
	if len(src) != 3 {
		t.Fatalf("Append grew the caller's slice to %d", len(src))
	}
}

func TestSliceSetSliceCopiesInput(t *testing.T) {
	t.Parallel()

	s := NewSliceFrom([]int{1, 2, 3})
	replacement := []int{4, 5}
	s.SetSlice(replacement)

	replacement[0] = 99
	if got, _ := s.Get(0); got != 4 {
		t.Fatalf("SetSlice adopted the caller's slice: got %d", got)
	}
	if got := s.Len(); got != 2 {
		t.Fatalf("Len() = %d, want 2", got)
	}

	s.SetSlice(nil)
	if got := s.Len(); got != 0 {
		t.Fatalf("Len() after SetSlice(nil) = %d, want 0", got)
	}
	s.Append(1)
	if got, ok := s.Get(0); !ok || got != 1 {
		t.Fatalf("slice unusable after SetSlice(nil): (%d, %v)", got, ok)
	}
}

func TestSliceCopyIsIndependent(t *testing.T) {
	t.Parallel()

	s := NewSliceFrom([]int{1, 2})
	cp := s.Copy()
	cp[0] = 99
	cp = append(cp, 3)
	if len(cp) != 3 {
		t.Fatalf("copy length = %d, want 3", len(cp))
	}

	if got, _ := s.Get(0); got != 1 {
		t.Fatalf("mutating copy changed the source: got %d", got)
	}
	if got := s.Len(); got != 2 {
		t.Fatalf("mutating copy changed source length: %d", got)
	}
}

func TestSliceSeqAndSeq2(t *testing.T) {
	t.Parallel()

	s := NewSliceFrom([]string{"a", "b", "c"})

	var values []string
	for v := range s.Seq() {
		values = append(values, v)
	}
	if fmt.Sprint(values) != "[a b c]" {
		t.Fatalf("Seq() = %v", values)
	}

	indexes := make(map[int]string)
	for i, v := range s.Seq2() {
		indexes[i] = v
	}
	if len(indexes) != 3 || indexes[0] != "a" || indexes[1] != "b" || indexes[2] != "c" {
		t.Fatalf("Seq2() = %v", indexes)
	}

	count := 0
	for range s.Seq2() {
		count++
		break
	}
	if count != 1 {
		t.Fatalf("Seq2 early break iterated %d times, want 1", count)
	}
}

func TestValue(t *testing.T) {
	t.Parallel()

	v := NewValue(1)
	if got := v.Get(); got != 1 {
		t.Fatalf("Get() = %d, want 1", got)
	}
	v.Set(2)
	if got := v.Get(); got != 2 {
		t.Fatalf("Get() after Set = %d, want 2", got)
	}

	sv := NewValue("text")
	sv.Set("other")
	if got := sv.Get(); got != "other" {
		t.Fatalf("string Value = %q", got)
	}
}

func TestNewValueRejectsUnsupportedKinds(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		new  func()
	}{
		{"pointer", func() { NewValue(&struct{}{}) }},
		{"slice", func() { NewValue([]int{1}) }},
		{"map", func() { NewValue(map[string]int{"a": 1}) }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatalf("NewValue(%s) did not panic", tc.name)
				}
			}()
			tc.new()
		})
	}

	// Nil values are allowed (zero interface, not a pointer/slice/map).
	if got := NewValue[int](0).Get(); got != 0 {
		t.Fatalf("NewValue(0) = %d", got)
	}
}

func TestVersionedMap(t *testing.T) {
	t.Parallel()

	m := NewVersionedMap[string, int]()
	if got := m.Version(); got != 0 {
		t.Fatalf("initial Version() = %d, want 0", got)
	}

	m.Set("a", 1)
	if got := m.Version(); got != 1 {
		t.Fatalf("Version after Set = %d, want 1", got)
	}
	if got, ok := m.Get("a"); !ok || got != 1 {
		t.Fatalf("Get(a) = (%d, %v)", got, ok)
	}
	if got := m.Version(); got != 1 {
		t.Fatalf("Get changed the version: %d", got)
	}

	m.Del("a")
	if got := m.Version(); got != 2 {
		t.Fatalf("Version after Del = %d, want 2", got)
	}
	m.Del("missing")
	if got := m.Version(); got != 3 {
		t.Fatalf("Version after Del(missing) = %d, want 3", got)
	}

	m.Set("b", 2)
	m.Set("c", 3)
	if got := m.Len(); got != 2 {
		t.Fatalf("Len() = %d, want 2", got)
	}

	cp := m.Copy()
	cp["d"] = 4
	if _, ok := m.Get("d"); ok {
		t.Fatal("Copy exposed the inner map")
	}

	seen := make(map[string]int)
	for k, v := range m.Seq2() {
		seen[k] = v
	}
	if len(seen) != 2 || seen["b"] != 2 || seen["c"] != 3 {
		t.Fatalf("Seq2() = %v", seen)
	}
}

func TestConcurrentAccess(t *testing.T) {
	t.Parallel()

	const goroutines = 8
	const iterations = 200

	m := NewMap[int, int]()
	vm := NewVersionedMap[int, int]()
	s := NewSlice[int]()
	v := NewValue(0)

	var wg sync.WaitGroup
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				key := g*iterations + i
				m.Set(key, i)
				_, _ = m.Get(key)
				if i%3 == 0 {
					m.Del(key)
				}
				vm.Set(key, i)
				_, _ = vm.Get(key)
				s.Append(i)
				_ = s.Len()
				v.Set(v.Get() + 1)
			}
		}(g)
	}
	wg.Wait()

	if got := vm.Len(); got != goroutines*iterations {
		t.Fatalf("VersionedMap Len() = %d, want %d", got, goroutines*iterations)
	}
	if got := vm.Version(); got != uint64(goroutines*iterations) {
		t.Fatalf("VersionedMap version = %d, want %d", got, goroutines*iterations)
	}
	if got := s.Len(); got != goroutines*iterations {
		t.Fatalf("Slice Len() = %d, want %d", got, goroutines*iterations)
	}
	// Value only guarantees race-free access, not atomic read-modify-write, so
	// the final counter may be lower than the number of increments.
	if got := v.Get(); got <= 0 {
		t.Fatalf("Value = %d, want > 0", got)
	}
	// Every goroutine deletes its own subset; count must equal the remainder.
	wantLen := 0
	for g := 0; g < goroutines; g++ {
		for i := 0; i < iterations; i++ {
			if i%3 != 0 {
				wantLen++
			}
		}
	}
	if got := m.Len(); got != wantLen {
		t.Fatalf("Map Len() = %d, want %d", got, wantLen)
	}
}
