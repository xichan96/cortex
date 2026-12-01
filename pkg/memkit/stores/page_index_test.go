package stores

import (
	"context"
	"testing"
)

func TestPageIndexKindStrings(t *testing.T) {
	t.Parallel()

	if got := pageIndexKindStrings(nil); got != nil {
		t.Fatalf("nil kinds = %v, want nil", got)
	}
	if got := pageIndexKindStrings([]PageIndexKind{}); got != nil {
		t.Fatalf("empty kinds = %v, want nil", got)
	}
	got := pageIndexKindStrings([]PageIndexKind{PageKindPreference, PageKindKnowledge})
	if len(got) != 2 || got[0] != string(PageKindPreference) || got[1] != string(PageKindKnowledge) {
		t.Fatalf("kinds = %v", got)
	}
}

func TestPageIndexStoreUpsertValidation(t *testing.T) {
	t.Parallel()

	store := NewInMemoryPageIndexStore()
	ctx := context.Background()

	if err := store.Upsert(ctx, PageIndexDoc{Title: "no user"}); err == nil {
		t.Fatal("missing user must error")
	}
	if err := store.Upsert(ctx, PageIndexDoc{UserID: "u"}); err == nil {
		t.Fatal("missing title and text must error")
	}
	// Title alone or text alone is enough.
	if err := store.Upsert(ctx, PageIndexDoc{UserID: "u", Title: "t"}); err != nil {
		t.Fatalf("title-only upsert: %v", err)
	}
	if err := store.Upsert(ctx, PageIndexDoc{UserID: "u", Text: "body"}); err != nil {
		t.Fatalf("text-only upsert: %v", err)
	}
}

func TestPageIndexStoreUpsertDefaults(t *testing.T) {
	t.Parallel()

	store := NewInMemoryPageIndexStore()
	ctx := context.Background()

	if err := store.Upsert(ctx, PageIndexDoc{
		UserID: "u", Kind: PageKindKnowledge, Title: "Title", Text: "Body",
	}); err != nil {
		t.Fatal(err)
	}

	hits, err := store.Search(ctx, "u", "title", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 {
		t.Fatalf("hits = %d, want 1", len(hits))
	}
	doc := hits[0].Doc
	if doc.ID == "" {
		t.Error("ID should be generated")
	}
	if doc.CreatedAt.IsZero() || doc.UpdatedAt.IsZero() {
		t.Error("timestamps should be populated")
	}
	if doc.Priority != PriorityMedium {
		t.Errorf("Priority = %d, want medium", doc.Priority)
	}
}

func TestPageIndexStoreUpsertPreservesIDAndCreatedAt(t *testing.T) {
	t.Parallel()

	store := NewInMemoryPageIndexStore()
	ctx := context.Background()

	doc := PageIndexDoc{
		ID: "doc-1", UserID: "u", Kind: PageKindKnowledge,
		Title: "Old", Text: "old body", Priority: PriorityHigh,
	}
	if err := store.Upsert(ctx, doc); err != nil {
		t.Fatal(err)
	}
	first, _ := store.Search(ctx, "u", "old", nil)
	created := first[0].Doc.CreatedAt

	doc.Title = "New"
	doc.Text = "new body"
	doc.CreatedAt = created
	if err := store.Upsert(ctx, doc); err != nil {
		t.Fatal(err)
	}

	hits, _ := store.Search(ctx, "u", "new", nil)
	if len(hits) != 1 {
		t.Fatalf("hits after update = %d, want 1", len(hits))
	}
	if hits[0].Doc.Title != "New" || hits[0].Doc.Text != "new body" {
		t.Fatalf("updated doc = %+v", hits[0].Doc)
	}
	if !hits[0].Doc.CreatedAt.Equal(created) {
		t.Errorf("CreatedAt changed on upsert: %v -> %v", created, hits[0].Doc.CreatedAt)
	}
	if n, _ := store.CountByUser(ctx, "u"); n != 1 {
		t.Fatalf("CountByUser = %d, want 1", n)
	}
}

func TestPageIndexStoreDelete(t *testing.T) {
	t.Parallel()

	store := NewInMemoryPageIndexStore()
	ctx := context.Background()
	_ = store.Upsert(ctx, PageIndexDoc{ID: "a", UserID: "u", Title: "a"})
	_ = store.Upsert(ctx, PageIndexDoc{ID: "b", UserID: "u", Title: "b"})

	if err := store.Delete(ctx, "", "a"); err == nil {
		t.Fatal("Delete without user must error")
	}
	// Wrong user and missing IDs are no-ops.
	if err := store.Delete(ctx, "other", "a"); err != nil {
		t.Fatal(err)
	}
	if n, _ := store.CountByUser(ctx, "u"); n != 2 {
		t.Fatalf("wrong-user delete removed a doc: count %d", n)
	}
	if err := store.Delete(ctx, "u", "missing"); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete(ctx, "u", "a"); err != nil {
		t.Fatal(err)
	}
	hits, _ := store.Search(ctx, "u", "", nil)
	if len(hits) != 1 || hits[0].Doc.ID != "b" {
		t.Fatalf("remaining docs = %+v", hits)
	}
}

func TestPageIndexStoreDeleteByUserAndKinds(t *testing.T) {
	t.Parallel()

	store := NewInMemoryPageIndexStore()
	ctx := context.Background()
	for _, doc := range []PageIndexDoc{
		{ID: "p", UserID: "u", Kind: PageKindPreference, Title: "p"},
		{ID: "k", UserID: "u", Kind: PageKindKnowledge, Title: "k"},
		{ID: "l", UserID: "u", Kind: PageKindLongTerm, Title: "l"},
		{ID: "other", UserID: "other", Kind: PageKindPreference, Title: "o"},
	} {
		if err := store.Upsert(ctx, doc); err != nil {
			t.Fatal(err)
		}
	}

	if err := store.DeleteByKinds(ctx, "u", nil); err != nil {
		t.Fatal(err)
	}
	if n, _ := store.CountByUser(ctx, "u"); n != 3 {
		t.Fatalf("empty kinds deleted docs: count %d", n)
	}

	if err := store.DeleteByKinds(ctx, "u", []PageIndexKind{PageKindPreference, PageKindLongTerm}); err != nil {
		t.Fatal(err)
	}
	if n, _ := store.CountByUser(ctx, "u"); n != 1 {
		t.Fatalf("DeleteByKinds left %d docs, want 1", n)
	}
	if n, _ := store.CountByUser(ctx, "other"); n != 1 {
		t.Fatalf("DeleteByKinds removed another user's docs")
	}

	if err := store.DeleteByUser(ctx, "u"); err != nil {
		t.Fatal(err)
	}
	if n, _ := store.CountByUser(ctx, "u"); n != 0 {
		t.Fatalf("DeleteByUser left %d docs", n)
	}
	if n, _ := store.CountByUser(ctx, "other"); n != 1 {
		t.Fatalf("DeleteByUser removed another user's docs")
	}
}

func TestPageIndexStoreSearch(t *testing.T) {
	t.Parallel()

	store := NewInMemoryPageIndexStore()
	ctx := context.Background()
	docs := []PageIndexDoc{
		{ID: "1", UserID: "u", Kind: PageKindKnowledge, Title: "Go concurrency", Text: "goroutines and channels", Priority: PriorityHigh},
		{ID: "2", UserID: "u", Kind: PageKindPreference, Title: "Go style", Text: "prefer gofmt", Priority: PriorityLow},
		{ID: "3", UserID: "u", Kind: PageKindKnowledge, Title: "Rust ownership", Text: "borrow checker", Priority: PriorityMedium},
		{ID: "4", UserID: "other", Kind: PageKindKnowledge, Title: "Go elsewhere", Text: "not this user", Priority: PriorityHigh},
	}
	for _, doc := range docs {
		if err := store.Upsert(ctx, doc); err != nil {
			t.Fatal(err)
		}
	}

	hits, err := store.Search(ctx, "u", "go", nil)
	if err != nil {
		t.Fatal(err)
	}
	// A zero min-score keeps non-matching docs (score 0), but never another
	// user's docs.
	if len(hits) != 3 {
		t.Fatalf("query hits = %d, want 3", len(hits))
	}
	for _, hit := range hits {
		if hit.Doc.UserID != "u" {
			t.Errorf("search leaked another user's doc: %+v", hit.Doc)
		}
	}

	hits, _ = store.Search(ctx, "u", "go", &PageIndexSearchOptions{MinScore: 0.5})
	if len(hits) != 2 {
		t.Fatalf("min-score 0.5 hits = %d, want 2", len(hits))
	}
	for _, hit := range hits {
		if hit.Score <= 0 {
			t.Errorf("score = %v, want > 0", hit.Score)
		}
	}

	hits, _ = store.Search(ctx, "u", "go", &PageIndexSearchOptions{Kinds: []PageIndexKind{PageKindPreference}})
	if len(hits) != 1 || hits[0].Doc.ID != "2" {
		t.Fatalf("kind filter hits = %+v", hits)
	}

	hits, _ = store.Search(ctx, "u", "go", &PageIndexSearchOptions{MinScore: 1})
	if len(hits) != 2 {
		t.Fatalf("min-score 1 hits = %d, want 2", len(hits))
	}
	hits, _ = store.Search(ctx, "u", "go", &PageIndexSearchOptions{MinScore: 1.1})
	if len(hits) != 0 {
		t.Fatalf("min-score 1.1 hits = %d, want 0", len(hits))
	}

	hits, _ = store.Search(ctx, "u", "", nil)
	if len(hits) != 3 {
		t.Fatalf("empty query hits = %d, want 3", len(hits))
	}
	// Empty query scores everything 1.0; ties break by priority.
	if hits[0].Doc.Priority < hits[len(hits)-1].Doc.Priority {
		t.Errorf("hits not ordered by priority: %+v", hits)
	}

	hits, _ = store.Search(ctx, "u", "", &PageIndexSearchOptions{Limit: 1})
	if len(hits) != 1 {
		t.Fatalf("limit hits = %d, want 1", len(hits))
	}
	if hits[0].Doc.Priority != PriorityHigh {
		t.Errorf("limit kept %+v, want the high-priority doc", hits[0].Doc)
	}

	hits, _ = store.Search(ctx, "nobody", "go", nil)
	if len(hits) != 0 {
		t.Fatalf("unknown user hits = %d", len(hits))
	}
}
