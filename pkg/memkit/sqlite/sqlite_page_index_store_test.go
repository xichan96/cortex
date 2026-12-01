package sqlite

import (
	"context"
	"testing"
)

func TestSQLitePageIndexStoreUpsertAndSearch(t *testing.T) {
	ctx := context.Background()
	p := NewSQLitePageIndexStore(newTempSQLite(t))

	if err := p.Upsert(ctx, PageIndexDoc{Title: "no user", Text: "x"}); err == nil {
		t.Fatal("Upsert without user = nil, want error")
	}
	if err := p.Upsert(ctx, PageIndexDoc{UserID: "u1"}); err == nil {
		t.Fatal("Upsert without title/text = nil, want error")
	}

	if err := p.Upsert(ctx, PageIndexDoc{
		ID: "a1", UserID: "u1", Kind: PageKindPreference,
		Title: "Theme", Text: "dark theme", Priority: PriorityHigh,
		Metadata: map[string]interface{}{"src": "test"},
	}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	if err := p.Upsert(ctx, PageIndexDoc{
		UserID: "u1", Kind: PageKindKnowledge, Title: "Go", Text: "concurrency",
	}); err != nil {
		t.Fatalf("Upsert defaults: %v", err)
	}
	if err := p.Upsert(ctx, PageIndexDoc{UserID: "u2", Title: "Other", Text: "theme"}); err != nil {
		t.Fatal(err)
	}

	if n, err := p.CountByUser(ctx, "u1"); err != nil || n != 2 {
		t.Fatalf("CountByUser = %d, %v", n, err)
	}

	hits, err := p.Search(ctx, "u1", "theme", &PageIndexSearchOptions{Limit: 10, MinScore: 0.5})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(hits) != 1 || hits[0].Doc.ID != "a1" || hits[0].Score != 1 {
		t.Fatalf("query hits = %+v", hits)
	}
	if hits[0].Doc.Metadata["src"] != "test" {
		t.Fatalf("metadata not round-tripped: %+v", hits[0].Doc)
	}

	hits, err = p.Search(ctx, "u1", "", &PageIndexSearchOptions{Kinds: []PageIndexKind{PageKindKnowledge}})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].Doc.Title != "Go" {
		t.Fatalf("kind filter hits = %+v", hits)
	}

	hits, err = p.Search(ctx, "u1", "zzz", &PageIndexSearchOptions{MinScore: 0.5})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 0 {
		t.Fatalf("min-score filter hits = %+v", hits)
	}

	hits, err = p.Search(ctx, "u1", "", &PageIndexSearchOptions{Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 {
		t.Fatalf("limit hits = %+v", hits)
	}

	// Upserting the same ID updates the existing document.
	if err := p.Upsert(ctx, PageIndexDoc{
		ID: "a1", UserID: "u1", Kind: PageKindPreference,
		Title: "Theme", Text: "light theme",
	}); err != nil {
		t.Fatalf("Upsert update: %v", err)
	}
	hits, _ = p.Search(ctx, "u1", "light", &PageIndexSearchOptions{MinScore: 0.5})
	if len(hits) != 1 || hits[0].Doc.Text != "light theme" {
		t.Fatalf("update not applied: %+v", hits)
	}
}

func TestSQLitePageIndexStoreDeletes(t *testing.T) {
	ctx := context.Background()
	p := NewSQLitePageIndexStore(newTempSQLite(t))

	seed := []PageIndexDoc{
		{ID: "p1", UserID: "u1", Kind: PageKindPreference, Title: "a", Text: "one"},
		{ID: "p2", UserID: "u1", Kind: PageKindKnowledge, Title: "b", Text: "two"},
		{ID: "p3", UserID: "u2", Kind: PageKindKnowledge, Title: "c", Text: "three"},
	}
	for _, doc := range seed {
		if err := p.Upsert(ctx, doc); err != nil {
			t.Fatal(err)
		}
	}

	if err := p.Delete(ctx, "", "p1"); err == nil {
		t.Fatal("Delete without user = nil, want error")
	}
	if err := p.Delete(ctx, "u2", "p1"); err != nil {
		t.Fatalf("Delete(other user) = %v", err)
	}
	if n, _ := p.CountByUser(ctx, "u1"); n != 2 {
		t.Fatalf("foreign delete removed a row: count=%d", n)
	}
	if err := p.Delete(ctx, "u1", "p1"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if n, _ := p.CountByUser(ctx, "u1"); n != 1 {
		t.Fatalf("delete did not remove the row: count=%d", n)
	}

	if err := p.DeleteByKinds(ctx, "u1", nil); err != nil {
		t.Fatalf("DeleteByKinds(empty) = %v", err)
	}
	if n, _ := p.CountByUser(ctx, "u1"); n != 1 {
		t.Fatalf("empty kinds deleted rows: count=%d", n)
	}
	if err := p.DeleteByKinds(ctx, "u1", []PageIndexKind{PageKindKnowledge}); err != nil {
		t.Fatalf("DeleteByKinds: %v", err)
	}
	if n, _ := p.CountByUser(ctx, "u1"); n != 0 {
		t.Fatalf("kinds delete left rows: count=%d", n)
	}

	if err := p.DeleteByUser(ctx, "u2"); err != nil {
		t.Fatalf("DeleteByUser: %v", err)
	}
	if n, _ := p.CountByUser(ctx, "u2"); n != 0 {
		t.Fatalf("DeleteByUser left rows: count=%d", n)
	}
}

func TestSQLitePageIndexStoreErrors(t *testing.T) {
	ctx := context.Background()
	p := NewSQLitePageIndexStore(closedSQLite(t))

	tests := []struct {
		name string
		call func() error
	}{
		{"Upsert", func() error { return p.Upsert(ctx, PageIndexDoc{UserID: "u", Title: "t"}) }},
		{"Delete", func() error { return p.Delete(ctx, "u", "id") }},
		{"DeleteByUser", func() error { return p.DeleteByUser(ctx, "u") }},
		{"DeleteByKinds", func() error { return p.DeleteByKinds(ctx, "u", []PageIndexKind{PageKindKnowledge}) }},
		{"CountByUser", func() error { _, err := p.CountByUser(ctx, "u"); return err }},
		{"Search", func() error { _, err := p.Search(ctx, "u", "q", nil); return err }},
	}
	for _, tt := range tests {
		if err := tt.call(); err == nil {
			t.Errorf("%s on a closed database = nil, want error", tt.name)
		}
	}
}
