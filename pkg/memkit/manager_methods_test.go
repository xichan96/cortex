package memkit

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/xichan96/cortex/pkg/memkit/stores"
)

var errBoom = errors.New("boom")

// Failing-store wrappers embed a working in-memory store and override the one
// method a test needs to fail.

type failingPrefGetByUser struct {
	*stores.InMemoryPreferenceStore
}

func (failingPrefGetByUser) GetByUser(context.Context, string) ([]Preference, error) {
	return nil, errBoom
}

type failingPrefGet struct {
	*stores.InMemoryPreferenceStore
}

func (failingPrefGet) Get(context.Context, string, string, string) (*Preference, error) {
	return nil, errBoom
}

type failingPrefClear struct {
	*stores.InMemoryPreferenceStore
}

func (failingPrefClear) Clear(context.Context, string) error { return errBoom }

type failingKnow struct{ *stores.InMemoryKnowledgeStore }

func (failingKnow) GetStats(context.Context, string) (int, error) { return 0, errBoom }
func (failingKnow) Search(context.Context, string, *SearchOptions) (*SearchResult, error) {
	return nil, errBoom
}
func (failingKnow) RecordKnowledgeUse(context.Context, string) error { return errBoom }

type failingKnowClear struct{ *stores.InMemoryKnowledgeStore }

func (failingKnowClear) Clear(context.Context, string) error { return errBoom }

type failingIndex struct{ *stores.InMemoryIndexStore }

func (failingIndex) GetAllIndexes(context.Context, string) ([]*IndexTree, error) {
	return nil, errBoom
}
func (failingIndex) CreateIndex(context.Context, string, string, string, []*IndexNode) (*IndexTree, error) {
	return nil, errBoom
}
func (failingIndex) SearchIndex(context.Context, string, string, int) (*IndexSearchResult, error) {
	return nil, errBoom
}

type failingPage struct{ *stores.InMemoryPageIndexStore }

func (failingPage) CountByUser(context.Context, string) (int, error) { return 0, errBoom }
func (failingPage) Search(context.Context, string, string, *PageIndexSearchOptions) ([]PageIndexHit, error) {
	return nil, errBoom
}
func (failingPage) DeleteByUser(context.Context, string) error                   { return errBoom }
func (failingPage) DeleteByKinds(context.Context, string, []PageIndexKind) error { return errBoom }
func (failingPage) Upsert(context.Context, PageIndexDoc) error                   { return errBoom }

// failingPageUpsert fails only writes, so SyncPageIndex gets past its delete.
type failingPageUpsert struct{ *stores.InMemoryPageIndexStore }

func (failingPageUpsert) Upsert(context.Context, PageIndexDoc) error { return errBoom }

// treeLLM answers every Chat with a fixed JSON payload.
type treeLLM struct{ reply string }

func (l treeLLM) Chat(context.Context, []Message) (Message, error) {
	return Message{Role: "assistant", Content: l.reply}, nil
}

func (l treeLLM) ChatWithTools(ctx context.Context, messages []Message, _ []Tool) (Message, error) {
	return l.Chat(ctx, messages)
}

func TestMemoryErrors(t *testing.T) {
	t.Parallel()

	plain := NewError(ErrCodeInvalidInput, "bad input")
	if plain.Error() != "memory: INVALID_INPUT - bad input" {
		t.Fatalf("Error() = %q", plain.Error())
	}
	if plain.Unwrap() != nil {
		t.Fatal("Unwrap of a bare MemoryError should be nil")
	}

	cause := errors.New("underlying")
	wrapped := WrapError(cause, ErrCodeInternal, "oops")
	if !strings.Contains(wrapped.Error(), "INTERNAL - oops") || !strings.Contains(wrapped.Error(), "underlying") {
		t.Fatalf("Error() = %q", wrapped.Error())
	}
	if !errors.Is(wrapped, cause) {
		t.Fatal("MemoryError should unwrap to its cause")
	}

	if !IsNotFound(ErrNotFound) || !IsNotFound(WrapError(ErrNotFound, ErrCodeNotFound, "missing")) {
		t.Fatal("IsNotFound should recognise ErrNotFound and wrapped causes")
	}
	if IsNotFound(errBoom) {
		t.Fatal("IsNotFound should reject unrelated errors")
	}
	if !IsMaxLimitExceeded(ErrMaxLimitExceeded) || IsMaxLimitExceeded(ErrNotFound) {
		t.Fatal("IsMaxLimitExceeded mismatch")
	}
}

func TestTenantManagerScopedOperations(t *testing.T) {
	ctx := context.Background()
	prefs := stores.NewInMemoryPreferenceStore()
	know := stores.NewInMemoryKnowledgeStore()
	index := stores.NewInMemoryIndexStore()
	page := stores.NewInMemoryPageIndexStore()
	mtm := NewMultiTenantManagerWithStores(prefs, know, index, DefaultMemoryConfig(), treeLLM{reply: `{"thinking":"t","node_list":[]}`}, page)
	m := mtm.GetManager("alice")

	t.Run("preferences", func(t *testing.T) {
		ps := m.Preferences()
		if err := ps.Set(ctx, Preference{Category: "ui", Key: "theme", Value: "dark"}); err != nil {
			t.Fatal(err)
		}
		// The tenant wrapper always uses its own user id, ignoring the argument.
		got, err := ps.Get(ctx, "someone-else", "ui", "theme")
		if err != nil || got == nil || got.Value != "dark" || got.UserID != "alice" {
			t.Fatalf("Get = %+v, %v", got, err)
		}
		if list, err := ps.GetByUser(ctx, "ignored"); err != nil || len(list) != 1 {
			t.Fatalf("GetByUser = %v, %v", list, err)
		}
		if list, err := ps.GetByCategory(ctx, "ignored", "ui"); err != nil || len(list) != 1 {
			t.Fatalf("GetByCategory = %v, %v", list, err)
		}
		if res, err := ps.Search(ctx, "ignored", &SearchOptions{Query: "theme"}); err != nil || len(res.Items) != 1 {
			t.Fatalf("Search = %v, %v", res, err)
		}
		all, err := ps.GetAllAsMap(ctx, "ignored")
		if err != nil || all["ui.theme"] != "dark" {
			t.Fatalf("GetAllAsMap = %v, %v", all, err)
		}

		if err := m.SetUserPreference(ctx, "ignored", "ui", "lang", "go"); err != nil {
			t.Fatal(err)
		}
		if v, err := m.GetUserPreference(ctx, "ignored", "ui", "lang"); err != nil || v != "go" {
			t.Fatalf("GetUserPreference = %q, %v", v, err)
		}
		if v, err := m.GetUserPreference(ctx, "ignored", "ui", "missing"); err != nil || v != "" {
			t.Fatalf("missing preference = %q, %v", v, err)
		}
		allPrefs, err := m.GetUserPreferences(ctx, "ignored")
		if err != nil || allPrefs["ui.lang"] != "go" {
			t.Fatalf("GetUserPreferences = %v, %v", allPrefs, err)
		}
	})
}

func TestTenantKnowledgeAndIndexOperations(t *testing.T) {
	ctx := context.Background()
	know := stores.NewInMemoryKnowledgeStore()
	index := stores.NewInMemoryIndexStore()
	mtm := NewMultiTenantManagerWithStores(nil, know, index, DefaultMemoryConfig(), nil)
	m := mtm.GetManager("alice")
	ks := m.Knowledge()
	is := m.Indexes()

	// Seed an entry owned by another user directly in the shared store.
	if err := know.Add(ctx, KnowledgeEntry{ID: "bob-entry", UserID: "bob", Content: "bob secret"}); err != nil {
		t.Fatal(err)
	}

	entry := KnowledgeEntry{ID: "alice-entry", Content: "alice fact", Tags: []string{"go"}}
	if err := ks.Add(ctx, entry); err != nil {
		t.Fatal(err)
	}
	got, err := ks.Get(ctx, "alice-entry")
	if err != nil || got == nil || got.UserID != "alice" || got.Category != "project" {
		t.Fatalf("Get = %+v, %v", got, err)
	}
	if _, err := ks.Get(ctx, "bob-entry"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-user Get error = %v, want ErrNotFound", err)
	}

	got.Content = "alice fact updated"
	if err := ks.Update(ctx, *got); err != nil {
		t.Fatalf("Update own: %v", err)
	}
	bobEntry, _ := know.Get(ctx, "bob-entry")
	if err := ks.Update(ctx, *bobEntry); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Update foreign error = %v, want ErrNotFound", err)
	}

	if list, err := ks.GetByTags(ctx, "ignored", []string{"go"}); err != nil || len(list) != 1 {
		t.Fatalf("GetByTags = %v, %v", list, err)
	}
	if list, err := ks.GetByCategory(ctx, "ignored", "project"); err != nil || len(list) != 1 {
		t.Fatalf("GetByCategory = %v, %v", list, err)
	}
	if res, err := ks.Search(ctx, "ignored", &SearchOptions{Query: "updated"}); err != nil || len(res.Items) != 1 {
		t.Fatalf("Search = %v, %v", res, err)
	}
	if n, err := ks.GetStats(ctx, "ignored"); err != nil || n != 1 {
		t.Fatalf("GetStats = %d, %v", n, err)
	}
	if err := ks.RecordKnowledgeUse(ctx, "bob-entry"); err != nil {
		t.Fatalf("RecordKnowledgeUse foreign should be a no-op: %v", err)
	}
	if err := ks.RecordKnowledgeUse(ctx, "alice-entry"); err != nil {
		t.Fatalf("RecordKnowledgeUse own: %v", err)
	}
	if err := ks.Delete(ctx, "bob-entry"); err != nil {
		t.Fatalf("Delete foreign should be a no-op: %v", err)
	}
	if _, err := know.Get(ctx, "bob-entry"); err != nil {
		t.Fatalf("foreign entry was deleted: %v", err)
	}

	// Manager-level knowledge helpers.
	if err := m.AddKnowledge(ctx, "ignored", "go routines are cheap", "go"); err != nil {
		t.Fatal(err)
	}
	if err := m.AddKnowledgeWithCategory(ctx, "ignored", "likes tea", "personal"); err != nil {
		t.Fatal(err)
	}
	if items, err := m.SearchKnowledge(ctx, "ignored", "routines", 10); err != nil || len(items) == 0 {
		t.Fatalf("SearchKnowledge = %v, %v", items, err)
	}
	if err := m.RecordKnowledgeUse(ctx, "alice-entry"); err != nil {
		t.Fatal(err)
	}

	// Indexes through the tenant wrapper.
	nodes := []*IndexNode{
		{ID: "root", Title: "Doc", Level: 1, StartLine: 1},
		{ID: "child", ParentID: "root", Title: "Chapter", Level: 2, StartLine: 2},
	}
	tree, err := is.CreateIndex(ctx, "ignored", "src", "Title", nodes)
	if err != nil {
		t.Fatalf("CreateIndex: %v", err)
	}
	if tree.UserID != "alice" {
		t.Fatalf("tree user = %q", tree.UserID)
	}
	if got, err := is.GetIndex(ctx, "ignored", "src"); err != nil || got == nil {
		t.Fatalf("GetIndex = %+v, %v", got, err)
	}
	tree.Title = "Renamed"
	if err := is.UpdateIndex(ctx, tree); err != nil {
		t.Fatalf("UpdateIndex: %v", err)
	}
	if err := is.UpdateIndex(ctx, &IndexTree{UserID: "bob", SourceID: "src"}); err == nil {
		t.Fatal("UpdateIndex for a foreign tree should fail")
	}
	if res, err := is.SearchIndex(ctx, "ignored", "Chapter", 5); err != nil || res.Total == 0 {
		t.Fatalf("SearchIndex = %+v, %v", res, err)
	}
	if all, err := is.GetAllIndexes(ctx, "ignored"); err != nil || len(all) != 1 {
		t.Fatalf("GetAllIndexes = %v, %v", all, err)
	}
	if err := is.AddNode(ctx, "ignored", "src", &IndexNode{Title: "Extra", Level: 2}, "root"); err != nil {
		t.Fatalf("AddNode: %v", err)
	}
	added, _ := index.GetIndex(ctx, "alice", "src")
	var extraID string
	for _, n := range added.Nodes {
		if n.Title == "Extra" {
			extraID = n.ID
		}
	}
	if extraID == "" {
		t.Fatal("AddNode did not persist the node")
	}
	if err := is.UpdateNode(ctx, "ignored", "src", &IndexNode{ID: extraID, Title: "Extra2"}); err != nil {
		t.Fatalf("UpdateNode: %v", err)
	}
	if err := is.RemoveNode(ctx, "ignored", "src", extraID); err != nil {
		t.Fatalf("RemoveNode: %v", err)
	}
	if err := is.DeleteIndex(ctx, "ignored", "src"); err != nil {
		t.Fatalf("DeleteIndex: %v", err)
	}
}

func TestManagerPageIndexAndExports(t *testing.T) {
	ctx := context.Background()
	prefs := stores.NewInMemoryPreferenceStore()
	know := stores.NewInMemoryKnowledgeStore()
	index := stores.NewInMemoryIndexStore()
	page := stores.NewInMemoryPageIndexStore()
	m := NewManagerWithStores(prefs, know, index, DefaultMemoryConfig(), page)

	if m.PageIndex() == nil {
		t.Fatal("PageIndex() = nil")
	}
	if err := m.SyncPageIndex(ctx, "u"); err != nil {
		t.Fatalf("SyncPageIndex on empty store: %v", err)
	}
	if n, _ := page.CountByUser(ctx, "u"); n != 0 {
		t.Fatalf("empty sync created %d documents", n)
	}
	if err := m.AddPageDoc(ctx, "u", "title", "  ", PageKindLongTerm); err == nil {
		t.Fatal("AddPageDoc with blank text should fail")
	}
	if err := m.AddPageDoc(ctx, "u", "title", "body", ""); err != nil {
		t.Fatalf("AddPageDoc: %v", err)
	}

	if err := m.SetUserPreference(ctx, "u", "ui", "theme", "dark"); err != nil {
		t.Fatal(err)
	}
	if err := m.AddKnowledgeWithCategory(ctx, "u", "long term fact", "docs", "go"); err != nil {
		t.Fatal(err)
	}
	if err := m.SyncPageIndex(ctx, "u"); err != nil {
		t.Fatalf("SyncPageIndex: %v", err)
	}
	if n, err := page.CountByUser(ctx, "u"); err != nil || n < 3 {
		t.Fatalf("page index count = %d, %v; want preference + knowledge + long-term doc", n, err)
	}

	md, err := m.ExportToMarkdown(ctx, "u")
	if err != nil {
		t.Fatalf("ExportToMarkdown: %v", err)
	}
	for _, want := range []string{"# User Memory", "## Preferences", "### ui", "**theme**: dark", "## Knowledge", "(`go`)"} {
		if !strings.Contains(md, want) {
			t.Errorf("ExportToMarkdown missing %q:\n%s", want, md)
		}
	}

	pageMD, err := m.ExportPageIndexToMarkdown(ctx, "u")
	if err != nil {
		t.Fatalf("ExportPageIndexToMarkdown: %v", err)
	}
	if !strings.Contains(pageMD, "## Page Index") || !strings.Contains(pageMD, "long_term_memory") {
		t.Fatalf("ExportPageIndexToMarkdown = %q", pageMD)
	}

	// Tenant page-index wrapper forwards with the tenant user id.
	tp := NewMultiTenantManagerWithStores(prefs, know, index, DefaultMemoryConfig(), nil, page).GetManager("alice").PageIndex()
	if err := tp.Upsert(ctx, PageIndexDoc{ID: "t1", Title: "t", Text: "text"}); err != nil {
		t.Fatal(err)
	}
	if hits, err := tp.Search(ctx, "ignored", "text", &PageIndexSearchOptions{Limit: 5}); err != nil || len(hits) != 1 {
		t.Fatalf("tenant Search = %v, %v", hits, err)
	}
	if n, err := tp.CountByUser(ctx, "ignored"); err != nil || n != 1 {
		t.Fatalf("tenant CountByUser = %d, %v", n, err)
	}
	if err := tp.Delete(ctx, "ignored", "t1"); err != nil {
		t.Fatal(err)
	}
	if err := tp.DeleteByKinds(ctx, "ignored", nil); err != nil {
		t.Fatal(err)
	}
	if err := tp.DeleteByUser(ctx, "ignored"); err != nil {
		t.Fatal(err)
	}
}

func TestManagerStatsAndPromptBudget(t *testing.T) {
	ctx := context.Background()
	prefs := stores.NewInMemoryPreferenceStore()
	know := stores.NewInMemoryKnowledgeStore()
	index := stores.NewInMemoryIndexStore()
	page := stores.NewInMemoryPageIndexStore()
	m := NewManagerWithStores(prefs, know, index, DefaultMemoryConfig(), page)

	if err := m.SetUserPreference(ctx, "u", "ui", "theme", "dark"); err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("very important detail ", 40) // > 500 chars
	if err := know.Add(ctx, KnowledgeEntry{UserID: "u", Content: long, Priority: PriorityHigh}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.BuildIndex(ctx, "u", "doc", "Doc", "# One\nx\n## Two\ny"); err != nil {
		t.Fatal(err)
	}
	if err := m.AddPageDoc(ctx, "u", "page", "page body", PageKindLongTerm); err != nil {
		t.Fatal(err)
	}

	stats, err := m.GetStats(ctx, "u")
	if err != nil {
		t.Fatalf("GetStats: %v", err)
	}
	if stats.PreferenceCount != 1 || stats.KnowledgeCount != 1 || stats.IndexCount == 0 || stats.PageIndexCount != 1 {
		t.Fatalf("stats = %+v", stats)
	}
	if stats.ByCategory["ui"] != 1 {
		t.Fatalf("ByCategory = %v", stats.ByCategory)
	}

	prompt, err := m.BuildSystemPrompt(ctx, "u", 100000)
	if err != nil {
		t.Fatalf("BuildSystemPrompt: %v", err)
	}
	for _, want := range []string{"User Context:", "User Preferences:", "ui.theme: dark", "Important User Knowledge:", "..."} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt missing %q:\n%s", want, prompt)
		}
	}
	// A tiny budget keeps the headers but drops the detail lines.
	tiny, err := m.BuildSystemPrompt(ctx, "u", 1)
	if err != nil {
		t.Fatalf("BuildSystemPrompt(tiny): %v", err)
	}
	if strings.Contains(tiny, "ui.theme: dark") {
		t.Fatalf("tiny budget should drop preference lines: %q", tiny)
	}
}

func TestManagerErrorPaths(t *testing.T) {
	ctx := context.Background()
	cfg := DefaultMemoryConfig()
	page := stores.NewInMemoryPageIndexStore()

	tests := []struct {
		name string
		m    Manager
		call func(Manager) error
	}{
		{
			name: "sync prefs error",
			m:    NewManagerWithStores(failingPrefGetByUser{stores.NewInMemoryPreferenceStore()}, stores.NewInMemoryKnowledgeStore(), stores.NewInMemoryIndexStore(), cfg, page),
			call: func(m Manager) error { return m.SyncPageIndex(ctx, "u") },
		},
		{
			name: "sync page delete error",
			m:    NewManagerWithStores(stores.NewInMemoryPreferenceStore(), stores.NewInMemoryKnowledgeStore(), stores.NewInMemoryIndexStore(), cfg, failingPage{stores.NewInMemoryPageIndexStore()}),
			call: func(m Manager) error { return m.SyncPageIndex(ctx, "u") },
		},
		{
			name: "sync knowledge error",
			m:    NewManagerWithStores(stores.NewInMemoryPreferenceStore(), failingKnow{stores.NewInMemoryKnowledgeStore()}, stores.NewInMemoryIndexStore(), cfg, page),
			call: func(m Manager) error { return m.SyncPageIndex(ctx, "u") },
		},
		{
			name: "sync upsert error",
			m:    NewManagerWithStores(stores.NewInMemoryPreferenceStore(), stores.NewInMemoryKnowledgeStore(), stores.NewInMemoryIndexStore(), cfg, failingPageUpsert{stores.NewInMemoryPageIndexStore()}),
			call: func(m Manager) error {
				if err := m.SetUserPreference(ctx, "u", "c", "k", "v"); err != nil {
					return err
				}
				return m.SyncPageIndex(ctx, "u")
			},
		},
		{
			name: "add page doc disabled",
			m:    NewManager(cfg),
			call: func(m Manager) error { return m.AddPageDoc(ctx, "u", "t", "body", PageKindLongTerm) },
		},
		{
			name: "add page doc upsert error",
			m:    NewManagerWithStores(stores.NewInMemoryPreferenceStore(), stores.NewInMemoryKnowledgeStore(), stores.NewInMemoryIndexStore(), cfg, failingPage{stores.NewInMemoryPageIndexStore()}),
			call: func(m Manager) error { return m.AddPageDoc(ctx, "u", "t", "body", PageKindLongTerm) },
		},
		{
			name: "set preference get error",
			m:    NewManagerWithStores(failingPrefGet{stores.NewInMemoryPreferenceStore()}, stores.NewInMemoryKnowledgeStore(), stores.NewInMemoryIndexStore(), cfg, page),
			call: func(m Manager) error { return m.SetUserPreference(ctx, "u", "c", "k", "v") },
		},
		{
			name: "get preference error",
			m:    NewManagerWithStores(failingPrefGet{stores.NewInMemoryPreferenceStore()}, stores.NewInMemoryKnowledgeStore(), stores.NewInMemoryIndexStore(), cfg, page),
			call: func(m Manager) error {
				_, err := m.GetUserPreference(ctx, "u", "c", "k")
				return err
			},
		},
		{
			name: "add knowledge stats error",
			m:    NewManagerWithStores(stores.NewInMemoryPreferenceStore(), failingKnow{stores.NewInMemoryKnowledgeStore()}, stores.NewInMemoryIndexStore(), cfg, page),
			call: func(m Manager) error { return m.AddKnowledge(ctx, "u", "content") },
		},
		{
			name: "add knowledge store error",
			m:    NewManager(cfg),
			call: func(m Manager) error { return m.AddKnowledge(ctx, "u", "") },
		},
		{
			name: "search knowledge error",
			m:    NewManagerWithStores(stores.NewInMemoryPreferenceStore(), failingKnow{stores.NewInMemoryKnowledgeStore()}, stores.NewInMemoryIndexStore(), cfg, page),
			call: func(m Manager) error {
				_, err := m.SearchKnowledge(ctx, "u", "q", 1)
				return err
			},
		},
		{
			name: "record knowledge use error",
			m:    NewManagerWithStores(stores.NewInMemoryPreferenceStore(), failingKnow{stores.NewInMemoryKnowledgeStore()}, stores.NewInMemoryIndexStore(), cfg, page),
			call: func(m Manager) error { return m.RecordKnowledgeUse(ctx, "id") },
		},
		{
			name: "build index store error",
			m:    NewManagerWithStores(stores.NewInMemoryPreferenceStore(), stores.NewInMemoryKnowledgeStore(), failingIndex{stores.NewInMemoryIndexStore()}, cfg, page),
			call: func(m Manager) error {
				_, err := m.BuildIndex(ctx, "u", "s", "t", "# A\nx")
				return err
			},
		},
		{
			name: "search indexes error",
			m:    NewManagerWithStores(stores.NewInMemoryPreferenceStore(), stores.NewInMemoryKnowledgeStore(), failingIndex{stores.NewInMemoryIndexStore()}, cfg, page),
			call: func(m Manager) error {
				_, err := m.SearchIndexes(ctx, "u", "q", 1)
				return err
			},
		},
		{
			name: "stats prefs error",
			m:    NewManagerWithStores(failingPrefGetByUser{stores.NewInMemoryPreferenceStore()}, stores.NewInMemoryKnowledgeStore(), stores.NewInMemoryIndexStore(), cfg, page),
			call: func(m Manager) error {
				_, err := m.GetStats(ctx, "u")
				return err
			},
		},
		{
			name: "stats knowledge error",
			m:    NewManagerWithStores(stores.NewInMemoryPreferenceStore(), failingKnow{stores.NewInMemoryKnowledgeStore()}, stores.NewInMemoryIndexStore(), cfg, page),
			call: func(m Manager) error {
				_, err := m.GetStats(ctx, "u")
				return err
			},
		},
		{
			name: "stats index error",
			m:    NewManagerWithStores(stores.NewInMemoryPreferenceStore(), stores.NewInMemoryKnowledgeStore(), failingIndex{stores.NewInMemoryIndexStore()}, cfg, page),
			call: func(m Manager) error {
				_, err := m.GetStats(ctx, "u")
				return err
			},
		},
		{
			name: "stats page error",
			m:    NewManagerWithStores(stores.NewInMemoryPreferenceStore(), stores.NewInMemoryKnowledgeStore(), stores.NewInMemoryIndexStore(), cfg, failingPage{stores.NewInMemoryPageIndexStore()}),
			call: func(m Manager) error {
				_, err := m.GetStats(ctx, "u")
				return err
			},
		},
		{
			name: "prompt prefs error",
			m:    NewManagerWithStores(failingPrefGetByUser{stores.NewInMemoryPreferenceStore()}, stores.NewInMemoryKnowledgeStore(), stores.NewInMemoryIndexStore(), cfg, page),
			call: func(m Manager) error {
				_, err := m.BuildSystemPrompt(ctx, "u", 100)
				return err
			},
		},
		{
			name: "prompt knowledge error",
			m:    NewManagerWithStores(stores.NewInMemoryPreferenceStore(), failingKnow{stores.NewInMemoryKnowledgeStore()}, stores.NewInMemoryIndexStore(), cfg, page),
			call: func(m Manager) error {
				_, err := m.BuildSystemPrompt(ctx, "u", 100)
				return err
			},
		},
		{
			name: "export prefs error",
			m:    NewManagerWithStores(failingPrefGetByUser{stores.NewInMemoryPreferenceStore()}, stores.NewInMemoryKnowledgeStore(), stores.NewInMemoryIndexStore(), cfg, page),
			call: func(m Manager) error {
				_, err := m.ExportToMarkdown(ctx, "u")
				return err
			},
		},
		{
			name: "export knowledge error",
			m:    NewManagerWithStores(stores.NewInMemoryPreferenceStore(), failingKnow{stores.NewInMemoryKnowledgeStore()}, stores.NewInMemoryIndexStore(), cfg, page),
			call: func(m Manager) error {
				_, err := m.ExportToMarkdown(ctx, "u")
				return err
			},
		},
		{
			name: "export page error",
			m:    NewManagerWithStores(stores.NewInMemoryPreferenceStore(), stores.NewInMemoryKnowledgeStore(), stores.NewInMemoryIndexStore(), cfg, failingPage{stores.NewInMemoryPageIndexStore()}),
			call: func(m Manager) error {
				_, err := m.ExportPageIndexToMarkdown(ctx, "u")
				return err
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.call(tt.m); err == nil {
				t.Fatalf("%s = nil, want error", tt.name)
			}
		})
	}
}

func TestManagerIndexLimitsAndThinning(t *testing.T) {
	ctx := context.Background()

	cfg := DefaultMemoryConfig()
	cfg.MaxIndexNodes = 1
	m := NewManager(cfg)
	if _, err := m.BuildIndex(ctx, "u", "s", "t", "# One\nx\n## Two\ny"); !IsMaxLimitExceeded(err) {
		t.Fatalf("BuildIndex over node limit error = %v", err)
	}

	cfg = DefaultMemoryConfig()
	cfg.EnableIndexThinning = true
	cfg.MinIndexNodeTokens = 1
	m = NewManager(cfg)
	if _, err := m.BuildIndex(ctx, "u", "s", "t", "# One\nshort\n## Two\nalso short"); err != nil {
		t.Fatalf("BuildIndex with thinning: %v", err)
	}
}

func TestMultiTenantManagerHelpers(t *testing.T) {
	ctx := context.Background()
	page := stores.NewInMemoryPageIndexStore()
	llm := treeLLM{reply: `{"thinking":"t","node_list":[]}`}
	mtm := NewMultiTenantManagerWithStores(nil, nil, nil, nil, llm, page)

	if mtm.GetManager("") == nil || mtm.GetManager("u") == nil {
		t.Fatal("GetManager returned nil")
	}
	if mtm.PageIndexRAG("") == nil || mtm.PageIndexRAG("u") == nil {
		t.Fatal("PageIndexRAG returned nil")
	}
	if mtm.GetBuilder("") == nil || mtm.GetBuilder("u") == nil {
		t.Fatal("GetBuilder returned nil")
	}
	if _, err := mtm.PageIndexRAG("u").Retrieve(ctx, "u", "q", nil); err != nil {
		t.Fatalf("PageIndexRAG.Retrieve: %v", err)
	}

	// Without a page-index store Retrieve reports the missing store.
	noPage := NewMultiTenantManager(nil, nil).PageIndexRAG("u")
	if _, err := noPage.Retrieve(ctx, "u", "q", nil); err == nil {
		t.Fatal("Retrieve without a store = nil, want error")
	}

	if err := mtm.RemoveManager(""); err != nil {
		t.Fatalf("RemoveManager(\"\") = %v", err)
	}
	if err := mtm.GetManager("u").SetUserPreference(ctx, "u", "c", "k", "v"); err != nil {
		t.Fatal(err)
	}
	if err := mtm.GetManager("u").AddKnowledge(ctx, "u", "fact"); err != nil {
		t.Fatal(err)
	}
	if _, err := mtm.GetManager("u").BuildIndex(ctx, "u", "s", "t", "# H\nx"); err != nil {
		t.Fatal(err)
	}
	if err := mtm.GetManager("u").AddPageDoc(ctx, "u", "p", "body", PageKindLongTerm); err != nil {
		t.Fatal(err)
	}
	if err := mtm.RemoveManager("u"); err != nil {
		t.Fatalf("RemoveManager: %v", err)
	}
	if stats, err := mtm.GetManager("u").GetStats(ctx, "u"); err != nil || stats.PreferenceCount != 0 || stats.KnowledgeCount != 0 || stats.IndexCount != 0 || stats.PageIndexCount != 0 {
		t.Fatalf("stats after removal = %+v, %v", stats, err)
	}

	// Error propagation from each underlying store.
	errMTM := NewMultiTenantManagerWithStores(
		failingPrefClear{stores.NewInMemoryPreferenceStore()},
		stores.NewInMemoryKnowledgeStore(),
		stores.NewInMemoryIndexStore(),
		nil, nil,
	)
	if err := errMTM.RemoveManager("u"); err == nil {
		t.Fatal("RemoveManager with failing preference clear = nil, want error")
	}
	errMTM = NewMultiTenantManagerWithStores(
		stores.NewInMemoryPreferenceStore(),
		failingKnowClear{stores.NewInMemoryKnowledgeStore()},
		stores.NewInMemoryIndexStore(),
		nil, nil,
	)
	if err := errMTM.RemoveManager("u"); err == nil {
		t.Fatal("RemoveManager with failing knowledge clear = nil, want error")
	}
	errMTM = NewMultiTenantManagerWithStores(
		stores.NewInMemoryPreferenceStore(),
		stores.NewInMemoryKnowledgeStore(),
		failingIndex{stores.NewInMemoryIndexStore()},
		nil, nil,
	)
	if err := errMTM.RemoveManager("u"); err == nil {
		t.Fatal("RemoveManager with failing index listing = nil, want error")
	}
	errMTM = NewMultiTenantManagerWithStores(
		stores.NewInMemoryPreferenceStore(),
		stores.NewInMemoryKnowledgeStore(),
		stores.NewInMemoryIndexStore(),
		nil, nil,
		failingPage{stores.NewInMemoryPageIndexStore()},
	)
	if err := errMTM.RemoveManager("u"); err == nil {
		t.Fatal("RemoveManager with failing page clear = nil, want error")
	}

	// Partial store injection fills the rest with in-memory implementations.
	partial := NewMultiTenantManagerWithStores(stores.NewInMemoryPreferenceStore(), nil, nil, nil, nil)
	if partial.GetManager("") == nil {
		t.Fatal("partial NewMultiTenantManagerWithStores returned nil manager")
	}
	if NewManagerWithStores(nil, nil, nil, nil) == nil {
		t.Fatal("NewManagerWithStores(nil stores) returned nil")
	}
}

func TestTreeSearchWithMemory(t *testing.T) {
	ctx := context.Background()
	page := stores.NewInMemoryPageIndexStore()
	llm := treeLLM{reply: `{"thinking":"looking","node_list":["root"]}`}
	mtm := NewMultiTenantManagerWithStores(nil, nil, nil, DefaultMemoryConfig(), llm, page)

	m := mtm.GetManager("alice")
	if _, err := m.BuildIndex(ctx, "alice", "doc", "Doc", "# Root\ncontent\n## Child\ntext"); err != nil {
		t.Fatal(err)
	}
	if _, err := mtm.TreeSearchWithMemory(ctx, "alice", "missing", "q"); err == nil {
		t.Fatal("TreeSearchWithMemory for a missing index = nil, want error")
	}

	if err := mtm.GetManager("alice").AddPageDoc(ctx, "alice", "pref", "alice likes tea", PageKindLongTerm); err != nil {
		t.Fatal(err)
	}
	res, err := mtm.TreeSearchWithMemory(ctx, "alice", "doc", "tea")
	if err != nil {
		t.Fatalf("TreeSearchWithMemory: %v", err)
	}
	if res.Thinking != "looking" || len(res.NodeIDs) != 1 || res.NodeIDs[0] != "root" {
		t.Fatalf("result = %+v", res)
	}

	// A failing page-index search must not block tree search.
	errMTM := NewMultiTenantManagerWithStores(
		stores.NewInMemoryPreferenceStore(),
		stores.NewInMemoryKnowledgeStore(),
		stores.NewInMemoryIndexStore(),
		DefaultMemoryConfig(), llm,
		failingPage{stores.NewInMemoryPageIndexStore()},
	)
	if _, err := errMTM.GetManager("alice").BuildIndex(ctx, "alice", "doc", "Doc", "# Root\ncontent"); err != nil {
		t.Fatal(err)
	}
	if _, err := errMTM.TreeSearchWithMemory(ctx, "alice", "doc", "q"); err != nil {
		t.Fatalf("TreeSearchWithMemory with failing page store: %v", err)
	}
}

func TestManagerMiscHelpers(t *testing.T) {
	t.Parallel()

	if DefaultIndexConfig() == nil {
		t.Fatal("DefaultIndexConfig() = nil")
	}
	if got := truncateString("short", 10); got != "short" {
		t.Fatalf("truncateString(short) = %q", got)
	}
	if got := truncateString("0123456789", 4); got != "0123..." {
		t.Fatalf("truncateString(long) = %q", got)
	}

	// Export helpers return empty output when there is nothing to export.
	m := NewManager(nil)
	out, err := m.ExportPageIndexToMarkdown(context.Background(), "u")
	if err != nil || out != "" {
		t.Fatalf("ExportPageIndexToMarkdown without page store = %q, %v", out, err)
	}
	md, err := m.ExportToMarkdown(context.Background(), "empty-user")
	if err != nil || !strings.Contains(md, "# User Memory") {
		t.Fatalf("ExportToMarkdown empty = %q, %v", md, err)
	}
}
