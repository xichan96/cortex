package sqlite

import (
	"context"
	"testing"
	"time"
)

func TestSQLiteKnowledgeStoreAddAndGet(t *testing.T) {
	ctx := context.Background()
	ks := NewSQLiteKnowledgeStore(newTempSQLite(t))

	if err := ks.Add(ctx, KnowledgeEntry{UserID: "u1", Content: "Go is fun", Tags: []string{"go"}}); err != nil {
		t.Fatalf("Add: %v", err)
	}
	list, err := ks.GetByCategory(ctx, "u1", "project")
	if err != nil || len(list) != 1 {
		t.Fatalf("GetByCategory = %v, %v", list, err)
	}
	if list[0].ID == "" || list[0].Category != "project" {
		t.Fatalf("defaults not applied: %+v", list[0])
	}

	got, err := ks.Get(ctx, list[0].ID)
	if err != nil || got == nil || got.Content != "Go is fun" {
		t.Fatalf("Get = %+v, %v", got, err)
	}
	if len(got.Tags) != 1 || got.Tags[0] != "go" {
		t.Fatalf("tags = %v", got.Tags)
	}
	if missing, err := ks.Get(ctx, "no-such-id"); err != nil || missing != nil {
		t.Fatalf("Get(missing) = %+v, %v", missing, err)
	}

	// Content-level dedup: case-insensitive identical content merges tags
	// instead of inserting a second row.
	if err := ks.Add(ctx, KnowledgeEntry{ID: "dup", UserID: "u1", Content: "go is FUN", Tags: []string{"lang"}}); err != nil {
		t.Fatalf("Add duplicate: %v", err)
	}
	if n, err := ks.GetStats(ctx, "u1"); err != nil || n != 1 {
		t.Fatalf("dedup failed: count=%d err=%v", n, err)
	}
	got, _ = ks.Get(ctx, list[0].ID)
	if len(got.Tags) != 2 {
		t.Fatalf("tags not merged: %v", got.Tags)
	}

	// Different users never dedup against each other.
	if err := ks.Add(ctx, KnowledgeEntry{UserID: "u2", Content: "Go is fun"}); err != nil {
		t.Fatal(err)
	}
	if n, _ := ks.GetStats(ctx, "u2"); n != 1 {
		t.Fatalf("u2 count = %d", n)
	}
}

func TestSQLiteKnowledgeStoreSearch(t *testing.T) {
	ctx := context.Background()
	ks := NewSQLiteKnowledgeStore(newTempSQLite(t))

	now := time.Now()
	seed := []KnowledgeEntry{
		{ID: "k1", UserID: "u1", Category: "docs", Content: "Go memory model", Tags: []string{"go", "runtime"}, Priority: PriorityHigh, Metadata: map[string]interface{}{"title": "Memory"}},
		{ID: "k2", UserID: "u1", Category: "docs", Content: "SQLite tips", Tags: []string{"db"}, Priority: PriorityMedium, CreatedAt: now.Add(-2 * time.Hour), UpdatedAt: now.Add(-2 * time.Hour)},
		{ID: "k3", UserID: "u1", Category: "personal", Content: "likes tea", Tags: []string{"food"}, Priority: PriorityLow},
		{ID: "k4", UserID: "other", Category: "docs", Content: "Go elsewhere"},
	}
	for _, e := range seed {
		if err := ks.Add(ctx, e); err != nil {
			t.Fatalf("seed %s: %v", e.ID, err)
		}
	}
	// Add stamps created_at with time.Now(); backdate k2 so Since/Until have
	// something to discriminate.
	if _, err := ks.DB().ExecContext(ctx,
		`UPDATE knowledge SET created_at = ?, updated_at = ? WHERE id = 'k2'`,
		now.Add(-2*time.Hour), now.Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}

	t.Run("all", func(t *testing.T) {
		res, err := ks.Search(ctx, "u1", nil)
		if err != nil {
			t.Fatal(err)
		}
		if res.Total != 3 || len(res.Items) != 3 || res.HasMore {
			t.Fatalf("result = %+v", res)
		}
	})

	t.Run("query", func(t *testing.T) {
		// The pushdown treats the whole query as one LIKE pattern, so a
		// multi-word query matches only when the words are contiguous.
		res, err := ks.Search(ctx, "u1", &SearchOptions{Query: "GO memory", Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		if res.Total != 1 || res.Items[0].ID != "k1" {
			t.Fatalf("multi-term query = %+v", res)
		}
		res, err = ks.Search(ctx, "u1", &SearchOptions{Query: "memory", Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		if res.Total != 1 || res.Items[0].ID != "k1" || res.Query != "memory" {
			t.Fatalf("memory query = %+v", res)
		}
		res, err = ks.Search(ctx, "u1", &SearchOptions{Query: "db"})
		if err != nil {
			t.Fatal(err)
		}
		if res.Total != 1 || res.Items[0].ID != "k2" {
			t.Fatalf("tag query = %+v", res)
		}
	})

	t.Run("filters", func(t *testing.T) {
		min := PriorityMedium
		res, err := ks.Search(ctx, "u1", &SearchOptions{Priority: &min})
		if err != nil || res.Total != 2 {
			t.Fatalf("priority filter = %+v, %v", res, err)
		}
		res, err = ks.Search(ctx, "u1", &SearchOptions{Category: "personal"})
		if err != nil || res.Total != 1 || res.Items[0].ID != "k3" {
			t.Fatalf("category filter = %+v, %v", res, err)
		}
		res, err = ks.Search(ctx, "u1", &SearchOptions{Tags: []string{"go", "runtime"}})
		if err != nil || res.Total != 1 || res.Items[0].ID != "k1" {
			t.Fatalf("all-tags filter = %+v, %v", res, err)
		}
		res, err = ks.Search(ctx, "u1", &SearchOptions{Tags: []string{"go", "missing"}})
		if err != nil || res.Total != 0 {
			t.Fatalf("partial-tags filter = %+v, %v", res, err)
		}
		since := now.Add(-time.Hour)
		res, err = ks.Search(ctx, "u1", &SearchOptions{Since: &since})
		if err != nil {
			t.Fatal(err)
		}
		if res.Total != 2 {
			t.Fatalf("since filter total = %d, want 2", res.Total)
		}
		until := now.Add(-time.Hour)
		res, err = ks.Search(ctx, "u1", &SearchOptions{Until: &until})
		if err != nil {
			t.Fatal(err)
		}
		if res.Total != 1 || res.Items[0].ID != "k2" {
			t.Fatalf("until filter = %+v", res)
		}
	})

	t.Run("pagination", func(t *testing.T) {
		res, err := ks.Search(ctx, "u1", &SearchOptions{Limit: 2})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Items) != 2 || res.Total != 3 || !res.HasMore {
			t.Fatalf("limit result = %+v", res)
		}
		res, err = ks.Search(ctx, "u1", &SearchOptions{Limit: 2, Offset: 2})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Items) != 1 || res.HasMore {
			t.Fatalf("offset result = %+v", res)
		}
		res, err = ks.Search(ctx, "u1", &SearchOptions{Offset: 99})
		if err != nil {
			t.Fatal(err)
		}
		if res.Items != nil {
			t.Fatalf("out-of-range offset result = %+v", res)
		}
	})
}

func TestSQLiteKnowledgeStoreMutations(t *testing.T) {
	ctx := context.Background()
	ks := NewSQLiteKnowledgeStore(newTempSQLite(t))

	if err := ks.Add(ctx, KnowledgeEntry{ID: "k1", UserID: "u1", Category: "docs", Content: "old", Tags: []string{"a"}}); err != nil {
		t.Fatal(err)
	}
	if err := ks.Add(ctx, KnowledgeEntry{ID: "k2", UserID: "u1", Content: "second", Tags: []string{"b"}}); err != nil {
		t.Fatal(err)
	}

	entry, _ := ks.Get(ctx, "k1")
	entry.Content = "new"
	entry.Tags = []string{"c"}
	entry.Priority = PriorityHigh
	entry.Metadata = map[string]interface{}{"src": "test"}
	if err := ks.Update(ctx, *entry); err != nil {
		t.Fatalf("Update: %v", err)
	}
	updated, _ := ks.Get(ctx, "k1")
	if updated.Content != "new" || updated.Priority != PriorityHigh || updated.Metadata["src"] != "test" {
		t.Fatalf("updated entry = %+v", updated)
	}

	if err := ks.RecordKnowledgeUse(ctx, "k1"); err != nil {
		t.Fatalf("RecordKnowledgeUse: %v", err)
	}

	byTag, err := ks.GetByTags(ctx, "u1", []string{"c"})
	if err != nil || len(byTag) != 1 || byTag[0].ID != "k1" {
		t.Fatalf("GetByTags = %v, %v", byTag, err)
	}
	if byTag, err := ks.GetByTags(ctx, "u1", []string{"none"}); err != nil || len(byTag) != 0 {
		t.Fatalf("GetByTags(miss) = %v, %v", byTag, err)
	}

	if err := ks.Delete(ctx, "k1"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if got, _ := ks.Get(ctx, "k1"); got != nil {
		t.Fatalf("entry survived delete: %+v", got)
	}

	if err := ks.Clear(ctx, "u1"); err != nil {
		t.Fatalf("Clear: %v", err)
	}
	if n, err := ks.GetStats(ctx, "u1"); err != nil || n != 0 {
		t.Fatalf("GetStats after clear = %d, %v", n, err)
	}
}

func TestKnowledgeQueryHelpers(t *testing.T) {
	t.Parallel()

	entry := &KnowledgeEntry{
		Content:  "Go memory model",
		Metadata: map[string]interface{}{"title": "Runtime Notes"},
		Tags:     []string{"lang"},
	}
	for _, query := range []string{"memory", "runtime", "LANG"} {
		if !matchKnowledgeQuery(entry, query) {
			t.Errorf("matchKnowledgeQuery(%q) = false", query)
		}
	}
	if matchKnowledgeQuery(entry, "sqlite") {
		t.Error("matchKnowledgeQuery(sqlite) = true")
	}

	if !entryHasAllTags([]string{"a", "b"}, []string{"a"}) {
		t.Error("entryHasAllTags should allow a subset of required tags")
	}
	if !entryHasAllTags([]string{"a", "b"}, nil) {
		t.Error("entryHasAllTags with no requirement should pass")
	}
	if entryHasAllTags([]string{"a"}, []string{"a", "b"}) {
		t.Error("entryHasAllTags should reject a missing tag")
	}
}

func TestSQLiteKnowledgeStoreErrors(t *testing.T) {
	ctx := context.Background()
	ks := NewSQLiteKnowledgeStore(closedSQLite(t))

	tests := []struct {
		name string
		call func() error
	}{
		{"Add", func() error { return ks.Add(ctx, KnowledgeEntry{UserID: "u", Content: "c"}) }},
		{"Get", func() error { _, err := ks.Get(ctx, "id"); return err }},
		{"Search", func() error { _, err := ks.Search(ctx, "u", nil); return err }},
		{"RecordKnowledgeUse", func() error { return ks.RecordKnowledgeUse(ctx, "id") }},
		{"Delete", func() error { return ks.Delete(ctx, "id") }},
		{"Clear", func() error { return ks.Clear(ctx, "u") }},
		{"GetStats", func() error { _, err := ks.GetStats(ctx, "u"); return err }},
		{"GetByTags", func() error { _, err := ks.GetByTags(ctx, "u", []string{"t"}); return err }},
		{"GetByCategory", func() error { _, err := ks.GetByCategory(ctx, "u", "c"); return err }},
		{"Update", func() error { return ks.Update(ctx, KnowledgeEntry{ID: "id"}) }},
	}
	for _, tt := range tests {
		if err := tt.call(); err == nil {
			t.Errorf("%s on a closed database = nil, want error", tt.name)
		}
	}
}
