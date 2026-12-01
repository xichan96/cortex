package sqlite

import (
	"context"
	"testing"
)

func newTestIndexTree(t *testing.T, is *SQLiteIndexStore) *IndexTree {
	t.Helper()
	nodes := []*IndexNode{
		{ID: "n1", Title: "Intro", Level: 1, StartLine: 1, EndLine: 2, Content: "intro text", Summary: "sum", Tags: []string{"doc"}, Metadata: map[string]interface{}{"k": "v"}},
		{Title: "Child", Level: 2, StartLine: 3, Content: "child text", ParentID: "n1"},
	}
	tree, err := is.CreateIndex(context.Background(), "u1", "src", "Doc", nodes)
	if err != nil {
		t.Fatalf("CreateIndex: %v", err)
	}
	return tree
}

func TestSQLiteIndexStoreCRUD(t *testing.T) {
	ctx := context.Background()
	is := NewSQLiteIndexStore(newTempSQLite(t))

	tree := newTestIndexTree(t, is)
	if tree.ID == "" || tree.RootID != "n1" || tree.UserID != "u1" || tree.SourceID != "src" || tree.Title != "Doc" {
		t.Fatalf("tree = %+v", tree)
	}
	if len(tree.Nodes) != 2 {
		t.Fatalf("nodes = %d, want 2", len(tree.Nodes))
	}

	got, err := is.GetIndex(ctx, "u1", "src")
	if err != nil || got == nil {
		t.Fatalf("GetIndex = %+v, %v", got, err)
	}
	if got.Title != "Doc" || len(got.Nodes) != 2 {
		t.Fatalf("reloaded tree = %+v", got)
	}
	if got.Nodes["n1"].Nodes == nil || len(got.Nodes["n1"].Nodes) != 1 {
		t.Fatalf("child not attached on reload: %+v", got.Nodes["n1"])
	}
	for _, n := range got.Nodes {
		if n.Nodes == nil {
			t.Fatalf("node %s has nil children slice", n.ID)
		}
	}
	withMeta := got.Nodes["n1"]
	if withMeta.Content != "intro text" || withMeta.Summary != "sum" || len(withMeta.Tags) != 1 || withMeta.Metadata["k"] != "v" {
		t.Fatalf("node fields not round-tripped: %+v", withMeta)
	}

	if missing, err := is.GetIndex(ctx, "u1", "missing"); err != nil || missing != nil {
		t.Fatalf("GetIndex(missing) = %+v, %v", missing, err)
	}

	// A second index for the same (user, source) violates the unique key and
	// must not corrupt the existing tree.
	if _, err := is.CreateIndex(ctx, "u1", "src", "Other", []*IndexNode{{Title: "x", Level: 1}}); err == nil {
		t.Fatal("duplicate CreateIndex = nil, want unique-constraint error")
	}
	got, _ = is.GetIndex(ctx, "u1", "src")
	if got.Title != "Doc" || len(got.Nodes) != 2 {
		t.Fatalf("tree changed after failed create: %+v", got)
	}

	got.Title = "Renamed"
	if err := is.UpdateIndex(ctx, got); err != nil {
		t.Fatalf("UpdateIndex: %v", err)
	}
	got, _ = is.GetIndex(ctx, "u1", "src")
	if got.Title != "Renamed" {
		t.Fatalf("UpdateIndex did not persist title: %q", got.Title)
	}

	all, err := is.GetAllIndexes(ctx, "u1")
	if err != nil || len(all) != 1 {
		t.Fatalf("GetAllIndexes = %v, %v", all, err)
	}
	if all, err := is.GetAllIndexes(ctx, "nobody"); err != nil || len(all) != 0 {
		t.Fatalf("GetAllIndexes(unknown) = %v, %v", all, err)
	}

	if err := is.DeleteIndex(ctx, "u1", "src"); err != nil {
		t.Fatalf("DeleteIndex: %v", err)
	}
	if got, _ := is.GetIndex(ctx, "u1", "src"); got != nil {
		t.Fatalf("index survived delete: %+v", got)
	}
	if err := is.DeleteIndex(ctx, "u1", "src"); err != nil {
		t.Fatalf("DeleteIndex(missing) = %v, want nil", err)
	}
}

func TestSQLiteIndexStoreSearch(t *testing.T) {
	ctx := context.Background()
	is := NewSQLiteIndexStore(newTempSQLite(t))
	newTestIndexTree(t, is)
	_, err := is.CreateIndex(ctx, "u2", "other", "Other", []*IndexNode{
		{Title: "Unrelated", Level: 1, StartLine: 1, Content: "nothing here"},
	})
	if err != nil {
		t.Fatal(err)
	}

	res, err := is.SearchIndex(ctx, "u1", "child", 10)
	if err != nil {
		t.Fatalf("SearchIndex: %v", err)
	}
	if res.Total != 1 || len(res.Nodes) != 1 || res.Nodes[0].Title != "Child" || res.Query != "child" {
		t.Fatalf("search result = %+v", res)
	}

	res, err = is.SearchIndex(ctx, "u1", "intro", 0) // limit <= 0 defaults to 10
	if err != nil {
		t.Fatal(err)
	}
	if res.Total != 1 || res.Nodes[0].Title != "Intro" {
		t.Fatalf("content search = %+v", res)
	}

	res, err = is.SearchIndex(ctx, "u1", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if res.Total != 2 {
		t.Fatalf("empty query total = %d, want 2", res.Total)
	}

	res, err = is.SearchIndex(ctx, "u1", "no-match", 10)
	if err != nil {
		t.Fatal(err)
	}
	if res.Total != 0 || len(res.Nodes) != 0 {
		t.Fatalf("no-match result = %+v", res)
	}
}

func TestSQLiteIndexStoreNodes(t *testing.T) {
	ctx := context.Background()
	is := NewSQLiteIndexStore(newTempSQLite(t))
	newTestIndexTree(t, is)

	if err := is.AddNode(ctx, "u1", "missing", &IndexNode{Title: "x"}, ""); err == nil {
		t.Fatal("AddNode for a missing index = nil, want error")
	}
	if err := is.AddNode(ctx, "u1", "src", &IndexNode{ID: "extra", Title: "Extra", Level: 2, StartLine: 4}, "n1"); err != nil {
		t.Fatalf("AddNode: %v", err)
	}
	tree, _ := is.GetIndex(ctx, "u1", "src")
	if len(tree.Nodes) != 3 || tree.Nodes["extra"] == nil || tree.Nodes["extra"].ParentID != "n1" {
		t.Fatalf("tree after AddNode = %+v", tree.Nodes)
	}

	if err := is.UpdateNode(ctx, "u1", "src", &IndexNode{ID: "extra", Title: "Extra2", Content: "updated", Tags: []string{"t"}}); err != nil {
		t.Fatalf("UpdateNode: %v", err)
	}
	tree, _ = is.GetIndex(ctx, "u1", "src")
	if tree.Nodes["extra"].Title != "Extra2" || tree.Nodes["extra"].Content != "updated" {
		t.Fatalf("UpdateNode not persisted: %+v", tree.Nodes["extra"])
	}
	if err := is.UpdateNode(ctx, "u1", "src", &IndexNode{ID: "missing", Title: "x"}); err == nil {
		t.Fatal("UpdateNode for a missing node = nil, want error")
	}

	if err := is.RemoveNode(ctx, "u1", "src", "missing"); err == nil {
		t.Fatal("RemoveNode for a missing node = nil, want error")
	}
	// Removing the root recursively removes its descendants, including the
	// node added under it above.
	if err := is.RemoveNode(ctx, "u1", "src", "n1"); err != nil {
		t.Fatalf("RemoveNode: %v", err)
	}
	tree, _ = is.GetIndex(ctx, "u1", "src")
	if len(tree.Nodes) != 0 {
		t.Fatalf("tree after recursive removal = %+v", tree.Nodes)
	}
}

func TestSQLiteIndexStoreErrors(t *testing.T) {
	ctx := context.Background()
	is := NewSQLiteIndexStore(closedSQLite(t))

	tests := []struct {
		name string
		call func() error
	}{
		{"CreateIndex", func() error {
			_, err := is.CreateIndex(ctx, "u", "s", "t", []*IndexNode{{Title: "n"}})
			return err
		}},
		{"GetIndex", func() error { _, err := is.GetIndex(ctx, "u", "s"); return err }},
		{"DeleteIndex", func() error { return is.DeleteIndex(ctx, "u", "s") }},
		{"SearchIndex", func() error { _, err := is.SearchIndex(ctx, "u", "q", 1); return err }},
		{"GetAllIndexes", func() error { _, err := is.GetAllIndexes(ctx, "u"); return err }},
		{"UpdateIndex", func() error { return is.UpdateIndex(ctx, &IndexTree{UserID: "u", SourceID: "s"}) }},
		{"AddNode", func() error { return is.AddNode(ctx, "u", "s", &IndexNode{Title: "n"}, "") }},
		{"RemoveNode", func() error { return is.RemoveNode(ctx, "u", "s", "n") }},
		{"UpdateNode", func() error { return is.UpdateNode(ctx, "u", "s", &IndexNode{ID: "n"}) }},
	}
	for _, tt := range tests {
		if err := tt.call(); err == nil {
			t.Errorf("%s on a closed database = nil, want error", tt.name)
		}
	}
}
