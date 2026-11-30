package memory

import (
	"testing"
	"time"
)

func TestRecallConfigNormalizeDefaults(t *testing.T) {
	var zero RecallConfig
	got := zero.Normalize()
	want := DefaultRecallConfig()
	if got != want {
		t.Fatalf("normalized zero = %+v, want %+v", got, want)
	}
	if got := want.Normalize(); got != want {
		t.Fatalf("default changed by Normalize: %+v", got)
	}
}

func TestRecallConfigNormalizePreservesOverrides(t *testing.T) {
	cfg := RecallConfig{
		Limit:              2,
		TeamLimit:          1,
		MinQueryRunes:      3,
		MaxQueryRunes:      50,
		ContentRunes:       40,
		MaxBlockRunes:      500,
		Timeout:            10 * time.Millisecond,
		MaxSearchTerms:     2,
		TeamMaxSearchTerms: 1,
	}
	if got := cfg.Normalize(); got != cfg {
		t.Fatalf("normalized = %+v, want %+v", got, cfg)
	}
}
