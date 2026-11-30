package recall

import (
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/xichan96/cortex/agent/memory"
)

func TestFormatBlockNormalizesAndDeduplicates(t *testing.T) {
	cfg := memory.DefaultRecallConfig()
	got := formatRecallBlock([]memory.Item{
		{ID: "k1", Key: "project", Value: "部署在 talentc\n用 docker"},
		{ID: "k1", Key: "project", Value: "重复 ID 丢弃"},
		{ID: "", Key: "x", Value: "没有 ID 丢弃"},
		{ID: "k2", Key: "x", Value: "   \n  "},
		{ID: "k3", Value: "默认分类"},
	}, cfg)
	want := "[相关长期记忆]\n" +
		"- id=k1 category=project：部署在 talentc 用 docker\n" +
		"- id=k3 category=default：默认分类\n\n"
	if got != want {
		t.Fatalf("block = %q, want %q", got, want)
	}
	if got := formatRecallBlock(nil, cfg); got != "" {
		t.Fatalf("empty items block = %q", got)
	}
}

func TestFormatBlockTruncatesContent(t *testing.T) {
	cfg := memory.DefaultRecallConfig()
	long := strings.Repeat("长", cfg.ContentRunes+20)
	got := formatRecallBlock([]memory.Item{{ID: "k1", Value: long}}, cfg)
	lines := strings.Split(strings.TrimSpace(got), "\n")
	if len(lines) != 2 {
		t.Fatalf("lines = %d: %q", len(lines), got)
	}
	want := "- id=k1 category=default：" + strings.Repeat("长", cfg.ContentRunes) + "…"
	if lines[1] != want {
		t.Fatalf("line = %q, want %q", lines[1], want)
	}
}

func TestFormatBlockCapsBlock(t *testing.T) {
	cfg := memory.DefaultRecallConfig()
	items := make([]memory.Item, 0, 20)
	for i := 0; i < 20; i++ {
		items = append(items, memory.Item{
			ID:    strings.Repeat("x", 200) + strconv.Itoa(i),
			Value: "v",
		})
	}
	got := formatRecallBlock(items, cfg)
	if !strings.Contains(got, "更多相关记忆已省略") {
		t.Fatalf("block missing omission marker: %q", got)
	}
	if runes := utf8.RuneCountInString(got); runes > cfg.MaxBlockRunes+100 {
		t.Fatalf("block runes = %d, over budget %d", runes, cfg.MaxBlockRunes)
	}
}

func TestFormatTeamBlockUsesTeamHeader(t *testing.T) {
	cfg := memory.DefaultRecallConfig()
	got := formatTeamRecallBlock([]memory.Item{{ID: "t1", Key: "project", Value: "团队约定"}}, cfg)
	want := "[团队记忆]\n- id=t1 category=project：团队约定\n\n"
	if got != want {
		t.Fatalf("team block = %q, want %q", got, want)
	}
}

func TestHitCountCountsInjectedLinesOnly(t *testing.T) {
	cfg := memory.DefaultRecallConfig()
	block := formatRecallBlock([]memory.Item{
		{ID: "k1", Key: "project", Value: "部署在 talentc"},
		{ID: "k2", Value: "默认分类"},
	}, cfg)
	if got := HitCount(block); got != 2 {
		t.Fatalf("hit count = %d, want 2", got)
	}
	if got := HitCount(""); got != 0 {
		t.Fatalf("empty hit count = %d", got)
	}
	// The omission marker is not a hit.
	if got := HitCount("[相关长期记忆]\n- （更多相关记忆已省略）\n"); got != 0 {
		t.Fatalf("omission marker counted: %d", got)
	}
}
