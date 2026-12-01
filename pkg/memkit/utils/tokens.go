package utils

import "github.com/xichan96/cortex/pkg/tokencount"

// EstimateTokens returns a rough token estimate for text.
//
// It delegates to tokencount.Estimate, the single implementation shared by the
// agent runtime, chat storage, and memory subsystems.
func EstimateTokens(text string) int {
	return tokencount.Estimate(text)
}
