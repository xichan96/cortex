package stores

import (
	"context"
	"strings"
	"testing"
)

func TestDefaultIndexConfig(t *testing.T) {
	t.Parallel()

	cfg := DefaultIndexConfig()
	if cfg.MaxNodesPerTree != 1000 || cfg.MaxContentPerNode != 5000 {
		t.Errorf("limits = %d/%d", cfg.MaxNodesPerTree, cfg.MaxContentPerNode)
	}
	if !cfg.EnableSummary || cfg.SummaryThreshold != 200 {
		t.Errorf("summary config = %+v", cfg)
	}
	if !cfg.VerificationEnabled || cfg.MinAccuracy != 0.8 || cfg.MaxRetries != 3 {
		t.Errorf("verification config = %+v", cfg)
	}
	if cfg.EnableThinning || cfg.MinNodeTokens != 5000 {
		t.Errorf("thinning config = %+v", cfg)
	}
}

func TestIndexStoreCreateValidation(t *testing.T) {
	t.Parallel()

	store := NewInMemoryIndexStore()
	ctx := context.Background()

	if _, err := store.CreateIndex(ctx, "", "src", "title", nil); err == nil {
		t.Fatal("missing user must error")
	}
	if _, err := store.CreateIndex(ctx, "u", "", "title", nil); err == nil {
		t.Fatal("missing source must error")
	}
}

func TestIndexStoreCreateAndGet(t *testing.T) {
	t.Parallel()

	store := NewInMemoryIndexStore()
	ctx := context.Background()

	nodes := []*IndexNode{
		{Title: "Root", Level: 1},
		{Title: "Child", Level: 2},
	}
	tree, err := store.CreateIndex(ctx, "u", "src", "Title", nodes)
	if err != nil {
		t.Fatal(err)
	}
	if tree.RootID != nodes[0].ID {
		t.Fatalf("RootID = %q, want the parentless node %q", tree.RootID, nodes[0].ID)
	}
	for _, node := range nodes {
		if node.ID == "" {
			t.Error("node ID not generated")
		}
		if node.CreatedAt.IsZero() || node.UpdatedAt.IsZero() {
			t.Error("node timestamps not populated")
		}
	}
	if tree.CreatedAt.IsZero() || tree.UpdatedAt.IsZero() {
		t.Error("tree timestamps not populated")
	}
	if len(tree.Nodes) != 2 {
		t.Fatalf("Nodes = %d, want 2", len(tree.Nodes))
	}

	got, err := store.GetIndex(ctx, "u", "src")
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.Title != "Title" || len(got.Nodes) != 2 {
		t.Fatalf("GetIndex = %+v", got)
	}

	// The returned tree is a clone: mutations must not reach the store.
	for _, node := range got.Nodes {
		node.Title = "mutated"
	}
	again, _ := store.GetIndex(ctx, "u", "src")
	for _, node := range again.Nodes {
		if node.Title == "mutated" {
			t.Fatal("GetIndex exposed stored nodes")
		}
	}

	if missing, err := store.GetIndex(ctx, "missing", "src"); err != nil || missing != nil {
		t.Fatalf("GetIndex(missing user) = (%v, %v)", missing, err)
	}
	if missing, err := store.GetIndex(ctx, "u", "missing"); err != nil || missing != nil {
		t.Fatalf("GetIndex(missing source) = (%v, %v)", missing, err)
	}
}

func TestIndexStoreCreateWithExplicitRoot(t *testing.T) {
	t.Parallel()

	store := NewInMemoryIndexStore()
	ctx := context.Background()

	nodes := []*IndexNode{
		{ID: "root", Title: "Root", Level: 1},
		{ID: "child", Title: "Child", Level: 2, ParentID: "root"},
	}
	tree, err := store.CreateIndex(ctx, "u", "src", "Title", nodes)
	if err != nil {
		t.Fatal(err)
	}
	if tree.RootID != "root" {
		t.Fatalf("RootID = %q, want root", tree.RootID)
	}

	got, _ := store.GetIndex(ctx, "u", "src")
	if len(got.Nodes) != 2 {
		t.Fatalf("nodes = %d", len(got.Nodes))
	}
	if len(got.Nodes["root"].Nodes) != 1 || got.Nodes["root"].Nodes[0].ID != "child" {
		t.Fatalf("child link not rebuilt: %+v", got.Nodes["root"].Nodes)
	}
	if len(got.Nodes["child"].Nodes) != 0 {
		t.Fatalf("leaf should have an empty child slice, got %d", len(got.Nodes["child"].Nodes))
	}
}

func TestIndexStoreUpdateAndDelete(t *testing.T) {
	t.Parallel()

	store := NewInMemoryIndexStore()
	ctx := context.Background()

	if err := store.UpdateIndex(ctx, &IndexTree{UserID: "u", SourceID: "src"}); err == nil {
		t.Fatal("updating a missing user index must error")
	}

	tree, _ := store.CreateIndex(ctx, "u", "src", "Old", nil)
	if err := store.UpdateIndex(ctx, &IndexTree{UserID: "u", SourceID: "missing"}); err == nil {
		t.Fatal("updating a missing source index must error")
	}

	before := tree.UpdatedAt
	tree.Title = "New"
	if err := store.UpdateIndex(ctx, tree); err != nil {
		t.Fatal(err)
	}
	got, _ := store.GetIndex(ctx, "u", "src")
	if got.Title != "New" {
		t.Fatalf("Title = %q, want New", got.Title)
	}
	if !got.UpdatedAt.After(before) && !got.UpdatedAt.Equal(before) {
		t.Errorf("UpdatedAt went backwards: %v -> %v", before, got.UpdatedAt)
	}

	if err := store.DeleteIndex(ctx, "u", "src"); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.GetIndex(ctx, "u", "src"); got != nil {
		t.Fatal("DeleteIndex left the tree behind")
	}
	// Deleting a missing index is a no-op.
	if err := store.DeleteIndex(ctx, "u", "src"); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteIndex(ctx, "nobody", "src"); err != nil {
		t.Fatal(err)
	}
}

func TestIndexStoreSearch(t *testing.T) {
	t.Parallel()

	store := NewInMemoryIndexStore()
	ctx := context.Background()

	if result, err := store.SearchIndex(ctx, "nobody", "query", 0); err != nil {
		t.Fatal(err)
	} else if result.Total != 0 || len(result.Nodes) != 0 || result.Query != "query" {
		t.Fatalf("empty search = %+v", result)
	}

	_, err := store.CreateIndex(ctx, "u", "src", "Doc", []*IndexNode{
		{ID: "a", Title: "Alpha", Content: "hello world", Level: 1},
		{ID: "b", Title: "Beta", Content: "nothing", Summary: "world summary", Level: 2},
		{ID: "c", Title: "Gamma", PrefixSummary: "world prefix", Level: 3},
		{ID: "d", Title: "Delta", Tags: []string{"WorldTag"}, Level: 4},
	})
	if err != nil {
		t.Fatal(err)
	}

	result, err := store.SearchIndex(ctx, "u", "world", 0)
	if err != nil {
		t.Fatal(err)
	}
	if result.Total != 4 || len(result.Nodes) != 4 {
		t.Fatalf("search = %d/%d, want 4/4", len(result.Nodes), result.Total)
	}
	for i := 1; i < len(result.Nodes); i++ {
		if result.Nodes[i-1].Level > result.Nodes[i].Level {
			t.Fatalf("results not sorted by level: %+v", result.Nodes)
		}
	}
	for _, node := range result.Nodes {
		if node.Content != "" {
			t.Errorf("search result leaked content for %q", node.Title)
		}
		if node.Nodes != nil {
			t.Errorf("search result leaked children for %q", node.Title)
		}
	}

	limited, _ := store.SearchIndex(ctx, "u", "world", 2)
	if len(limited.Nodes) != 2 || limited.Total != 4 {
		t.Fatalf("limited search = %d/%d, want 2/4", len(limited.Nodes), limited.Total)
	}

	none, _ := store.SearchIndex(ctx, "u", "absent", 10)
	if none.Total != 0 {
		t.Fatalf("absent search total = %d", none.Total)
	}
}

func TestIndexStoreGetAllIndexes(t *testing.T) {
	t.Parallel()

	store := NewInMemoryIndexStore()
	ctx := context.Background()
	_, _ = store.CreateIndex(ctx, "u", "a", "A", nil)
	_, _ = store.CreateIndex(ctx, "u", "b", "B", nil)
	_, _ = store.CreateIndex(ctx, "other", "c", "C", nil)

	all, err := store.GetAllIndexes(ctx, "u")
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 {
		t.Fatalf("GetAllIndexes = %d, want 2", len(all))
	}
	if none, _ := store.GetAllIndexes(ctx, "nobody"); len(none) != 0 {
		t.Fatalf("GetAllIndexes(nobody) = %d", len(none))
	}
}

func TestIndexStoreNodeOperations(t *testing.T) {
	t.Parallel()

	store := NewInMemoryIndexStore()
	ctx := context.Background()

	if err := store.AddNode(ctx, "u", "src", &IndexNode{Title: "x"}, ""); err == nil {
		t.Fatal("AddNode to a missing index must error")
	}
	if err := store.RemoveNode(ctx, "u", "src", "x"); err == nil {
		t.Fatal("RemoveNode on a missing index must error")
	}
	if err := store.UpdateNode(ctx, "u", "src", &IndexNode{ID: "x"}); err == nil {
		t.Fatal("UpdateNode on a missing index must error")
	}

	_, _ = store.CreateIndex(ctx, "u", "src", "Doc", []*IndexNode{
		{ID: "root", Title: "Root", Level: 1},
	})

	child := &IndexNode{Title: "Child", Level: 2}
	if err := store.AddNode(ctx, "u", "src", child, "root"); err != nil {
		t.Fatal(err)
	}
	if child.ID == "" {
		t.Error("AddNode should generate an ID")
	}
	if child.ParentID != "root" {
		t.Errorf("ParentID = %q, want root", child.ParentID)
	}

	got, _ := store.GetIndex(ctx, "u", "src")
	if len(got.Nodes) != 2 {
		t.Fatalf("nodes after AddNode = %d, want 2", len(got.Nodes))
	}
	if len(got.Nodes["root"].Nodes) != 1 || got.Nodes["root"].Nodes[0].ID != child.ID {
		t.Fatalf("parent link missing: %+v", got.Nodes["root"].Nodes)
	}

	// Adding under an unknown parent still stores the node, without a link.
	orphan := &IndexNode{ID: "orphan", Title: "Orphan", Level: 2}
	if err := store.AddNode(ctx, "u", "src", orphan, "missing-parent"); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.GetIndex(ctx, "u", "src"); got.Nodes["orphan"] == nil {
		t.Fatal("orphan node not stored")
	}

	if err := store.UpdateNode(ctx, "u", "src", &IndexNode{ID: "missing"}); err == nil {
		t.Fatal("updating a missing node must error")
	}
	// Update the orphan rather than the root so the root keeps its child link
	// for the recursive-delete assertions below.
	if err := store.UpdateNode(ctx, "u", "src", &IndexNode{ID: "orphan", Title: "Renamed", Level: 2}); err != nil {
		t.Fatal(err)
	}
	got, _ = store.GetIndex(ctx, "u", "src")
	if got.Nodes["orphan"].Title != "Renamed" {
		t.Fatalf("orphan title = %q, want Renamed", got.Nodes["orphan"].Title)
	}

	// Removing the root removes its subtree recursively.
	if err := store.RemoveNode(ctx, "u", "src", "missing"); err == nil {
		t.Fatal("removing a missing node must error")
	}
	if err := store.RemoveNode(ctx, "u", "src", "root"); err != nil {
		t.Fatal(err)
	}
	got, _ = store.GetIndex(ctx, "u", "src")
	if got.Nodes["root"] != nil {
		t.Fatal("root node not removed")
	}
	if got.Nodes[child.ID] != nil {
		t.Fatal("child node not removed recursively")
	}
	if got.Nodes["orphan"] == nil {
		t.Fatal("unrelated node was removed")
	}
}

func TestDeepCopyIndexNodeFlat(t *testing.T) {
	t.Parallel()

	if got := deepCopyIndexNodeFlat(nil); got != nil {
		t.Fatalf("nil copy = %+v", got)
	}

	original := &IndexNode{
		ID: "a", Title: "Title",
		Metadata: map[string]interface{}{"k": "v"},
		Tags:     []string{"t"},
		Nodes:    []*IndexNode{{ID: "child"}},
	}
	cp := deepCopyIndexNodeFlat(original)
	if cp.ID != "a" || cp.Metadata["k"] != "v" || len(cp.Tags) != 1 {
		t.Fatalf("copy = %+v", cp)
	}
	if cp.Nodes != nil {
		t.Error("deepCopyIndexNodeFlat should drop children")
	}
	cp.Metadata["k"] = "changed"
	cp.Tags[0] = "changed"
	if original.Metadata["k"] != "v" || original.Tags[0] != "t" {
		t.Error("copy shares metadata or tags with the original")
	}
}

func TestMarkdownParserParse(t *testing.T) {
	t.Parallel()

	content := strings.Join([]string{
		"# Title",
		"intro",
		"## Section",
		"text",
		"```go",
		"# not a heading",
		"```",
		"### Sub",
		"more",
		"# Second",
	}, "\n")

	nodes := NewMarkdownParser().Parse(content)
	if len(nodes) != 4 {
		t.Fatalf("parsed %d nodes, want 4: %+v", len(nodes), nodes)
	}

	title, section, sub, second := nodes[0], nodes[1], nodes[2], nodes[3]
	if title.Title != "Title" || title.Level != 1 || title.StartLine != 1 {
		t.Errorf("title = %+v", title)
	}
	if section.Title != "Section" || section.Level != 2 || section.ParentID != title.ID {
		t.Errorf("section = %+v", section)
	}
	if len(title.Nodes) != 1 || title.Nodes[0].ID != section.ID {
		t.Errorf("title children = %+v", title.Nodes)
	}
	if sub.Title != "Sub" || sub.Level != 3 || sub.ParentID != section.ID {
		t.Errorf("sub = %+v", sub)
	}
	if second.Title != "Second" || second.ParentID != "" {
		t.Errorf("second = %+v", second)
	}
	// Title and Section are closed when "Second" starts (line index 9 -> line 10).
	if title.EndLine != 9 || section.EndLine != 9 || sub.EndLine != 9 {
		t.Errorf("end lines = %d/%d/%d, want 9", title.EndLine, section.EndLine, sub.EndLine)
	}
	if second.EndLine != 10 {
		t.Errorf("second EndLine = %d, want 10", second.EndLine)
	}
	for _, node := range nodes {
		if node.Metadata == nil || node.Tags == nil || node.Nodes == nil {
			t.Errorf("node %q has nil collections", node.Title)
		}
	}
}

func TestMarkdownParserExtractNodeContent(t *testing.T) {
	t.Parallel()

	content := "# A\nline a\n# B\nline b\n"
	parser := NewMarkdownParser()
	nodes := parser.Parse(content)
	if len(nodes) != 2 {
		t.Fatalf("nodes = %d", len(nodes))
	}
	a, b := nodes[0], nodes[1]

	if got := parser.ExtractNodeContent(content, a, b); got != "# A\nline a" {
		t.Fatalf("extract before next = %q", got)
	}
	if got := parser.ExtractNodeContent(content, b, nil); got != "# B\nline b" {
		t.Fatalf("extract last = %q", got)
	}

	// Explicit EndLine is used when there is no next node.
	manual := &IndexNode{StartLine: 2, EndLine: 2}
	if got := parser.ExtractNodeContent(content, manual, nil); got != "line a" {
		t.Fatalf("extract with EndLine = %q", got)
	}
	// Out-of-range start yields empty.
	if got := parser.ExtractNodeContent(content, &IndexNode{StartLine: 99}, nil); got != "" {
		t.Fatalf("out-of-range start = %q", got)
	}
	// End is clamped to the line count.
	if got := parser.ExtractNodeContent(content, &IndexNode{StartLine: 1, EndLine: 99}, nil); got != strings.TrimSpace(content) {
		t.Fatalf("clamped extract = %q", got)
	}
}

func TestRebuildMarkdownHierarchy(t *testing.T) {
	t.Parallel()

	nodes := []*IndexNode{
		{ID: "a", Level: 1, Nodes: []*IndexNode{{ID: "stale"}}, ParentID: "stale"},
		{ID: "b", Level: 2},
		{ID: "c", Level: 2},
		{ID: "d", Level: 1},
	}
	RebuildMarkdownHierarchy(nodes)

	if nodes[0].ParentID != "" || nodes[3].ParentID != "" {
		t.Errorf("level-1 nodes should not have parents")
	}
	if nodes[1].ParentID != "a" || nodes[2].ParentID != "a" {
		t.Errorf("level-2 parents = %q/%q", nodes[1].ParentID, nodes[2].ParentID)
	}
	if len(nodes[0].Nodes) != 2 || nodes[0].Nodes[0].ID != "b" || nodes[0].Nodes[1].ID != "c" {
		t.Errorf("children = %+v", nodes[0].Nodes)
	}
	for _, node := range nodes {
		if node.ParentID == "stale" {
			t.Error("stale parent link survived")
		}
	}
}

func TestMarkdownDescendantIndices(t *testing.T) {
	t.Parallel()

	nodes := []*IndexNode{
		{Level: 1},
		{Level: 2},
		{Level: 3},
		{Level: 2},
		{Level: 1},
	}
	got := markdownDescendantIndices(nodes, 0)
	if len(got) != 3 || got[0] != 1 || got[1] != 2 || got[2] != 3 {
		t.Fatalf("descendants = %v", got)
	}
	got = markdownDescendantIndices(nodes, 1)
	if len(got) != 1 || got[0] != 2 {
		t.Fatalf("section descendants = %v", got)
	}
	if got := markdownDescendantIndices(nodes, 4); len(got) != 0 {
		t.Fatalf("last node descendants = %v", got)
	}
}

func TestThinMarkdownIndexNodesNoop(t *testing.T) {
	t.Parallel()

	nodes := []*IndexNode{{ID: "a", Content: "short", Level: 1}}
	if got := ThinMarkdownIndexNodes(nodes, 0); len(got) != len(nodes) || got[0] != nodes[0] {
		t.Fatal("minTokens <= 0 should return nodes unchanged")
	}
	if got := ThinMarkdownIndexNodes(nil, 100); len(got) != 0 {
		t.Fatalf("nil nodes = %v", got)
	}
}

func TestThinMarkdownIndexNodesMergesSmallSubtrees(t *testing.T) {
	t.Parallel()

	nodes := []*IndexNode{
		{ID: "a", Level: 1, Content: "small parent"},
		{ID: "b", Level: 2, Content: "small child"},
		{ID: "c", Level: 1, Content: strings.Repeat("large ", 1000)},
	}
	thinned := ThinMarkdownIndexNodes(nodes, 1000)
	if len(thinned) != 2 {
		t.Fatalf("thinned nodes = %d, want 2", len(thinned))
	}
	if thinned[0].ID != "a" || thinned[1].ID != "c" {
		t.Fatalf("thinned order = %q/%q", thinned[0].ID, thinned[1].ID)
	}
	if thinned[0].Content != "small parent\n\nsmall child" {
		t.Fatalf("merged content = %q", thinned[0].Content)
	}
	if len(thinned[0].Nodes) != 0 {
		t.Errorf("merged node should have no children: %+v", thinned[0].Nodes)
	}
	if thinned[1].Content != nodes[2].Content {
		t.Error("large node content was modified")
	}
}
