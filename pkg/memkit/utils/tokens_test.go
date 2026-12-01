package utils

import (
	"testing"

	"github.com/xichan96/cortex/pkg/tokencount"
)

func TestEstimateTokens(t *testing.T) {
	cases := []struct {
		name string
		text string
		want int
	}{
		{"empty", "", 0},
		{"ascii below one token", "abc", 0},
		{"ascii", "abcdefgh", 2},
		{"cjk", "中文", 4},
		{"mixed", "mixed 中 en 123", 5},
		{"emoji", "😀😀", 4},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := EstimateTokens(tc.text)
			if got != tc.want {
				t.Fatalf("EstimateTokens(%q) = %d, want %d", tc.text, got, tc.want)
			}
			if got != tokencount.Estimate(tc.text) {
				t.Fatalf("EstimateTokens(%q) = %d, want shared tokencount %d", tc.text, got, tokencount.Estimate(tc.text))
			}
		})
	}
}
