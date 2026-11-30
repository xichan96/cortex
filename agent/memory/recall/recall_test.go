package recall

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/memory"
)

// stubProvider is a configurable memory.Provider for recall tests.
type stubProvider struct {
	results     map[string][]memory.Item
	errs        map[string]error
	teamResults map[string][]memory.Item
	teamErrs    map[string]error
	searchFn    func(ctx context.Context, userID, query string, limit int) ([]memory.Item, error)

	calls      []string
	userIDs    []string
	limits     []int
	teamCalls  []string
	teamLimits []int

	cancelAfter int
	cancel      context.CancelFunc

	instructions string
}

func (s *stubProvider) Search(ctx context.Context, userID, query string, limit int) ([]memory.Item, error) {
	s.calls = append(s.calls, query)
	s.userIDs = append(s.userIDs, userID)
	s.limits = append(s.limits, limit)
	if s.cancel != nil && s.cancelAfter > 0 && len(s.calls) >= s.cancelAfter {
		s.cancel()
	}
	if s.searchFn != nil {
		return s.searchFn(ctx, userID, query, limit)
	}
	if err := s.errs[query]; err != nil {
		return nil, err
	}
	return s.results[query], nil
}

func (s *stubProvider) List(context.Context, string, int) ([]memory.Item, error) {
	return nil, nil
}

func (s *stubProvider) TeamRecall(_ context.Context, query string, limit int) ([]memory.Item, error) {
	s.teamCalls = append(s.teamCalls, query)
	s.teamLimits = append(s.teamLimits, limit)
	if err := s.teamErrs[query]; err != nil {
		return nil, err
	}
	return s.teamResults[query], nil
}

func (s *stubProvider) Instructions(context.Context, string) (string, error) {
	return s.instructions, nil
}

func testConfig() memory.RecallConfig {
	cfg := memory.DefaultRecallConfig()
	cfg.Timeout = 2 * time.Second
	return cfg
}

func TestRecallSkipsEmptyQueryAndUser(t *testing.T) {
	provider := &stubProvider{results: map[string][]memory.Item{
		"部署在哪": {{ID: "k1", Value: "v"}},
	}}
	r := New(provider, testConfig())
	for _, query := range []string{"", "   ", "好"} {
		if got := r.Recall(context.Background(), "u1", query); got != "" {
			t.Fatalf("query %q block = %q, want empty", query, got)
		}
	}
	if got := r.Recall(context.Background(), "", "部署在哪"); got != "" {
		t.Fatalf("empty userID block = %q", got)
	}
	if provider.calls != nil {
		t.Fatalf("provider called %d times for skipped input", len(provider.calls))
	}

	if got := New(nil, testConfig()).Recall(context.Background(), "u1", "部署在哪"); got != "" {
		t.Fatalf("nil provider block = %q", got)
	}
	var nilRecaller *Recaller
	if got := nilRecaller.Recall(context.Background(), "u1", "部署在哪"); got != "" {
		t.Fatalf("nil recaller block = %q", got)
	}
}

func TestRecallPassesQueryAndLimit(t *testing.T) {
	provider := &stubProvider{results: map[string][]memory.Item{
		"部署在哪": {{ID: "k1", Key: "project", Value: "部署在 talentc"}},
	}}
	cfg := testConfig()
	got := New(provider, cfg).Recall(context.Background(), "u1", "部署在哪")
	if len(provider.userIDs) == 0 || provider.userIDs[0] != "u1" {
		t.Fatalf("search user = %v", provider.userIDs)
	}
	if len(provider.calls) == 0 || provider.calls[0] != "部署在哪" {
		t.Fatalf("first search query = %v, want whole query first", provider.calls)
	}
	for i, limit := range provider.limits {
		if limit != cfg.Limit {
			t.Fatalf("search #%d limit = %d, want %d", i, limit, cfg.Limit)
		}
	}
	want := "[相关长期记忆]\n- id=k1 category=project：部署在 talentc\n\n"
	if got != want {
		t.Fatalf("block = %q, want %q", got, want)
	}
}

// A keyword query hits the whole string: return it and skip the fan-out.
func TestRecallWholeStringShortCircuits(t *testing.T) {
	provider := &stubProvider{results: map[string][]memory.Item{
		"部署在哪": {
			{ID: "k-whole", Key: "deploy", Value: "整串命中"},
			{ID: "k-whole-2", Key: "deploy", Value: "第二条整串命中"},
		},
		"部署": {{ID: "k-term", Key: "deploy", Value: "单词命中"}},
	}}
	block := New(provider, testConfig()).Recall(context.Background(), "u1", "部署在哪")
	lines := strings.Split(strings.TrimSpace(block), "\n")
	if len(lines) != 3 {
		t.Fatalf("block = %q", block)
	}
	if !strings.HasPrefix(lines[1], "- id=k-whole ") || !strings.HasPrefix(lines[2], "- id=k-whole-2 ") {
		t.Fatalf("block = %q, want whole-string results in order", block)
	}
	if len(provider.calls) != 1 || provider.calls[0] != "部署在哪" {
		t.Fatalf("search calls = %v, want only the whole query", provider.calls)
	}
}

func TestRecallWholeStringShortCircuitCapsItems(t *testing.T) {
	cfg := testConfig()
	items := make([]memory.Item, 0, cfg.Limit+2)
	for i := 0; i < cfg.Limit+2; i++ {
		items = append(items, memory.Item{ID: "w" + string(rune('a'+i)), Value: "v"})
	}
	provider := &stubProvider{results: map[string][]memory.Item{"部署在哪": items}}
	block := New(provider, cfg).Recall(context.Background(), "u1", "部署在哪")
	if got := HitCount(block); got != cfg.Limit {
		t.Fatalf("hit count = %d, want %d", got, cfg.Limit)
	}
	if len(provider.calls) != 1 {
		t.Fatalf("search calls = %v, want only the whole query", provider.calls)
	}
}

// A natural-language whole query misses, so the engine falls back to terms.
func TestRecallFallsBackToMultiTerm(t *testing.T) {
	provider := &stubProvider{results: map[string][]memory.Item{
		"部署前要跑什么检查": nil,
		"部署":        {{ID: "k-deploy-check", Key: "deploy", Value: "部署前必须跑 go build ./..."}},
	}}
	block := New(provider, testConfig()).Recall(context.Background(), "u1", "部署前要跑什么检查")
	if !strings.Contains(block, "- id=k-deploy-check ") {
		t.Fatalf("block = %q, want multi-term hit", block)
	}
	if len(provider.calls) != 4 || provider.calls[0] != "部署前要跑什么检查" {
		t.Fatalf("search calls = %v, want whole query then 3 terms", provider.calls)
	}
}

func TestRecallDedupesIDs(t *testing.T) {
	provider := &stubProvider{results: map[string][]memory.Item{
		"部署": {{ID: "k1", Key: "deploy", Value: "第一次出现"}},
		"在哪": {{ID: " k1 ", Key: "deploy", Value: "重复 ID 丢弃"}},
	}}
	block := New(provider, testConfig()).Recall(context.Background(), "u1", "部署在哪")
	want := "[相关长期记忆]\n- id=k1 category=deploy：第一次出现\n\n"
	if block != want {
		t.Fatalf("block = %q, want %q", block, want)
	}
	if got := HitCount(block); got != 1 {
		t.Fatalf("hit count = %d, want 1", got)
	}
}

// Term coverage is the primary rerank signal, independent of first-seen order.
func TestRecallReranksByTermCoverage(t *testing.T) {
	provider := &stubProvider{results: map[string][]memory.Item{
		"部署": {
			{ID: "k-one", Key: "ops", Value: "部署流程"},
			{ID: "k-two", Key: "ops", Value: "部署前检查清单"},
		},
		"前要": {{ID: "k-two", Key: "ops", Value: "部署前检查清单"}},
		"检查": {{ID: "k-two", Key: "ops", Value: "部署前检查清单"}},
	}}
	block := New(provider, testConfig()).Recall(context.Background(), "u1", "部署前要跑什么检查")
	lines := strings.Split(strings.TrimSpace(block), "\n")
	if len(lines) != 3 {
		t.Fatalf("block = %q", block)
	}
	if !strings.HasPrefix(lines[1], "- id=k-two ") {
		t.Fatalf("first item = %q, want 3-term hit k-two before k-one", lines[1])
	}
}

// Key/Tags, priority, and recency are secondary signals that only decide ties.
func TestRecallRerankSecondarySignals(t *testing.T) {
	newer := time.Now()
	older := newer.Add(-90 * 24 * time.Hour)
	cases := []struct {
		name     string
		first    memory.Item
		second   memory.Item
		wantHead string
	}{
		{
			name:     "key or tags hit outranks plain value hit",
			first:    memory.Item{ID: "k-plain", Key: "misc", Value: "部署约定"},
			second:   memory.Item{ID: "k-tagged", Key: "部署", Value: "约定"},
			wantHead: "k-tagged",
		},
		{
			name:     "higher priority breaks tie",
			first:    memory.Item{ID: "k-low", Key: "ops", Value: "部署", Priority: 0},
			second:   memory.Item{ID: "k-high", Key: "ops", Value: "部署", Priority: 10},
			wantHead: "k-high",
		},
		{
			name:     "newer updated_at breaks tie",
			first:    memory.Item{ID: "k-old", Key: "ops", Value: "部署", UpdatedAt: older},
			second:   memory.Item{ID: "k-new", Key: "ops", Value: "部署", UpdatedAt: newer},
			wantHead: "k-new",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			both := []memory.Item{c.first, c.second}
			provider := &stubProvider{results: map[string][]memory.Item{
				"部署": both,
				"在哪": both,
				"署在": both,
			}}
			block := New(provider, testConfig()).Recall(context.Background(), "u1", "部署在哪")
			lines := strings.Split(strings.TrimSpace(block), "\n")
			if len(lines) != 3 {
				t.Fatalf("block = %q", block)
			}
			if !strings.HasPrefix(lines[1], "- id="+c.wantHead+" ") {
				t.Fatalf("first item = %q, want %s", lines[1], c.wantHead)
			}
		})
	}
}

// Equal scores preserve first-seen order; map iteration must not leak in.
func TestRecallStableOnScoreTie(t *testing.T) {
	items := []memory.Item{
		{ID: "k-a", Key: "ops", Value: "部署", Priority: 5},
		{ID: "k-b", Key: "ops", Value: "部署", Priority: 5},
		{ID: "k-c", Key: "ops", Value: "部署", Priority: 5},
	}
	for i := 0; i < 20; i++ {
		provider := &stubProvider{results: map[string][]memory.Item{"部署": items}}
		block := New(provider, testConfig()).Recall(context.Background(), "u1", "部署在哪")
		lines := strings.Split(strings.TrimSpace(block), "\n")
		if len(lines) != 4 {
			t.Fatalf("block = %q", block)
		}
		for j, want := range []string{"k-a", "k-b", "k-c"} {
			if !strings.HasPrefix(lines[j+1], "- id="+want+" ") {
				t.Fatalf("run %d order = %q, want %s at %d", i, block, want, j+1)
			}
		}
	}
}

func TestRecallHandlesPerTermErrors(t *testing.T) {
	provider := &stubProvider{
		errs: map[string]error{"部署在哪": errors.New("database is locked")},
		results: map[string][]memory.Item{
			"部署": {{ID: "k1", Key: "deploy", Value: "单词命中"}},
		},
	}
	block := New(provider, testConfig()).Recall(context.Background(), "u1", "部署在哪")
	if !strings.Contains(block, "- id=k1 ") {
		t.Fatalf("block = %q, want hit from non-failing term", block)
	}
}

func TestRecallStopsAfterContextCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	provider := &stubProvider{
		results:     map[string][]memory.Item{},
		cancelAfter: 1,
		cancel:      cancel,
	}
	block := New(provider, testConfig()).Recall(ctx, "u1", "部署前要跑什么检查")
	if block != "" {
		t.Fatalf("block = %q, want empty", block)
	}
	if len(provider.calls) != 1 {
		t.Fatalf("search calls = %d (%v), want 1 after cancellation", len(provider.calls), provider.calls)
	}

	canceled, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	provider = &stubProvider{results: map[string][]memory.Item{}}
	if got := New(provider, testConfig()).Recall(canceled, "u1", "部署在哪"); got != "" {
		t.Fatalf("canceled block = %q, want empty", got)
	}
	if len(provider.calls) != 0 {
		t.Fatalf("provider called %d times with canceled context", len(provider.calls))
	}
}

// A slow provider is cut off by the configured budget, not by the caller.
func TestRecallTimeoutBudget(t *testing.T) {
	cfg := testConfig()
	cfg.Timeout = 20 * time.Millisecond
	provider := &stubProvider{
		searchFn: func(ctx context.Context, _ string, _ string, _ int) ([]memory.Item, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		},
	}
	start := time.Now()
	block := New(provider, cfg).Recall(context.Background(), "u1", "部署在哪")
	elapsed := time.Since(start)
	if block != "" {
		t.Fatalf("timeout block = %q, want empty", block)
	}
	if elapsed > time.Second {
		t.Fatalf("recall took %v, budget was %v", elapsed, cfg.Timeout)
	}
	if len(provider.calls) != 1 {
		t.Fatalf("search calls = %d, want 1 before timeout", len(provider.calls))
	}
	if len(provider.teamCalls) != 0 {
		t.Fatalf("team searched after timeout: %v", provider.teamCalls)
	}
}

func TestRecallCapsMergedItems(t *testing.T) {
	cfg := testConfig()
	items := make([]memory.Item, 0, cfg.Limit+3)
	for i := 0; i < cfg.Limit+3; i++ {
		items = append(items, memory.Item{
			ID:    "k" + string(rune('a'+i)),
			Value: "v",
		})
	}
	provider := &stubProvider{results: map[string][]memory.Item{
		"部署": items, "在哪": items, "署在": items,
	}}
	block := New(provider, cfg).Recall(context.Background(), "u1", "部署在哪")
	if got := HitCount(block); got != cfg.Limit {
		t.Fatalf("hit count = %d, want %d", got, cfg.Limit)
	}
}

func TestRecallTeamWholeHitShortCircuits(t *testing.T) {
	provider := &stubProvider{
		results:     map[string][]memory.Item{},
		teamResults: map[string][]memory.Item{"部署在哪": {{ID: "t1", Key: "project", Value: "团队部署约定"}}},
	}
	cfg := testConfig()
	block := New(provider, cfg).Recall(context.Background(), "u1", "部署在哪")
	if !strings.Contains(block, "[团队记忆]") || !strings.Contains(block, "- id=t1 ") {
		t.Fatalf("block = %q, want team item", block)
	}
	if len(provider.teamCalls) != 1 || provider.teamCalls[0] != "部署在哪" {
		t.Fatalf("team calls = %v, want only the whole query", provider.teamCalls)
	}
	if len(provider.teamLimits) != 1 || provider.teamLimits[0] != cfg.TeamLimit {
		t.Fatalf("team limits = %v, want %d", provider.teamLimits, cfg.TeamLimit)
	}
}

func TestRecallTeamCapsItems(t *testing.T) {
	team := make([]memory.Item, 0, 5)
	for i := 0; i < 5; i++ {
		team = append(team, memory.Item{ID: "t" + string(rune('0'+i)), Value: "v"})
	}
	provider := &stubProvider{
		results:     map[string][]memory.Item{},
		teamResults: map[string][]memory.Item{"部署在哪": team},
	}
	cfg := testConfig()
	block := New(provider, cfg).Recall(context.Background(), "u1", "部署在哪")
	if got := HitCount(block); got != cfg.TeamLimit {
		t.Fatalf("team hit count = %d, want %d", got, cfg.TeamLimit)
	}
}

func TestRecallTeamErrorsAreSilent(t *testing.T) {
	provider := &stubProvider{
		results:  map[string][]memory.Item{},
		teamErrs: map[string]error{"部署在哪": errors.New("team store unavailable")},
	}
	block := New(provider, testConfig()).Recall(context.Background(), "u1", "部署在哪")
	if block != "" {
		t.Fatalf("block = %q, want empty", block)
	}
	if len(provider.teamCalls) != 2 {
		t.Fatalf("team calls = %v, want whole query plus one fallback", provider.teamCalls)
	}
}

func TestRecallUserBlockPrecedesTeamBlock(t *testing.T) {
	provider := &stubProvider{
		results:     map[string][]memory.Item{"部署在哪": {{ID: "k1", Key: "ops", Value: "用户记忆"}}},
		teamResults: map[string][]memory.Item{"部署在哪": {{ID: "t1", Key: "ops", Value: "团队记忆"}}},
	}
	block := New(provider, testConfig()).Recall(context.Background(), "u1", "部署在哪")
	userIdx := strings.Index(block, "[相关长期记忆]")
	teamIdx := strings.Index(block, "[团队记忆]")
	if userIdx < 0 || teamIdx < 0 || userIdx > teamIdx {
		t.Fatalf("block = %q, want user section before team section", block)
	}
}

func TestRecallItemScoreClampsPriority(t *testing.T) {
	entry := &mergedRecallItem{item: memory.Item{Priority: -5}}
	if got := recallItemScore(entry, "", time.Time{}); got != 0 {
		t.Fatalf("negative priority score = %v, want 0", got)
	}
	entry = &mergedRecallItem{item: memory.Item{Priority: 15}}
	if got := recallItemScore(entry, "", time.Time{}); got != scorePriority {
		t.Fatalf("high priority score = %v, want %v", got, scorePriority)
	}
}
