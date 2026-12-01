package search

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/xichan96/cortex/pkg/memkit/stores"
	"github.com/xichan96/cortex/pkg/memkit/typescore"
)

// scriptedLLM answers Chat by inspecting the system/user prompts, so one fake
// can serve tag extraction, summarisation and verification calls.
type scriptedLLM struct {
	handler  func(system, user string) (string, error)
	calls    int
	lastUser string
}

func (s *scriptedLLM) Chat(_ context.Context, messages []typescore.Message) (typescore.Message, error) {
	s.calls++
	var system, user string
	for _, m := range messages {
		if m.Role == "system" {
			system = m.Content
		} else {
			user = m.Content
		}
	}
	s.lastUser = user
	if s.handler == nil {
		return typescore.Message{}, nil
	}
	reply, err := s.handler(system, user)
	return typescore.Message{Role: "assistant", Content: reply}, err
}

func (s *scriptedLLM) ChatWithTools(ctx context.Context, messages []typescore.Message, _ []typescore.Tool) (typescore.Message, error) {
	return s.Chat(ctx, messages)
}

func roleAwareLLM(rejectedTitle string) *scriptedLLM {
	return &scriptedLLM{handler: func(system, user string) (string, error) {
		switch {
		case strings.Contains(system, "extracts tags"):
			return `["go", "doc"]`, nil
		case strings.Contains(system, "summarizes content"):
			return "SUM", nil
		case strings.Contains(user, "Check if this section title"):
			if rejectedTitle != "" && strings.Contains(user, "Title: "+rejectedTitle) {
				return `{"valid": false, "reason": "not present"}`, nil
			}
			return `{"valid": true}`, nil
		}
		return "", errors.New("unexpected prompt")
	}}
}

func TestIndexBuilderWithLLM(t *testing.T) {
	ctx := context.Background()
	cfg := &stores.IndexConfig{
		EnableSummary:       true,
		SummaryThreshold:    1,
		VerificationEnabled: true,
	}
	builder := NewIndexBuilderWithStore(roleAwareLLM("Child2"), cfg, stores.NewInMemoryIndexStore())

	content := "# Root\nowner text\n## Child1\nfirst child\n## Child2\nsecond child"
	tree, err := builder.BuildFromMarkdown(ctx, "user1", "doc1", "Doc", content)
	if err != nil {
		t.Fatalf("BuildFromMarkdown: %v", err)
	}

	// Child2 is rejected by verification, so only Root and Child1 survive.
	if len(tree.Nodes) != 2 {
		t.Fatalf("len(tree.Nodes) = %d, want 2 (%+v)", len(tree.Nodes), tree.Nodes)
	}
	var root *IndexNode
	for _, n := range tree.Nodes {
		if n.Title == "Root" {
			root = n
		}
	}
	if root == nil {
		t.Fatalf("root node missing: %+v", tree.Nodes)
	}
	if len(root.Nodes) != 1 || root.Nodes[0].Title != "Child1" {
		t.Fatalf("root children = %+v, want only Child1", root.Nodes)
	}
	if got := strings.Join(root.Tags, ","); !strings.Contains(got, "go") {
		t.Fatalf("root tags = %v, want extracted tags", root.Tags)
	}
	if root.PrefixSummary != "SUM" {
		t.Fatalf("root PrefixSummary = %q, want SUM", root.PrefixSummary)
	}
	if root.Nodes[0].Summary != "SUM" {
		t.Fatalf("leaf Summary = %q, want SUM", root.Nodes[0].Summary)
	}
}

func TestIndexBuilderLLMErrorFallback(t *testing.T) {
	ctx := context.Background()
	cfg := &stores.IndexConfig{
		EnableSummary:       true,
		SummaryThreshold:    1,
		VerificationEnabled: true,
	}
	failing := &scriptedLLM{handler: func(string, string) (string, error) {
		return "", errors.New("llm down")
	}}
	builder := NewIndexBuilderWithStore(failing, cfg, stores.NewInMemoryIndexStore())

	content := "# Root\nbody\n## Child\nmore body"
	tree, err := builder.BuildFromMarkdown(ctx, "u", "s", "t", content)
	if err != nil {
		t.Fatalf("BuildFromMarkdown: %v", err)
	}
	// Verification errors keep nodes, tag extraction yields nothing, and
	// summaries fall back to the raw content.
	if len(tree.Nodes) != 2 {
		t.Fatalf("len(tree.Nodes) = %d, want 2", len(tree.Nodes))
	}
	for _, n := range tree.Nodes {
		if len(n.Tags) != 0 {
			t.Fatalf("node %q has tags %v, want none", n.Title, n.Tags)
		}
		if n.Summary == "" && n.PrefixSummary == "" {
			t.Fatalf("node %q missing summary fallback", n.Title)
		}
	}
}

func TestIndexBuilderSummaryTruncation(t *testing.T) {
	ctx := context.Background()
	cfg := &stores.IndexConfig{EnableSummary: true, SummaryThreshold: 1, VerificationEnabled: false}
	builder := NewIndexBuilderWithStore(nil, cfg, stores.NewInMemoryIndexStore())

	long := strings.Repeat("a", 300)
	tree, err := builder.BuildFromMarkdown(ctx, "u", "s", "t", "# Root\n"+long)
	if err != nil {
		t.Fatalf("BuildFromMarkdown: %v", err)
	}
	for _, n := range tree.Nodes {
		s := n.Summary
		if s == "" {
			s = n.PrefixSummary
		}
		if len(s) != 200 {
			t.Fatalf("node %q summary length = %d, want 200", n.Title, len(s))
		}
	}
}

func TestIndexBuilderHelperFallbacks(t *testing.T) {
	ctx := context.Background()
	builder := NewIndexBuilder(nil, nil)

	if got := builder.generateSummary(ctx, "short"); got != "short" {
		t.Fatalf("generateSummary(nil llm, short) = %q", got)
	}
	long := strings.Repeat("b", 300)
	if got := builder.generateSummary(ctx, long); len(got) != 200 {
		t.Fatalf("generateSummary(nil llm, long) length = %d, want 200", len(got))
	}
	if tags := builder.extractTags(ctx, "t", "c"); len(tags) != 0 {
		t.Fatalf("extractTags(nil llm) = %v", tags)
	}
	nodes := []*IndexNode{{ID: "n1", Title: "T"}}
	if got := builder.verifyAndFixNodes(ctx, nodes, "content"); len(got) != 1 {
		t.Fatalf("verifyAndFixNodes(nil llm) = %v", got)
	}
	if !builder.verifyNode(ctx, nodes[0], "content") {
		t.Fatal("verifyNode(nil llm) = false, want true")
	}
	withLLM := NewIndexBuilder(roleAwareLLM(""), nil)
	if got := withLLM.verifyAndFixNodes(ctx, nil, "content"); got != nil {
		t.Fatalf("verifyAndFixNodes(empty) = %v, want nil", got)
	}
}

func TestParseTagsFallback(t *testing.T) {
	// The non-JSON fallback is best-effort: it splits on commas and strips
	// quotes but keeps the surrounding brackets. Valid JSON is the path the
	// builder relies on; these cases pin the fallback's actual behaviour.
	tests := []struct {
		name string
		in   string
		want []string
	}{
		{"surrounding text", "Here you go: [go, memory] done", []string{"[go", "memory]"}},
		{"single quotes", `['single', "double"]`, []string{"[single", "double]"}},
		{"empty brackets in text", "tags: [ ]", []string{"[ ]"}},
		{"missing closing bracket", "tags: [go", nil},
		{"blank entries", "tags: [a, , b]", []string{"[a", "b]"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := parseTags(tc.in)
			if len(got) != len(tc.want) {
				t.Fatalf("parseTags(%q) = %v, want %v", tc.in, got, tc.want)
			}
			for i := range tc.want {
				if got[i] != tc.want[i] {
					t.Fatalf("parseTags(%q) = %v, want %v", tc.in, got, tc.want)
				}
			}
		})
	}
}

func TestParseVerificationFallback(t *testing.T) {
	if got := parseVerification(`noise "valid": true noise`); got["valid"] != "true" {
		t.Fatalf("textual true = %v", got)
	}
	if got := parseVerification(`noise "valid": false`); got["valid"] != "false" {
		t.Fatalf("textual false = %v", got)
	}
	if got := parseVerification("no verdict here"); len(got) != 0 {
		t.Fatalf("no verdict = %v", got)
	}
	// Invalid JSON that still mentions a valid verdict goes through the
	// substring fallback.
	if got := parseVerification(`{"valid": true, oops`); got["valid"] != "true" {
		t.Fatalf("broken JSON = %v", got)
	}
}

func TestChunkBuilderEdges(t *testing.T) {
	// A single line longer than maxTokens must still be emitted; the split
	// happens on the following lines.
	builder := NewChunkBuilder(5, 0)
	text := strings.Repeat("x", 50) + "\nshort\nshort"
	chunks := builder.ChunkByTokens(text, func(s string) int { return len(s) })
	if len(chunks) < 2 {
		t.Fatalf("chunks = %d, want a split", len(chunks))
	}
	if !strings.HasPrefix(chunks[0], strings.Repeat("x", 50)) {
		t.Fatalf("first chunk = %q", chunks[0])
	}

	// Overlap wider than the chunk collects the whole chunk.
	b := NewChunkBuilder(10, 1000)
	chunk := []string{"a", "b", "c"}
	if got := b.collectOverlapLines(chunk); len(got) != len(chunk) {
		t.Fatalf("collectOverlapLines = %v, want the whole chunk", got)
	}
	if got := b.collectOverlapLines(nil); len(got) != 0 {
		t.Fatalf("collectOverlapLines(nil) = %v", got)
	}

	if min(2, 3) != 2 || min(5, 1) != 1 {
		t.Fatal("min returned the wrong value")
	}
}

// errPageStore fails every Search call.
type errPageStore struct{}

func (errPageStore) Upsert(context.Context, typescore.PageIndexDoc) error         { return nil }
func (errPageStore) Delete(context.Context, string, string) error                 { return nil }
func (errPageStore) DeleteByUser(context.Context, string) error                   { return nil }
func (errPageStore) DeleteByKinds(context.Context, string, []PageIndexKind) error { return nil }
func (errPageStore) CountByUser(context.Context, string) (int, error)             { return 0, nil }
func (errPageStore) Search(context.Context, string, string, *PageIndexSearchOptions) ([]PageIndexHit, error) {
	return nil, errors.New("search boom")
}

func seedPageDocs(t *testing.T) *stores.InMemoryPageIndexStore {
	t.Helper()
	page := stores.NewInMemoryPageIndexStore()
	ctx := context.Background()
	docs := []typescore.PageIndexDoc{
		{ID: "d1", UserID: "u", Kind: PageKindLongTerm, Title: "Memory", Text: "go memory model"},
		{ID: "d2", UserID: "u", Kind: PageKindPreference, Title: "Theme", Text: "dark mode"},
	}
	for _, d := range docs {
		if err := page.Upsert(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	return page
}

func TestPageIndexRAGRetrieve(t *testing.T) {
	ctx := context.Background()
	page := seedPageDocs(t)

	if _, err := NewPageIndexRAG(nil, nil).Retrieve(ctx, "u", "q", nil); err == nil {
		t.Fatal("Retrieve with nil store = nil, want error")
	}
	if _, err := NewPageIndexRAG(errPageStore{}, nil).Retrieve(ctx, "u", "q", nil); err == nil {
		t.Fatal("Retrieve with failing store = nil, want error")
	}

	out, err := NewPageIndexRAG(page, nil).Retrieve(ctx, "u", "memory", []PageIndexKind{PageKindLongTerm})
	if err != nil {
		t.Fatalf("Retrieve without LLM: %v", err)
	}
	if len(out.Hits) != 1 || out.Reasoning != "" {
		t.Fatalf("Retrieve without LLM = %+v", out)
	}

	llm := &scriptedLLM{handler: func(string, string) (string, error) { return "  because it matches  ", nil }}
	out, err = NewPageIndexRAG(page, llm).Retrieve(ctx, "u", "memory", nil)
	if err != nil {
		t.Fatalf("Retrieve: %v", err)
	}
	if out.Reasoning != "because it matches" {
		t.Fatalf("reasoning = %q", out.Reasoning)
	}
	if !strings.Contains(llm.lastUser, "Query: memory") || !strings.Contains(llm.lastUser, "Memory") {
		t.Fatalf("prompt = %q", llm.lastUser)
	}

	// No reasoning for an empty query or when the LLM fails.
	if out, err = NewPageIndexRAG(page, llm).Retrieve(ctx, "u", "  ", nil); err != nil || out.Reasoning != "" {
		t.Fatalf("empty query = %+v, %v", out, err)
	}
	failing := &scriptedLLM{handler: func(string, string) (string, error) { return "", errors.New("down") }}
	if out, err = NewPageIndexRAG(page, failing).Retrieve(ctx, "u", "memory", nil); err != nil || out.Reasoning != "" {
		t.Fatalf("failing LLM = %+v, %v", out, err)
	}
}

func TestPageIndexRAGReasonTruncates(t *testing.T) {
	rag := NewPageIndexRAG(nil, nil)
	hits := make([]PageIndexHit, 0, 10)
	for i := 0; i < 10; i++ {
		hits = append(hits, PageIndexHit{Doc: typescore.PageIndexDoc{
			Kind:  PageKindKnowledge,
			Title: "t",
			Text:  strings.Repeat("s", 500),
		}})
	}
	llm := &scriptedLLM{handler: func(string, string) (string, error) { return "ok", nil }}
	rag.LLM = llm

	if got := rag.reason(context.Background(), "q", hits); got != "ok" {
		t.Fatalf("reason = %q", got)
	}
	if strings.Contains(llm.lastUser, "[9]") {
		t.Fatal("reason should include at most 8 hits")
	}
	if !strings.Contains(llm.lastUser, "s...") {
		t.Fatal("long snippet was not truncated")
	}
}

func TestFormatPageIndexHitsExpert(t *testing.T) {
	if got := FormatPageIndexHitsExpert(nil); got != "" {
		t.Fatalf("empty hits = %q", got)
	}
	hits := []PageIndexHit{
		{Doc: typescore.PageIndexDoc{Kind: PageKindKnowledge, Title: "Short", Text: "small text"}},
		{Doc: typescore.PageIndexDoc{Kind: PageKindLongTerm, Title: "Long", Text: strings.Repeat("x", 300)}},
	}
	got := FormatPageIndexHitsExpert(hits)
	if !strings.Contains(got, "knowledge") || !strings.Contains(got, "Short: small text") {
		t.Fatalf("output = %q", got)
	}
	if !strings.Contains(got, strings.Repeat("x", 200)+"...") {
		t.Fatalf("long text was not truncated: %q", got)
	}
}

func treeWithRoot() *IndexTree {
	return &IndexTree{
		Title: "Doc",
		Nodes: map[string]*IndexNode{
			"root": {ID: "root", Title: "Root", Level: 1},
		},
	}
}

func TestSelectDocIDsByDescriptions(t *testing.T) {
	ctx := context.Background()
	docs := []DocSearchCandidate{{DocID: "a", DocName: "A", DocDescription: "first"}}

	if _, _, err := SelectDocIDsByDescriptions(ctx, nil, "q", docs); err == nil {
		t.Fatal("nil LLM = nil, want error")
	}
	if _, _, err := SelectDocIDsByDescriptions(ctx, &scriptedLLM{}, "q", nil); err == nil {
		t.Fatal("no documents = nil, want error")
	}

	llm := &scriptedLLM{handler: func(string, string) (string, error) {
		return "```json\n{\"thinking\":\"pick a\",\"answer\":[\"a\"]}\n```", nil
	}}
	ids, thinking, err := SelectDocIDsByDescriptions(ctx, llm, "q", docs)
	if err != nil || len(ids) != 1 || ids[0] != "a" || thinking != "pick a" {
		t.Fatalf("result = %v, %q, %v", ids, thinking, err)
	}

	bad := &scriptedLLM{handler: func(string, string) (string, error) { return "not json", nil }}
	ids, thinking, err = SelectDocIDsByDescriptions(ctx, bad, "q", docs)
	if err == nil || ids != nil || thinking != "not json" {
		t.Fatalf("invalid JSON result = %v, %q, %v", ids, thinking, err)
	}

	failing := &scriptedLLM{handler: func(string, string) (string, error) { return "", errors.New("down") }}
	if _, _, err := SelectDocIDsByDescriptions(ctx, failing, "q", docs); err == nil {
		t.Fatal("LLM error = nil, want error")
	}
}

func TestGenerateIndexDocDescription(t *testing.T) {
	ctx := context.Background()

	if _, err := GenerateIndexDocDescription(ctx, nil, treeWithRoot()); err == nil {
		t.Fatal("nil LLM = nil, want error")
	}
	llm := &scriptedLLM{handler: func(string, string) (string, error) { return "  a doc  ", nil }}
	if _, err := GenerateIndexDocDescription(ctx, llm, nil); err == nil {
		t.Fatal("nil tree = nil, want error")
	}
	if _, err := GenerateIndexDocDescription(ctx, llm, &IndexTree{Title: "empty"}); err == nil {
		t.Fatal("empty tree = nil, want error")
	}
	got, err := GenerateIndexDocDescription(ctx, llm, treeWithRoot())
	if err != nil || got != "a doc" {
		t.Fatalf("description = %q, %v", got, err)
	}
	failing := &scriptedLLM{handler: func(string, string) (string, error) { return "", errors.New("down") }}
	if _, err := GenerateIndexDocDescription(ctx, failing, treeWithRoot()); err == nil {
		t.Fatal("LLM error = nil, want error")
	}
}

func TestTreeSearchIndexTreeExpertAndErrors(t *testing.T) {
	ctx := context.Background()

	llm := &scriptedLLM{handler: func(string, string) (string, error) { return `{"thinking":"t","node_list":["root"]}`, nil }}
	res, err := TreeSearchIndexTree(ctx, llm, treeWithRoot(), "q", "EXPERT CONTEXT")
	if err != nil {
		t.Fatalf("TreeSearchIndexTree: %v", err)
	}
	if !strings.Contains(llm.lastUser, "EXPERT CONTEXT") {
		t.Fatalf("expert context missing from prompt: %q", llm.lastUser)
	}
	if len(res.NodeIDs) != 1 {
		t.Fatalf("result = %+v", res)
	}

	failing := &scriptedLLM{handler: func(string, string) (string, error) { return "", errors.New("down") }}
	if _, err := TreeSearchIndexTree(ctx, failing, treeWithRoot(), "q", ""); err == nil {
		t.Fatal("LLM error = nil, want error")
	}
	if _, err := IndexTreeJSONForLLM(&IndexTree{Title: "empty"}); err == nil {
		t.Fatal("IndexTreeJSONForLLM(empty) = nil, want error")
	}
}

func TestParseTreeSearchJSONFallbacks(t *testing.T) {
	// No node_list key: the whole content becomes the thinking text.
	res, err := parseTreeSearchJSON("just some text")
	if err != nil || res.Thinking != "just some text" || len(res.NodeIDs) != 0 {
		t.Fatalf("no node_list = %+v, %v", res, err)
	}

	// node_list key without brackets.
	res, err = parseTreeSearchJSON(`text "node_list": oops`)
	if err != nil || res.Thinking == "" {
		t.Fatalf("missing brackets = %+v, %v", res, err)
	}

	// Fallback still recovers ids from a non-JSON answer.
	res, err = parseTreeSearchJSON(`prefix "node_list": ["n1","n2"] suffix`)
	if err != nil || len(res.NodeIDs) != 2 || res.NodeIDs[0] != "n1" {
		t.Fatalf("fallback ids = %+v, %v", res, err)
	}

	// Fallback extracts a textual thinking value.
	res, err = parseTreeSearchJSON(`"thinking": "why" "node_list": ["n1"]`)
	if err != nil || res.Thinking != "why" {
		t.Fatalf("fallback thinking = %+v, %v", res, err)
	}

	// Valid JSON with only thinking keeps it and reports no ids.
	res, err = parseTreeSearchJSON(`{"thinking":"only"}`)
	if err != nil || res.Thinking != "only" || len(res.NodeIDs) != 0 {
		t.Fatalf("thinking only = %+v, %v", res, err)
	}
}
