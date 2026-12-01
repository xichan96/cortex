package utils

import (
	"strings"
	"testing"
)

func TestNewID(t *testing.T) {
	t.Parallel()

	seen := make(map[string]bool)
	for i := 0; i < 100; i++ {
		id := NewID()
		if id == "" {
			t.Fatal("NewID returned an empty string")
		}
		parts := strings.SplitN(id, "_", 2)
		if len(parts) != 2 {
			t.Fatalf("NewID(%q) is not <timestamp>_<hex>", id)
		}
		if parts[0] == "" {
			t.Fatalf("NewID(%q) has an empty timestamp", id)
		}
		if len(parts[1]) != 16 {
			t.Fatalf("NewID(%q) hex suffix length = %d, want 16", id, len(parts[1]))
		}
		for _, c := range parts[1] {
			if !strings.ContainsRune("0123456789abcdef", c) {
				t.Fatalf("NewID(%q) contains a non-hex character %q", id, c)
			}
		}
		if seen[id] {
			t.Fatalf("NewID returned a duplicate: %q", id)
		}
		seen[id] = true
	}
}

func TestRandomString(t *testing.T) {
	t.Parallel()

	const letters = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

	if got := RandomString(0); got != "" {
		t.Fatalf("RandomString(0) = %q, want empty", got)
	}

	for _, n := range []int{1, 8, 64, 257} {
		got := RandomString(n)
		if len(got) != n {
			t.Fatalf("RandomString(%d) length = %d", n, len(got))
		}
		for _, c := range got {
			if !strings.ContainsRune(letters, c) {
				t.Fatalf("RandomString(%d) = %q contains %q", n, got, c)
			}
		}
	}

	a, b := RandomString(32), RandomString(32)
	if a == b {
		t.Fatal("RandomString returned the same value twice")
	}
}

func TestPageKeywordScore(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		query string
		title string
		text  string
		want  float64
	}{
		{name: "empty query", query: "", title: "any", text: "body", want: 1},
		{name: "whitespace query", query: "   ", title: "any", text: "body", want: 1},
		{name: "all hit", query: "go memory", title: "Go Memory Guide", text: "body", want: 1},
		{name: "partial hit", query: "go rust", title: "Go guide", text: "body", want: 0.5},
		{name: "no hit", query: "rust", title: "Go guide", text: "body", want: 0},
		{name: "text hit", query: "body", title: "title", text: "the body text", want: 1},
		{name: "case insensitive", query: "GO", title: "go guide", text: "", want: 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := PageKeywordScore(tc.query, tc.title, tc.text); got != tc.want {
				t.Fatalf("PageKeywordScore(%q, %q, %q) = %v, want %v", tc.query, tc.title, tc.text, got, tc.want)
			}
		})
	}
}

func TestKindAllowed(t *testing.T) {
	t.Parallel()

	if !KindAllowed("any", nil) {
		t.Fatal("empty filter should allow every kind")
	}
	if !KindAllowed("any", []string{}) {
		t.Fatal("zero-length filter should allow every kind")
	}
	if !KindAllowed("fact", []string{"fact", "note"}) {
		t.Fatal("listed kind should be allowed")
	}
	if KindAllowed("other", []string{"fact", "note"}) {
		t.Fatal("unlisted kind should be rejected")
	}
	if KindAllowed("", []string{"fact"}) {
		t.Fatal("empty kind should be rejected when a filter is set")
	}
}
