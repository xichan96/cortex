package stores

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
)

func TestPreferenceStoreValidation(t *testing.T) {
	t.Parallel()

	store := NewInMemoryPreferenceStore()
	ctx := context.Background()

	if err := store.Set(ctx, Preference{Key: "k", Value: "v"}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("missing user err = %v, want ErrInvalidInput", err)
	}
	if err := store.Set(ctx, Preference{UserID: "u", Value: "v"}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("missing key err = %v, want ErrInvalidInput", err)
	}
}

func TestPreferenceStoreSetAndGet(t *testing.T) {
	t.Parallel()

	store := NewInMemoryPreferenceStore()
	ctx := context.Background()

	if err := store.Set(ctx, Preference{UserID: "u", Key: "theme", Value: "dark"}); err != nil {
		t.Fatalf("Set: %v", err)
	}

	pref, err := store.Get(ctx, "u", "", "theme")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if pref == nil {
		t.Fatal("Get returned nil")
	}
	if pref.Category != "default" {
		t.Errorf("Category = %q, want default", pref.Category)
	}
	if pref.ID == "" {
		t.Error("ID should be generated")
	}
	if pref.CreatedAt.IsZero() || pref.UpdatedAt.IsZero() {
		t.Error("timestamps should be populated")
	}
	if pref.Value != "dark" {
		t.Errorf("Value = %q", pref.Value)
	}

	// Explicit category is respected.
	if err := store.Set(ctx, Preference{UserID: "u", Category: "ui", Key: "scale", Value: "1.2"}); err != nil {
		t.Fatal(err)
	}
	pref, _ = store.Get(ctx, "u", "ui", "scale")
	if pref == nil || pref.Category != "ui" || pref.Value != "1.2" {
		t.Fatalf("Get with category = %+v", pref)
	}

	// Missing user/key return nil, nil.
	if pref, err := store.Get(ctx, "missing", "", "theme"); err != nil || pref != nil {
		t.Fatalf("Get missing user = (%v, %v), want (nil, nil)", pref, err)
	}
	if pref, err := store.Get(ctx, "u", "", "missing"); err != nil || pref != nil {
		t.Fatalf("Get missing key = (%v, %v), want (nil, nil)", pref, err)
	}
}

func TestPreferenceStoreGetReturnsCopy(t *testing.T) {
	t.Parallel()

	store := NewInMemoryPreferenceStore()
	ctx := context.Background()
	_ = store.Set(ctx, Preference{UserID: "u", Key: "k", Value: "v"})

	pref, _ := store.Get(ctx, "u", "", "k")
	pref.Value = "mutated"

	again, _ := store.Get(ctx, "u", "", "k")
	if again.Value != "v" {
		t.Fatalf("Get exposed the stored pointer: %q", again.Value)
	}
}

func TestPreferenceStoreOverwriteKeepsCreatedAt(t *testing.T) {
	t.Parallel()

	store := NewInMemoryPreferenceStore()
	ctx := context.Background()
	if err := store.Set(ctx, Preference{UserID: "u", Key: "k", Value: "one"}); err != nil {
		t.Fatal(err)
	}
	first, _ := store.Get(ctx, "u", "", "k")

	if err := store.Set(ctx, Preference{UserID: "u", Key: "k", Value: "two", CreatedAt: first.CreatedAt}); err != nil {
		t.Fatal(err)
	}
	second, _ := store.Get(ctx, "u", "", "k")
	if second.Value != "two" {
		t.Errorf("Value = %q, want two", second.Value)
	}
	if !second.CreatedAt.Equal(first.CreatedAt) {
		t.Errorf("CreatedAt changed: %v -> %v", first.CreatedAt, second.CreatedAt)
	}
	if second.UpdatedAt.Before(first.UpdatedAt) {
		t.Errorf("UpdatedAt went backwards: %v -> %v", first.UpdatedAt, second.UpdatedAt)
	}
}

func TestPreferenceStoreQueries(t *testing.T) {
	t.Parallel()

	store := NewInMemoryPreferenceStore()
	ctx := context.Background()
	seed := []Preference{
		{UserID: "u", Category: "ui", Key: "theme", Value: "dark"},
		{UserID: "u", Category: "ui", Key: "font", Value: "mono"},
		{UserID: "u", Category: "shell", Key: "editor", Value: "vim"},
		{UserID: "other", Category: "ui", Key: "theme", Value: "light"},
	}
	for _, pref := range seed {
		if err := store.Set(ctx, pref); err != nil {
			t.Fatal(err)
		}
	}

	all, _ := store.GetByUser(ctx, "u")
	if len(all) != 3 {
		t.Fatalf("GetByUser = %d, want 3", len(all))
	}
	if none, _ := store.GetByUser(ctx, "nobody"); len(none) != 0 {
		t.Fatalf("GetByUser(nobody) = %d, want 0", len(none))
	}

	ui, _ := store.GetByCategory(ctx, "u", "ui")
	if len(ui) != 2 {
		t.Fatalf("GetByCategory(ui) = %d, want 2", len(ui))
	}
	for _, pref := range ui {
		if pref.Category != "ui" {
			t.Errorf("GetByCategory returned category %q", pref.Category)
		}
	}
	if none, _ := store.GetByCategory(ctx, "u", "missing"); len(none) != 0 {
		t.Fatalf("GetByCategory(missing) = %d, want 0", len(none))
	}

	asMap, _ := store.GetAllAsMap(ctx, "u")
	want := map[string]string{
		"ui.theme":     "dark",
		"ui.font":      "mono",
		"shell.editor": "vim",
	}
	if fmt.Sprint(asMap) != fmt.Sprint(want) {
		t.Fatalf("GetAllAsMap = %v, want %v", asMap, want)
	}
}

func TestPreferenceStoreDeleteAndClear(t *testing.T) {
	t.Parallel()

	store := NewInMemoryPreferenceStore()
	ctx := context.Background()
	_ = store.Set(ctx, Preference{UserID: "u", Key: "a", Value: "1"})
	_ = store.Set(ctx, Preference{UserID: "u", Key: "b", Value: "2"})
	_ = store.Set(ctx, Preference{UserID: "other", Key: "a", Value: "3"})

	if err := store.Delete(ctx, "u", "", "a"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if pref, _ := store.Get(ctx, "u", "", "a"); pref != nil {
		t.Fatal("Delete left the preference behind")
	}
	// Deleting a missing key is a no-op.
	if err := store.Delete(ctx, "u", "", "a"); err != nil {
		t.Fatalf("Delete missing: %v", err)
	}
	if err := store.Delete(ctx, "nobody", "", "a"); err != nil {
		t.Fatalf("Delete unknown user: %v", err)
	}

	if err := store.Clear(ctx, "u"); err != nil {
		t.Fatalf("Clear: %v", err)
	}
	if prefs, _ := store.GetByUser(ctx, "u"); len(prefs) != 0 {
		t.Fatalf("Clear left %d preferences", len(prefs))
	}
	if prefs, _ := store.GetByUser(ctx, "other"); len(prefs) != 1 {
		t.Fatalf("Clear removed another user's preferences")
	}
	if err := store.Clear(ctx, "nobody"); err != nil {
		t.Fatalf("Clear unknown user: %v", err)
	}
}

func TestPreferenceStoreSearch(t *testing.T) {
	t.Parallel()

	store := NewInMemoryPreferenceStore()
	ctx := context.Background()
	seed := []Preference{
		{UserID: "u", Category: "ui", Key: "a", Value: "1", Priority: PriorityLow, Metadata: map[string]string{"tags": "frontend"}},
		{UserID: "u", Category: "ui", Key: "b", Value: "2", Priority: PriorityMedium, Metadata: map[string]string{"tags": "frontend"}},
		{UserID: "u", Category: "ui", Key: "c", Value: "3", Priority: PriorityHigh, Metadata: map[string]string{"tags": "backend"}},
		{UserID: "u", Category: "shell", Key: "d", Value: "4", Priority: PriorityHigh},
		{UserID: "other", Category: "ui", Key: "e", Value: "5", Priority: PriorityHigh},
	}
	for _, pref := range seed {
		if err := store.Set(ctx, pref); err != nil {
			t.Fatal(err)
		}
	}

	result, err := store.Search(ctx, "u", nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.Total != 4 || len(result.Items) != 4 {
		t.Fatalf("unfiltered Search = %d/%d, want 4/4", len(result.Items), result.Total)
	}
	if result.Items == nil {
		t.Error("Search items should be a non-nil slice when matches exist")
	}
	if result.HasMore {
		t.Error("unfiltered Search should not have more")
	}

	result, _ = store.Search(ctx, "u", &SearchOptions{Category: "ui"})
	if result.Total != 3 {
		t.Fatalf("category Search total = %d, want 3", result.Total)
	}

	result, _ = store.Search(ctx, "u", &SearchOptions{Category: "missing"})
	if result.Total != 0 || len(result.Items) != 0 {
		t.Fatalf("missing category Search = %d items, want 0", len(result.Items))
	}

	medium := PriorityMedium
	result, _ = store.Search(ctx, "u", &SearchOptions{Priority: &medium})
	if result.Total != 3 {
		t.Fatalf("priority Search total = %d, want 3", result.Total)
	}
	for _, item := range result.Items {
		if item.Priority < medium {
			t.Errorf("priority Search returned priority %d", item.Priority)
		}
	}

	result, _ = store.Search(ctx, "u", &SearchOptions{Tags: []string{"frontend"}})
	if result.Total != 2 {
		t.Fatalf("tag Search total = %d, want 2", result.Total)
	}
	result, _ = store.Search(ctx, "u", &SearchOptions{Tags: []string{"missing"}})
	if result.Total != 0 {
		t.Fatalf("unknown tag Search total = %d, want 0", result.Total)
	}

	result, _ = store.Search(ctx, "u", &SearchOptions{Limit: 2})
	if len(result.Items) != 2 || result.Total != 4 || !result.HasMore {
		t.Fatalf("limit Search = %d items, total %d, hasMore %v", len(result.Items), result.Total, result.HasMore)
	}
	result, _ = store.Search(ctx, "u", &SearchOptions{Offset: 3})
	if len(result.Items) != 1 || result.HasMore {
		t.Fatalf("offset Search = %d items, hasMore %v", len(result.Items), result.HasMore)
	}
	result, _ = store.Search(ctx, "u", &SearchOptions{Offset: 99})
	if len(result.Items) != 0 || result.Total != 4 {
		t.Fatalf("oversized offset Search = %d items, total %d", len(result.Items), result.Total)
	}

	result, _ = store.Search(ctx, "nobody", nil)
	if result.Total != 0 || len(result.Items) != 0 {
		t.Fatalf("unknown user Search = %d, want 0", result.Total)
	}
}

func TestPreferenceStoreSearchItemShape(t *testing.T) {
	t.Parallel()

	store := NewInMemoryPreferenceStore()
	ctx := context.Background()
	_ = store.Set(ctx, Preference{
		UserID: "u", Category: "ui", Key: "theme", Value: "dark",
		Priority: PriorityHigh, Metadata: map[string]string{"source": "test"},
	})

	result, _ := store.Search(ctx, "u", nil)
	if len(result.Items) != 1 {
		t.Fatalf("items = %d", len(result.Items))
	}
	item := result.Items[0]
	if item.Type != MemoryTypePreference || item.Key != "theme" || item.Value != "dark" {
		t.Fatalf("item = %+v", item)
	}
	if item.Metadata["source"] != "test" {
		t.Fatalf("metadata = %v", item.Metadata)
	}
}

func TestStringMapToInterface(t *testing.T) {
	t.Parallel()

	if got := stringMapToInterface(nil); got != nil {
		t.Fatalf("nil map = %v, want nil", got)
	}
	got := stringMapToInterface(map[string]string{"a": "1"})
	if got["a"] != "1" {
		t.Fatalf("converted map = %v", got)
	}
}

func TestHasIntersection(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		value interface{}
		tags  []string
		want  bool
	}{
		{"nil", nil, []string{"a"}, false},
		{"non-string", 42, []string{"a"}, false},
		{"no match", "b", []string{"a"}, false},
		{"match", "a", []string{"b", "a"}, true},
		{"no tags", "a", nil, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := hasIntersection(tc.value, tc.tags); got != tc.want {
				t.Fatalf("hasIntersection(%v, %v) = %v, want %v", tc.value, tc.tags, got, tc.want)
			}
		})
	}
}

func TestPreferenceStoreConcurrentAccess(t *testing.T) {
	t.Parallel()

	store := NewInMemoryPreferenceStore()
	ctx := context.Background()

	const goroutines = 8
	const iterations = 50
	var wg sync.WaitGroup
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				pref := Preference{UserID: "u", Key: fmt.Sprintf("%d-%d", g, i), Value: "v"}
				if err := store.Set(ctx, pref); err != nil {
					t.Errorf("Set: %v", err)
					return
				}
				_, _ = store.Get(ctx, "u", "", pref.Key)
				_, _ = store.GetByUser(ctx, "u")
				_, _ = store.Search(ctx, "u", &SearchOptions{Limit: 5})
			}
		}(g)
	}
	wg.Wait()

	prefs, _ := store.GetByUser(ctx, "u")
	if len(prefs) != goroutines*iterations {
		t.Fatalf("stored %d preferences, want %d", len(prefs), goroutines*iterations)
	}
}
