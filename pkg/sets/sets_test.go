package sets

import (
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func TestNewSetDeduplicates(t *testing.T) {
	t.Parallel()

	s := NewSet(3, 1, 3, 2, 2)
	if s.Len() != 3 {
		t.Fatalf("Len = %d, want 3", s.Len())
	}
	for _, v := range []int{1, 2, 3} {
		if !s.Has(v) {
			t.Fatalf("Has(%d) = false, want true", v)
		}
	}
	if s.Has(4) {
		t.Fatal("Has(4) = true, want false")
	}
}

func TestNewSetBySlice(t *testing.T) {
	t.Parallel()

	type item struct {
		ID   string
		Name string
	}
	items := []item{{"a", "A"}, {"b", "B"}, {"a", "A2"}}
	s := NewSetBySlice(items, func(i item) string { return i.ID })
	want := NewSet("a", "b")
	if !reflect.DeepEqual(s, want) {
		t.Fatalf("set = %v, want %v", s, want)
	}

	empty := NewSetBySlice([]item(nil), func(i item) string { return i.ID })
	if empty == nil || !empty.IsEmpty() {
		t.Fatalf("empty set = %v, want non-nil empty set", empty)
	}
}

func TestAddRemoveHasContains(t *testing.T) {
	t.Parallel()

	s := Set[string]{}
	if !s.IsEmpty() {
		t.Fatal("new set should be empty")
	}
	s.Add("a", "b")
	if !s.Contains("a") || !s.Contains("b") || s.Contains("c") {
		t.Fatalf("unexpected membership after Add: %v", s)
	}
	s.Add("a") // no-op
	if s.Len() != 2 {
		t.Fatalf("Len = %d, want 2 after duplicate Add", s.Len())
	}
	s.Remove("a", "missing") // missing is a no-op
	if s.Has("a") {
		t.Fatal("a should have been removed")
	}
	if s.Len() != 1 || !s.Has("b") {
		t.Fatalf("set = %v, want {b}", s)
	}
}

func TestCloneIsIndependent(t *testing.T) {
	t.Parallel()

	original := NewSet(1, 2)
	clone := original.Clone()
	if !reflect.DeepEqual(original, clone) {
		t.Fatalf("clone = %v, want %v", clone, original)
	}
	clone.Add(3)
	clone.Remove(1)
	if original.Has(3) || !original.Has(1) {
		t.Fatalf("mutating the clone changed the original: %v", original)
	}
}

func TestCloneOfNilSet(t *testing.T) {
	t.Parallel()

	var nilSet Set[int]
	clone := nilSet.Clone()
	if clone == nil || !clone.IsEmpty() {
		t.Fatalf("clone = %v, want non-nil empty set", clone)
	}

	var nilStrings Set[string]
	if got := nilStrings.Slice(); len(got) != 0 {
		t.Fatalf("Slice of nil set = %v, want empty", got)
	}
	if !nilStrings.IsEmpty() || nilStrings.Len() != 0 {
		t.Fatal("nil set should report empty")
	}
}

func TestSetOperations(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		a, b      Set[int]
		wantUnion Set[int]
		wantInter Set[int]
		wantDiff  Set[int]
		wantCompl Set[int]
	}{
		{
			name:      "overlapping",
			a:         NewSet(1, 2, 3),
			b:         NewSet(3, 4),
			wantUnion: NewSet(1, 2, 3, 4),
			wantInter: NewSet(3),
			wantDiff:  NewSet(1, 2),
			wantCompl: NewSet(4),
		},
		{
			name:      "disjoint",
			a:         NewSet(1),
			b:         NewSet(2),
			wantUnion: NewSet(1, 2),
			wantInter: NewSet[int](),
			wantDiff:  NewSet(1),
			wantCompl: NewSet(2),
		},
		{
			name:      "equal",
			a:         NewSet(1, 2),
			b:         NewSet(1, 2),
			wantUnion: NewSet(1, 2),
			wantInter: NewSet(1, 2),
			wantDiff:  NewSet[int](),
			wantCompl: NewSet[int](),
		},
		{
			name:      "empty left",
			a:         NewSet[int](),
			b:         NewSet(1, 2),
			wantUnion: NewSet(1, 2),
			wantInter: NewSet[int](),
			wantDiff:  NewSet[int](),
			wantCompl: NewSet(1, 2),
		},
		{
			name:      "empty right",
			a:         NewSet(1, 2),
			b:         NewSet[int](),
			wantUnion: NewSet(1, 2),
			wantInter: NewSet[int](),
			wantDiff:  NewSet(1, 2),
			wantCompl: NewSet[int](),
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			aBefore := tt.a.Clone()
			bBefore := tt.b.Clone()

			if got := tt.a.Union(tt.b); !reflect.DeepEqual(got, tt.wantUnion) {
				t.Errorf("Union = %v, want %v", got, tt.wantUnion)
			}
			if got := tt.a.Intersection(tt.b); !reflect.DeepEqual(got, tt.wantInter) {
				t.Errorf("Intersection = %v, want %v", got, tt.wantInter)
			}
			if got := tt.a.Difference(tt.b); !reflect.DeepEqual(got, tt.wantDiff) {
				t.Errorf("Difference = %v, want %v", got, tt.wantDiff)
			}
			if got := tt.a.Complement(tt.b); !reflect.DeepEqual(got, tt.wantCompl) {
				t.Errorf("Complement = %v, want %v", got, tt.wantCompl)
			}

			// The operations must not mutate their inputs.
			if !reflect.DeepEqual(tt.a, aBefore) || !reflect.DeepEqual(tt.b, bBefore) {
				t.Errorf("operands mutated: a=%v (was %v), b=%v (was %v)", tt.a, aBefore, tt.b, bBefore)
			}
		})
	}
}

func TestUnionDoesNotMutateReceiver(t *testing.T) {
	t.Parallel()

	a := NewSet(1)
	got := a.Union(NewSet(2))
	got.Add(3)
	if a.Has(2) || a.Has(3) || a.Len() != 1 {
		t.Fatalf("receiver mutated by Union result: %v", a)
	}
}

func TestString(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		set  Set[string]
		want string
	}{
		{name: "empty", set: NewSet[string](), want: "()"},
		{name: "single", set: NewSet("a"), want: "(a)"},
		{name: "nil", set: nil, want: "()"},
	}
	for _, tt := range tests {
		if got := tt.set.String(); got != tt.want {
			t.Errorf("%s: String() = %q, want %q", tt.name, got, tt.want)
		}
	}

	multi := NewSet("a", "b", "c").String()
	if !strings.HasPrefix(multi, "(") || !strings.HasSuffix(multi, ")") {
		t.Fatalf("String() = %q, want parenthesised", multi)
	}
	parts := strings.Split(strings.Trim(multi, "()"), ",")
	sort.Strings(parts)
	if strings.Join(parts, ",") != "a,b,c" {
		t.Fatalf("String() = %q, want the three elements", multi)
	}
}

func TestMarshalJSON(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		set  Set[int]
		want []int
	}{
		{name: "empty", set: NewSet[int](), want: []int{}},
		{name: "nil", set: nil, want: []int{}},
		{name: "values", set: NewSet(3, 1, 2), want: []int{1, 2, 3}},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			raw, err := json.Marshal(tt.set)
			if err != nil {
				t.Fatalf("Marshal: %v", err)
			}
			var got []int
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatalf("Unmarshal raw %s: %v", raw, err)
			}
			sort.Ints(got)
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("marshalled %s, want elements %v", raw, tt.want)
			}
		})
	}
}

func TestUnmarshalJSON(t *testing.T) {
	t.Parallel()

	var s Set[string]
	if err := json.Unmarshal([]byte(`["b","a","b"]`), &s); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if !reflect.DeepEqual(s, NewSet("a", "b")) {
		t.Fatalf("set = %v, want {a b}", s)
	}

	// Existing contents are replaced, not merged.
	existing := NewSet("old")
	if err := json.Unmarshal([]byte(`["new"]`), &existing); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if existing.Has("old") || !existing.Has("new") || existing.Len() != 1 {
		t.Fatalf("set = %v, want {new}", existing)
	}
}

func TestUnmarshalJSONNullYieldsEmptySet(t *testing.T) {
	t.Parallel()

	s := NewSet(1, 2)
	if err := json.Unmarshal([]byte(`null`), &s); err != nil {
		t.Fatalf("Unmarshal(null): %v", err)
	}
	if s == nil || !s.IsEmpty() {
		t.Fatalf("set = %v, want non-nil empty set", s)
	}
}

func TestUnmarshalJSONInvalid(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		raw  string
	}{
		{name: "not an array", raw: `{"a":1}`},
		{name: "wrong element type", raw: `[1,"x"]`},
		{name: "malformed", raw: `[1,`},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			s := NewSet(42)
			if err := json.Unmarshal([]byte(tt.raw), &s); err == nil {
				t.Fatalf("Unmarshal(%s) = nil, want error", tt.raw)
			}
			// A failed decode leaves the receiver untouched.
			if !reflect.DeepEqual(s, NewSet(42)) {
				t.Fatalf("failed decode mutated set: %v", s)
			}
		})
	}
}

func TestJSONRoundTrip(t *testing.T) {
	t.Parallel()

	original := NewSet("alpha", "beta", "gamma")
	raw, err := json.Marshal(original)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var decoded Set[string]
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if !reflect.DeepEqual(decoded, original) {
		t.Fatalf("round trip = %v, want %v", decoded, original)
	}
}
