package store

import (
	"context"
	"testing"

	"github.com/xichan96/cortex/agent/memory"
)

func TestStoreSearchMatchesValueKeyAndTags(t *testing.T) {
	ctx := context.Background()
	s := New()
	s.Add("u1", memory.Item{ID: "k1", Key: "deploy", Value: "部署在 talentc"})
	s.Add("u1", memory.Item{ID: "k2", Key: "ops", Value: "go build ./...", Tags: []string{"Pipeline"}})
	s.Add("u1", memory.Item{ID: "k3", Key: "misc", Value: "unrelated"})
	s.Add("u2", memory.Item{ID: "other", Key: "deploy", Value: "another user"})

	cases := []struct {
		name  string
		query string
		want  []string
	}{
		{"matches value case-insensitively", "TALENTC", []string{"k1"}},
		{"matches key", "DEPLOY", []string{"k1"}},
		{"matches tag case-insensitively", "pipeline", []string{"k2"}},
		{"empty query lists user items", "", []string{"k1", "k2", "k3"}},
		{"no cross-user hits", "another", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			items, err := s.Search(ctx, "u1", c.query, 0)
			if err != nil {
				t.Fatalf("search: %v", err)
			}
			if got := ids(items); !equalIDs(got, c.want) {
				t.Fatalf("ids = %v, want %v", got, c.want)
			}
		})
	}

	items, err := s.Search(ctx, "u1", "", 2)
	if err != nil {
		t.Fatalf("limited search: %v", err)
	}
	if got := ids(items); !equalIDs(got, []string{"k1", "k2"}) {
		t.Fatalf("limited ids = %v", got)
	}
}

func TestStoreListIsolatesUsers(t *testing.T) {
	ctx := context.Background()
	s := New()
	s.Add("u1", memory.Item{ID: "k1", Value: "one"})
	s.Add("u1", memory.Item{ID: "k2", Value: "two"})
	s.Add("u2", memory.Item{ID: "k3", Value: "three"})

	items, err := s.List(ctx, "u1", 0)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if got := ids(items); !equalIDs(got, []string{"k1", "k2"}) {
		t.Fatalf("ids = %v", got)
	}
	items, err = s.List(ctx, "u1", 1)
	if err != nil {
		t.Fatalf("limited list: %v", err)
	}
	if got := ids(items); !equalIDs(got, []string{"k1"}) {
		t.Fatalf("limited ids = %v", got)
	}
	if items, err := s.List(ctx, "missing", 0); err != nil || len(items) != 0 {
		t.Fatalf("missing user items = %v, err = %v", ids(items), err)
	}
}

func TestStoreTeamRecall(t *testing.T) {
	ctx := context.Background()
	s := New()
	s.AddTeam(
		memory.Item{ID: "t1", Key: "project", Value: "团队部署约定"},
		memory.Item{ID: "t2", Key: "reference", Value: "运维手册"},
	)
	s.Add("u1", memory.Item{ID: "k1", Value: "用户私有记忆"})

	items, err := s.TeamRecall(ctx, "部署", 0)
	if err != nil {
		t.Fatalf("team recall: %v", err)
	}
	if got := ids(items); !equalIDs(got, []string{"t1"}) {
		t.Fatalf("ids = %v", got)
	}
	items, err = s.TeamRecall(ctx, "", 1)
	if err != nil {
		t.Fatalf("team list: %v", err)
	}
	if got := ids(items); !equalIDs(got, []string{"t1"}) {
		t.Fatalf("limited ids = %v", got)
	}
}

func TestStoreInstructions(t *testing.T) {
	ctx := context.Background()
	s := New()
	s.SetInstructions("u1", "always answer in Chinese")
	if got, err := s.Instructions(ctx, "u1"); err != nil || got != "always answer in Chinese" {
		t.Fatalf("instructions = %q, err = %v", got, err)
	}
	s.SetInstructions("u1", "")
	if got, err := s.Instructions(ctx, "u1"); err != nil || got != "" {
		t.Fatalf("cleared instructions = %q, err = %v", got, err)
	}
}

func TestStoreReturnsCopies(t *testing.T) {
	ctx := context.Background()
	s := New()
	item := memory.Item{ID: "k1", Key: "deploy", Value: "deploy", Tags: []string{"ops"}}
	s.Add("u1", item)

	item.Tags[0] = "mutated"
	items, err := s.List(ctx, "u1", 0)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(items) != 1 || items[0].Tags[0] != "ops" {
		t.Fatalf("stored item mutated through caller slice: %+v", items)
	}
	items[0].Value = "mutated"
	again, err := s.List(ctx, "u1", 0)
	if err != nil {
		t.Fatalf("list again: %v", err)
	}
	if again[0].Value != "deploy" {
		t.Fatalf("store mutated through result slice: %+v", again)
	}
}

func ids(items []memory.Item) []string {
	out := make([]string, 0, len(items))
	for _, item := range items {
		out = append(out, item.ID)
	}
	return out
}

func equalIDs(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
