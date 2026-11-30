package recall

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/xichan96/cortex/agent/memory"
)

func hasTerm(terms []string, want string) bool {
	want = strings.ToLower(want)
	for _, term := range terms {
		if strings.ToLower(term) == want {
			return true
		}
	}
	return false
}

func hasExactTerm(terms []string, want string) bool {
	for _, term := range terms {
		if term == want {
			return true
		}
	}
	return false
}

func TestQueryTerms(t *testing.T) {
	cases := []struct {
		name      string
		query     string
		wantFirst string
		want      []string
		notWant   []string
	}{
		{
			name:      "english natural sentence filters stopwords",
			query:     "What database does the project use?",
			wantFirst: "What database does the project use?",
			want:      []string{"database", "project", "use"},
			notWant:   []string{"what", "does", "the"},
		},
		{
			name:      "chinese punctuation and question words",
			query:     "部署前要跑什么检查？",
			wantFirst: "部署前要跑什么检查？",
			want:      []string{"部署", "检查"},
			notWant:   []string{"什么", "么检", "跑什"},
		},
		{
			name:      "mixed chinese and latin",
			query:     "我上次说部署 Dojo 用什么构建镜像",
			wantFirst: "我上次说部署 Dojo 用什么构建镜像",
			want:      []string{"dojo", "部署", "构建", "镜像"},
			notWant:   []string{"上次", "我上", "什么", "用什"},
		},
		{
			name:      "lowercases latin words",
			query:     "PNPM Deploy",
			wantFirst: "PNPM Deploy",
			want:      []string{"pnpm", "deploy"},
			notWant:   []string{"PNPM"},
		},
		{
			name:      "dedupes case-insensitive latin",
			query:     "Dojo dojo DOJO",
			wantFirst: "Dojo dojo DOJO",
			want:      []string{"dojo"},
		},
		{
			name:      "dedupes chinese bigrams",
			query:     "部署部署",
			wantFirst: "部署部署",
			want:      []string{"部署", "署部"},
		},
		{
			name:      "keeps short chinese whole string",
			query:     "好",
			wantFirst: "好",
		},
		{
			name:      "keeps hyphenated identifier intact",
			query:     "dojo-db-backup",
			wantFirst: "dojo-db-backup",
			notWant:   []string{"dojo", "db", "backup"},
		},
		{
			name:      "trims trailing sentence punctuation",
			query:     "Deploy.",
			wantFirst: "Deploy.",
			want:      []string{"deploy"},
			notWant:   []string{"deploy."},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			terms := QueryTerms(c.query)
			if len(terms) == 0 || terms[0] != c.wantFirst {
				t.Fatalf("terms = %v, want first %q", terms, c.wantFirst)
			}
			for _, want := range c.want {
				if !hasTerm(terms, want) {
					t.Errorf("terms = %v, missing %q", terms, want)
				}
			}
			for _, notWant := range c.notWant {
				if hasExactTerm(terms, notWant) {
					t.Errorf("terms = %v, should not contain %q", terms, notWant)
				}
			}
			if len(terms) > memory.MaxCandidateTerms {
				t.Errorf("terms = %d, over candidate cap %d", len(terms), memory.MaxCandidateTerms)
			}
		})
	}
}

func TestQueryTermsEmptyAndCap(t *testing.T) {
	if got := QueryTerms("  "); got != nil {
		t.Fatalf("blank query terms = %v, want nil", got)
	}
	terms := QueryTerms("alpha beta gamma delta epsilon zeta eta theta iota kappa")
	if len(terms) != memory.MaxCandidateTerms {
		t.Fatalf("terms = %d (%v), want cap %d", len(terms), terms, memory.MaxCandidateTerms)
	}
	if terms[0] != "alpha beta gamma delta epsilon zeta eta theta iota kappa" {
		t.Fatalf("first term = %q, want whole query", terms[0])
	}
	// Single-character words and stop words must not enter the candidate set.
	for _, term := range terms[1:] {
		if term == "i" || term == "a" {
			t.Fatalf("terms = %v, contains single-letter word", terms)
		}
	}
}

func TestQueryTermsKeepsKeyTermsWithinSearchBudget(t *testing.T) {
	terms := QueryTerms("我上次说部署 Dojo 用什么构建镜像")
	if len(terms) > memory.MaxCandidateTerms {
		t.Fatalf("terms = %v", terms)
	}
	budget := terms
	if len(budget) > memory.DefaultMaxSearchTerms {
		budget = budget[:memory.DefaultMaxSearchTerms]
	}
	if !hasTerm(budget, "部署") || !hasTerm(budget, "dojo") {
		t.Fatalf("search budget = %v, want 部署 and dojo", budget)
	}
}

func TestQueryTermsDeduplicates(t *testing.T) {
	terms := QueryTerms("Dojo dojo DOJO")
	count := 0
	for _, term := range terms {
		if strings.EqualFold(term, "dojo") {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("terms = %v, dojo appears %d times, want 1", terms, count)
	}

	terms = QueryTerms("部署部署")
	count = 0
	for _, term := range terms {
		if term == "部署" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("terms = %v, 部署 appears %d times, want 1", terms, count)
	}
}

func TestBuildQuery(t *testing.T) {
	got := BuildQuery([]string{"  上次说的部署 ", "", "在哪台机器？"}, 100)
	if want := "上次说的部署\n在哪台机器？"; got != want {
		t.Fatalf("query = %q, want %q", got, want)
	}
	if got := BuildQuery(nil, 100); got != "" {
		t.Fatalf("nil query = %q, want empty", got)
	}

	long := strings.Repeat("记", 50)
	got = BuildQuery([]string{long}, 20)
	if n := utf8.RuneCountInString(got); n != 20 {
		t.Fatalf("truncated runes = %d, want 20", n)
	}
	// Non-positive limits mean "do not truncate".
	if got := BuildQuery([]string{long}, 0); got != long {
		t.Fatalf("zero-limit query truncated to %d runes", utf8.RuneCountInString(got))
	}
}
