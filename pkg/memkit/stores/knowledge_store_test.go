package stores

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestKnowledgeStoreAddValidation(t *testing.T) {
	t.Parallel()

	store := NewInMemoryKnowledgeStore()
	ctx := context.Background()

	if err := store.Add(ctx, KnowledgeEntry{Content: "x"}); err == nil {
		t.Fatal("missing user_id must error")
	}
	if err := store.Add(ctx, KnowledgeEntry{UserID: "u"}); err == nil {
		t.Fatal("missing content must error")
	}
}

func TestKnowledgeStoreAddDefaults(t *testing.T) {
	t.Parallel()

	store := NewInMemoryKnowledgeStore()
	ctx := context.Background()

	if err := store.Add(ctx, KnowledgeEntry{UserID: "u", Content: "hello"}); err != nil {
		t.Fatal(err)
	}
	entries, _ := store.GetByCategory(ctx, "u", "project")
	if len(entries) != 1 {
		t.Fatalf("default-category entries = %d, want 1", len(entries))
	}
	entry := entries[0]
	if entry.ID == "" {
		t.Error("ID should be generated")
	}
	if entry.CreatedAt.IsZero() || entry.UpdatedAt.IsZero() {
		t.Error("timestamps should be populated")
	}
	if entry.Category != "project" {
		t.Errorf("Category = %q, want project", entry.Category)
	}
}

func TestKnowledgeStoreGet(t *testing.T) {
	t.Parallel()

	store := NewInMemoryKnowledgeStore()
	ctx := context.Background()
	_ = store.Add(ctx, KnowledgeEntry{UserID: "u", Content: "hello", Tags: []string{"greeting"}})

	entries, _ := store.GetByCategory(ctx, "u", "project")
	entry := entries[0]

	got, err := store.Get(ctx, entry.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.Content != "hello" {
		t.Fatalf("Get = %+v", got)
	}

	got.Content = "mutated"
	again, _ := store.Get(ctx, entry.ID)
	if again.Content != "hello" {
		t.Fatal("Get exposed the stored pointer")
	}

	if missing, err := store.Get(ctx, "missing"); err != nil || missing != nil {
		t.Fatalf("Get(missing) = (%v, %v), want (nil, nil)", missing, err)
	}
}

func TestKnowledgeStoreUpdate(t *testing.T) {
	t.Parallel()

	store := NewInMemoryKnowledgeStore()
	ctx := context.Background()
	_ = store.Add(ctx, KnowledgeEntry{UserID: "u", Content: "original", Category: "old", Tags: []string{"a"}})
	entries, _ := store.GetByCategory(ctx, "u", "old")
	original := entries[0]

	if err := store.Update(ctx, KnowledgeEntry{Content: "no id"}); err == nil {
		t.Fatal("update without id must error")
	}
	if err := store.Update(ctx, KnowledgeEntry{ID: "missing"}); err == nil {
		t.Fatal("update of an unknown entry must error")
	}

	updated := KnowledgeEntry{
		ID: original.ID, UserID: "u", Content: "updated", Category: "new", Tags: []string{"b"},
	}
	if err := store.Update(ctx, updated); err != nil {
		t.Fatal(err)
	}

	got, _ := store.Get(ctx, original.ID)
	if got.Content != "updated" || got.Category != "new" {
		t.Fatalf("updated entry = %+v", got)
	}
	if !got.CreatedAt.Equal(original.CreatedAt) {
		t.Errorf("CreatedAt changed on update: %v -> %v", original.CreatedAt, got.CreatedAt)
	}

	// Category and tag indexes must follow the update.
	if old, _ := store.GetByCategory(ctx, "u", "old"); len(old) != 0 {
		t.Fatalf("old category still has %d entries", len(old))
	}
	if byNew, _ := store.GetByCategory(ctx, "u", "new"); len(byNew) != 1 {
		t.Fatalf("new category entries = %d", len(byNew))
	}
	if byA, _ := store.GetByTags(ctx, "u", []string{"a"}); len(byA) != 0 {
		t.Fatalf("old tag still has %d entries", len(byA))
	}
	if byB, _ := store.GetByTags(ctx, "u", []string{"b"}); len(byB) != 1 {
		t.Fatalf("new tag entries = %d", len(byB))
	}
}

func TestKnowledgeStoreDelete(t *testing.T) {
	t.Parallel()

	store := NewInMemoryKnowledgeStore()
	ctx := context.Background()
	_ = store.Add(ctx, KnowledgeEntry{UserID: "u", Content: "one", Tags: []string{"t"}})
	entries, _ := store.GetByCategory(ctx, "u", "project")
	id := entries[0].ID

	if err := store.Delete(ctx, id); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.Get(ctx, id); got != nil {
		t.Fatal("Delete left the entry behind")
	}
	if stats, _ := store.GetStats(ctx, "u"); stats != 0 {
		t.Fatalf("stats after delete = %d", stats)
	}
	if byTag, _ := store.GetByTags(ctx, "u", []string{"t"}); len(byTag) != 0 {
		t.Fatalf("tag index not cleaned: %d", len(byTag))
	}
	// Deleting a missing entry is a no-op.
	if err := store.Delete(ctx, "missing"); err != nil {
		t.Fatal(err)
	}
}

func TestKnowledgeStoreSearch(t *testing.T) {
	t.Parallel()

	store := NewInMemoryKnowledgeStore()
	ctx := context.Background()
	if err := store.Add(ctx, KnowledgeEntry{
		UserID: "u", Content: "Go concurrency", Category: "lang",
		Tags: []string{"go", "concurrency"}, Priority: PriorityHigh,
		Metadata: map[string]interface{}{"title": "Goroutines"},
	}); err != nil {
		t.Fatal(err)
	}
	_ = store.Add(ctx, KnowledgeEntry{
		UserID: "u", Content: "Rust ownership", Category: "lang",
		Tags: []string{"rust"}, Priority: PriorityLow,
	})
	_ = store.Add(ctx, KnowledgeEntry{
		UserID: "u", Content: "Deploy notes", Category: "ops",
		Tags: []string{"go"}, Priority: PriorityMedium,
	})
	_ = store.Add(ctx, KnowledgeEntry{UserID: "other", Content: "Hidden", Tags: []string{"go"}})

	// nil options must not panic (regression: Query was dereferenced).
	all, err := store.Search(ctx, "u", nil)
	if err != nil {
		t.Fatal(err)
	}
	if all.Total != 3 || len(all.Items) != 3 {
		t.Fatalf("Search(nil) = %d/%d, want 3/3", len(all.Items), all.Total)
	}
	if all.Query != "" {
		t.Errorf("Query = %q, want empty", all.Query)
	}
	if all.Items[0].Priority != PriorityHigh {
		t.Errorf("items not sorted by priority: %+v", all.Items)
	}

	cat, _ := store.Search(ctx, "u", &SearchOptions{Category: "ops"})
	if cat.Total != 1 || cat.Items[0].Value != "Deploy notes" {
		t.Fatalf("category search = %+v", cat.Items)
	}
	none, _ := store.Search(ctx, "u", &SearchOptions{Category: "missing"})
	if none.Total != 0 {
		t.Fatalf("missing category total = %d", none.Total)
	}

	tagged, _ := store.Search(ctx, "u", &SearchOptions{Tags: []string{"go"}})
	if tagged.Total != 2 {
		t.Fatalf("tag search total = %d, want 2", tagged.Total)
	}
	tagged, _ = store.Search(ctx, "u", &SearchOptions{Tags: []string{"go", "rust"}})
	if tagged.Total != 3 {
		t.Fatalf("multi-tag search total = %d, want 3", tagged.Total)
	}

	medium := PriorityMedium
	prioritized, _ := store.Search(ctx, "u", &SearchOptions{Priority: &medium})
	if prioritized.Total != 2 {
		t.Fatalf("priority search total = %d, want 2", prioritized.Total)
	}

	queried, _ := store.Search(ctx, "u", &SearchOptions{Query: "goroutines"})
	if queried.Total != 1 || queried.Items[0].Value != "Go concurrency" {
		t.Fatalf("title query = %+v", queried.Items)
	}
	queried, _ = store.Search(ctx, "u", &SearchOptions{Query: "rust"})
	if queried.Total != 1 {
		t.Fatalf("tag query total = %d", queried.Total)
	}
	queried, _ = store.Search(ctx, "u", &SearchOptions{Query: "no-match"})
	if queried.Total != 0 {
		t.Fatalf("no-match total = %d", queried.Total)
	}

	paged, _ := store.Search(ctx, "u", &SearchOptions{Limit: 2})
	if len(paged.Items) != 2 || paged.Total != 3 || !paged.HasMore {
		t.Fatalf("limit search = %d items, total %d, hasMore %v", len(paged.Items), paged.Total, paged.HasMore)
	}
	paged, _ = store.Search(ctx, "u", &SearchOptions{Offset: 2})
	if len(paged.Items) != 1 || paged.HasMore {
		t.Fatalf("offset search = %d items, hasMore %v", len(paged.Items), paged.HasMore)
	}
	paged, _ = store.Search(ctx, "u", &SearchOptions{Offset: 99})
	if len(paged.Items) != 0 || paged.Total != 3 {
		t.Fatalf("oversized offset = %d items, total %d", len(paged.Items), paged.Total)
	}

	unknown, _ := store.Search(ctx, "nobody", nil)
	if unknown.Total != 0 {
		t.Fatalf("unknown user total = %d", unknown.Total)
	}

	since := time.Now().Add(time.Hour)
	future, _ := store.Search(ctx, "u", &SearchOptions{Since: &since})
	if future.Total != 0 {
		t.Fatalf("future since total = %d", future.Total)
	}
	until := time.Now().Add(-time.Hour)
	past, _ := store.Search(ctx, "u", &SearchOptions{Until: &until})
	if past.Total != 0 {
		t.Fatalf("past until total = %d", past.Total)
	}
}

func TestKnowledgeStoreGetByTagsAndCategory(t *testing.T) {
	t.Parallel()

	store := NewInMemoryKnowledgeStore()
	ctx := context.Background()
	_ = store.Add(ctx, KnowledgeEntry{UserID: "u", Content: "one", Category: "c", Tags: []string{"a", "b"}})
	_ = store.Add(ctx, KnowledgeEntry{UserID: "u", Content: "two", Category: "c", Tags: []string{"b"}})

	byTag, _ := store.GetByTags(ctx, "u", []string{"a"})
	if len(byTag) != 1 || byTag[0].Content != "one" {
		t.Fatalf("GetByTags(a) = %+v", byTag)
	}
	// Overlapping tags must not duplicate the entry.
	byTags, _ := store.GetByTags(ctx, "u", []string{"a", "b"})
	if len(byTags) != 2 {
		t.Fatalf("GetByTags(a,b) = %d, want 2", len(byTags))
	}
	if none, _ := store.GetByTags(ctx, "u", []string{"missing"}); len(none) != 0 {
		t.Fatalf("unknown tag = %d", len(none))
	}
	if none, _ := store.GetByTags(ctx, "other", []string{"a"}); len(none) != 0 {
		t.Fatalf("other user's tag = %d", len(none))
	}

	byCat, _ := store.GetByCategory(ctx, "u", "c")
	if len(byCat) != 2 {
		t.Fatalf("GetByCategory(c) = %d, want 2", len(byCat))
	}
	if none, _ := store.GetByCategory(ctx, "u", "missing"); len(none) != 0 {
		t.Fatalf("missing category = %d", len(none))
	}
}

func TestKnowledgeStoreClearAndStats(t *testing.T) {
	t.Parallel()

	store := NewInMemoryKnowledgeStore()
	ctx := context.Background()
	_ = store.Add(ctx, KnowledgeEntry{UserID: "u", Content: "one", Tags: []string{"a"}})
	_ = store.Add(ctx, KnowledgeEntry{UserID: "u", Content: "two", Category: "c"})
	_ = store.Add(ctx, KnowledgeEntry{UserID: "other", Content: "three"})

	if stats, _ := store.GetStats(ctx, "u"); stats != 2 {
		t.Fatalf("stats = %d, want 2", stats)
	}
	if stats, _ := store.GetStats(ctx, "nobody"); stats != 0 {
		t.Fatalf("unknown stats = %d", stats)
	}

	if err := store.Clear(ctx, "u"); err != nil {
		t.Fatal(err)
	}
	if stats, _ := store.GetStats(ctx, "u"); stats != 0 {
		t.Fatalf("stats after clear = %d", stats)
	}
	if byCat, _ := store.GetByCategory(ctx, "u", "c"); len(byCat) != 0 {
		t.Fatalf("category index survived clear: %d", len(byCat))
	}
	if byTag, _ := store.GetByTags(ctx, "u", []string{"a"}); len(byTag) != 0 {
		t.Fatalf("tag index survived clear: %d", len(byTag))
	}
	if stats, _ := store.GetStats(ctx, "other"); stats != 1 {
		t.Fatalf("Clear removed another user's knowledge")
	}
	if err := store.Clear(ctx, "nobody"); err != nil {
		t.Fatal(err)
	}
}

func TestKnowledgeStoreRecordKnowledgeUse(t *testing.T) {
	t.Parallel()

	store := NewInMemoryKnowledgeStore()
	ctx := context.Background()
	_ = store.Add(ctx, KnowledgeEntry{UserID: "u", Content: "one"})
	entries, _ := store.GetByCategory(ctx, "u", "project")
	id := entries[0].ID

	if err := store.RecordKnowledgeUse(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordKnowledgeUse(ctx, id); err != nil {
		t.Fatal(err)
	}
	got, _ := store.Get(ctx, id)
	if usage, ok := got.Metadata["usage_count"].(float64); !ok || usage != 2 {
		t.Fatalf("usage_count = %v, want 2", got.Metadata["usage_count"])
	}

	if err := store.RecordKnowledgeUse(ctx, "missing"); err != nil {
		t.Fatalf("missing id must be a no-op, got %v", err)
	}
}

func TestKnowledgeHelpers(t *testing.T) {
	t.Parallel()

	if got := collapseWhitespace("  a \t\n b  "); got != " a b " {
		t.Fatalf("collapseWhitespace = %q", got)
	}

	inter := intersectIDs([]string{"a", "b", "c"}, []string{"b", "c", "d"})
	if fmt.Sprint(inter) != "[b c]" {
		t.Fatalf("intersectIDs = %v", inter)
	}
	if inter := intersectIDs(nil, []string{"a"}); len(inter) != 0 {
		t.Fatalf("empty intersection = %v", inter)
	}

	if got := removeFromSlice([]string{"a", "b", "a"}, "a"); fmt.Sprint(got) != "[b]" {
		t.Fatalf("removeFromSlice = %v", got)
	}
	if got := removeFromSlice(nil, "a"); len(got) != 0 {
		t.Fatalf("removeFromSlice(nil) = %v", got)
	}

	deduped := deduplicateEntries([]KnowledgeEntry{{ID: "a"}, {ID: "b"}, {ID: "a"}})
	if len(deduped) != 2 || deduped[0].ID != "a" || deduped[1].ID != "b" {
		t.Fatalf("deduplicateEntries = %+v", deduped)
	}
}

func TestKnowledgeStoreConcurrentAccess(t *testing.T) {
	t.Parallel()

	store := NewInMemoryKnowledgeStore()
	ctx := context.Background()

	const goroutines = 8
	const iterations = 25
	var wg sync.WaitGroup
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				entry := KnowledgeEntry{
					UserID:  "u",
					Content: fmt.Sprintf("goroutine %d entry %d", g, i),
					Tags:    []string{fmt.Sprintf("g%d", g)},
				}
				if err := store.Add(ctx, entry); err != nil {
					t.Errorf("Add: %v", err)
					return
				}
				_, _ = store.Search(ctx, "u", nil)
			}
		}(g)
	}
	wg.Wait()

	if stats, _ := store.GetStats(ctx, "u"); stats != goroutines*iterations {
		t.Fatalf("stats = %d, want %d", stats, goroutines*iterations)
	}
}
