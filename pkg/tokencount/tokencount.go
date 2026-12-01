// Package tokencount provides the single rough token estimator shared by the
// agent runtime, chat storage, and long-term memory subsystems.
//
// It is deliberately a cheap approximation, not a tokenizer: it exists to make
// compaction/truncation budgets monotonic and consistent across packages.
// Callers that need provider-accurate counts must use the provider's tokenizer.
//
// Semantics (pinned by the package tests):
//   - empty text costs 0 tokens;
//   - ASCII characters cost 1/4 token each, rounded down, so short ASCII
//     snippets can cost 0;
//   - every non-ASCII rune costs 2 tokens (CJK characters are usually one
//     rune; multi-rune emoji cost 2 per rune);
//   - invalid UTF-8 decodes to U+FFFD and is therefore charged as non-ASCII.
package tokencount

// Estimate returns a rough token estimate for text.
func Estimate(text string) int {
	asciiCount := 0
	nonASCII := 0
	for _, r := range text {
		if r < 128 {
			asciiCount++
		} else {
			nonASCII++
		}
	}
	return asciiCount/4 + nonASCII*2
}
