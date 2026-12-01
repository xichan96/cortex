package sqlite

import (
	"context"
	"testing"
)

func TestSQLitePreferenceStoreCRUD(t *testing.T) {
	ctx := context.Background()
	ps := NewSQLitePreferenceStore(newTempSQLite(t))

	original := Preference{
		UserID:   "u1",
		Key:      "theme",
		Value:    "dark",
		Priority: PriorityHigh,
		Metadata: map[string]string{"tags": "go"},
	}
	if err := ps.Set(ctx, original); err != nil {
		t.Fatalf("Set: %v", err)
	}
	got, err := ps.Get(ctx, "u1", "", "theme")
	if err != nil || got == nil {
		t.Fatalf("Get = %+v, %v", got, err)
	}
	if got.ID == "" || got.Category != "default" {
		t.Fatalf("defaults not applied: %+v", got)
	}
	if got.Value != "dark" || got.Priority != PriorityHigh {
		t.Fatalf("stored preference = %+v", got)
	}
	if got.Metadata["tags"] != "go" {
		t.Fatalf("metadata = %v", got.Metadata)
	}
	if got.CreatedAt.IsZero() || got.UpdatedAt.IsZero() {
		t.Fatalf("timestamps not set: %+v", got)
	}

	// Re-setting the same (user, category, key) replaces the row.
	if err := ps.Set(ctx, Preference{
		ID: got.ID, UserID: "u1", Category: "default", Key: "theme",
		Value: "light", Priority: PriorityLow, CreatedAt: got.CreatedAt,
	}); err != nil {
		t.Fatalf("Set (replace): %v", err)
	}
	got, _ = ps.Get(ctx, "u1", "default", "theme")
	if got.Value != "light" || got.Priority != PriorityLow {
		t.Fatalf("replaced preference = %+v", got)
	}

	if missing, err := ps.Get(ctx, "u1", "default", "nope"); err != nil || missing != nil {
		t.Fatalf("missing preference = %+v, %v", missing, err)
	}

	if err := ps.Set(ctx, Preference{UserID: "u1", Category: "ui", Key: "lang", Value: "go"}); err != nil {
		t.Fatalf("Set second category: %v", err)
	}
	if list, err := ps.GetByUser(ctx, "u1"); err != nil || len(list) != 2 {
		t.Fatalf("GetByUser = %v, %v", list, err)
	}
	if list, err := ps.GetByUser(ctx, "nobody"); err != nil || len(list) != 0 {
		t.Fatalf("GetByUser(unknown) = %v, %v", list, err)
	}
	if list, err := ps.GetByCategory(ctx, "u1", ""); err != nil || len(list) != 1 {
		t.Fatalf("GetByCategory(default) = %v, %v", list, err)
	}
	if list, err := ps.GetByCategory(ctx, "u1", "ui"); err != nil || len(list) != 1 {
		t.Fatalf("GetByCategory(ui) = %v, %v", list, err)
	}

	all, err := ps.GetAllAsMap(ctx, "u1")
	if err != nil || all["default.theme"] != "light" || all["ui.lang"] != "go" {
		t.Fatalf("GetAllAsMap = %v, %v", all, err)
	}

	if err := ps.Delete(ctx, "u1", "", "theme"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if got, _ := ps.Get(ctx, "u1", "default", "theme"); got != nil {
		t.Fatalf("preference still present after delete: %+v", got)
	}
	if err := ps.Delete(ctx, "u1", "default", "missing"); err != nil {
		t.Fatalf("Delete(missing) = %v", err)
	}

	if err := ps.Clear(ctx, "u1"); err != nil {
		t.Fatalf("Clear: %v", err)
	}
	if list, _ := ps.GetByUser(ctx, "u1"); len(list) != 0 {
		t.Fatalf("preferences remain after clear: %v", list)
	}
}

func TestSQLitePreferenceStoreSearch(t *testing.T) {
	ctx := context.Background()
	ps := NewSQLitePreferenceStore(newTempSQLite(t))

	seed := []Preference{
		{UserID: "u1", Category: "default", Key: "a", Value: "alpha", Priority: PriorityHigh, Metadata: map[string]string{"tags": "go"}},
		{UserID: "u1", Category: "default", Key: "b", Value: "beta", Priority: PriorityMedium, Metadata: map[string]string{"tags": "rust"}},
		{UserID: "u1", Category: "cat2", Key: "c", Value: "gamma", Priority: PriorityLow},
		{UserID: "u1", Category: "cat2", Key: "d", Value: "delta alpha", Priority: PriorityMedium},
		{UserID: "other", Category: "default", Key: "z", Value: "alpha", Priority: PriorityHigh},
	}
	for _, p := range seed {
		if err := ps.Set(ctx, p); err != nil {
			t.Fatalf("seed %s: %v", p.Key, err)
		}
	}

	t.Run("all", func(t *testing.T) {
		res, err := ps.Search(ctx, "u1", nil)
		if err != nil {
			t.Fatal(err)
		}
		if res.Total != 4 || len(res.Items) != 4 || res.HasMore {
			t.Fatalf("result = %+v", res)
		}
		if res.Items[0].Priority != PriorityHigh {
			t.Fatalf("items not ordered by priority: %+v", res.Items)
		}
	})

	t.Run("query matches key or value", func(t *testing.T) {
		res, err := ps.Search(ctx, "u1", &SearchOptions{Query: "ALPHA"})
		if err != nil {
			t.Fatal(err)
		}
		if res.Total != 2 {
			t.Fatalf("query result total = %d, want 2", res.Total)
		}
	})

	t.Run("category", func(t *testing.T) {
		res, err := ps.Search(ctx, "u1", &SearchOptions{Category: "cat2"})
		if err != nil {
			t.Fatal(err)
		}
		if res.Total != 2 {
			t.Fatalf("category total = %d, want 2", res.Total)
		}
	})

	t.Run("priority", func(t *testing.T) {
		min := PriorityMedium
		res, err := ps.Search(ctx, "u1", &SearchOptions{Priority: &min})
		if err != nil {
			t.Fatal(err)
		}
		if res.Total != 3 {
			t.Fatalf("priority total = %d, want 3", res.Total)
		}
	})

	t.Run("tags", func(t *testing.T) {
		res, err := ps.Search(ctx, "u1", &SearchOptions{Tags: []string{"rust"}})
		if err != nil {
			t.Fatal(err)
		}
		if res.Total != 1 || res.Items[0].Key != "b" {
			t.Fatalf("tag result = %+v", res)
		}
		res, err = ps.Search(ctx, "u1", &SearchOptions{Tags: []string{"missing"}})
		if err != nil {
			t.Fatal(err)
		}
		if res.Total != 0 || len(res.Items) != 0 {
			t.Fatalf("non-matching tag result = %+v", res)
		}
	})

	t.Run("pagination", func(t *testing.T) {
		res, err := ps.Search(ctx, "u1", &SearchOptions{Limit: 2})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Items) != 2 || res.Total != 4 || !res.HasMore {
			t.Fatalf("limit result = %+v", res)
		}
		res, err = ps.Search(ctx, "u1", &SearchOptions{Limit: 2, Offset: 3})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Items) != 1 || res.HasMore {
			t.Fatalf("offset result = %+v", res)
		}
		res, err = ps.Search(ctx, "u1", &SearchOptions{Offset: 10})
		if err != nil {
			t.Fatal(err)
		}
		if res.Items != nil || res.Total != 4 {
			t.Fatalf("out-of-range offset result = %+v", res)
		}
	})
}

func TestSQLitePreferenceStoreErrors(t *testing.T) {
	ctx := context.Background()
	ps := NewSQLitePreferenceStore(closedSQLite(t))

	tests := []struct {
		name string
		call func() error
	}{
		{"Set", func() error { return ps.Set(ctx, Preference{UserID: "u", Key: "k", Value: "v"}) }},
		{"Get", func() error { _, err := ps.Get(ctx, "u", "c", "k"); return err }},
		{"GetByUser", func() error { _, err := ps.GetByUser(ctx, "u"); return err }},
		{"GetByCategory", func() error { _, err := ps.GetByCategory(ctx, "u", "c"); return err }},
		{"Delete", func() error { return ps.Delete(ctx, "u", "c", "k") }},
		{"Clear", func() error { return ps.Clear(ctx, "u") }},
		{"Search", func() error { _, err := ps.Search(ctx, "u", nil); return err }},
		{"GetAllAsMap", func() error { _, err := ps.GetAllAsMap(ctx, "u"); return err }},
	}
	for _, tt := range tests {
		if err := tt.call(); err == nil {
			t.Errorf("%s on a closed database = nil, want error", tt.name)
		}
	}
}
