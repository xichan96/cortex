package tokencount

import "testing"

func TestEstimate(t *testing.T) {
	cases := []struct {
		name string
		text string
		want int
	}{
		{"empty", "", 0},
		{"short ascii below one token", "abc", 0},
		{"exactly four ascii", "abcd", 1},
		{"eight ascii", "abcdefgh", 2},
		{"ascii with spaces", "hello world", 2},
		{"single CJK rune", "中", 2},
		{"two CJK runes", "中文", 4},
		{"four CJK runes", "中文中文", 8},
		{"single emoji", "😀", 2},
		{"two emoji", "😀😀", 4},
		{"emoji with skin tone modifier", "👍🏽", 4},
		{"mixed ascii and CJK", "mixed 中 en 123", 5},
		{"ascii plus CJK", "abcd中文", 5},
		{"newlines count as ascii", "\n\n\n\n", 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Estimate(tc.text); got != tc.want {
				t.Fatalf("Estimate(%q) = %d, want %d", tc.text, got, tc.want)
			}
		})
	}
}

// TestEstimateMonotonic checks the estimate never decreases when text grows,
// which callers rely on when they use it as a budget.
func TestEstimateMonotonic(t *testing.T) {
	parts := []string{"abcd", "中文", "😀", "x", "efgh"}
	prev := 0
	text := ""
	for _, p := range parts {
		text += p
		got := Estimate(text)
		if got < prev {
			t.Fatalf("Estimate(%q) = %d decreased from %d", text, got, prev)
		}
		prev = got
	}
}

func TestEstimateZeroValueIsZero(t *testing.T) {
	var s string
	if got := Estimate(s); got != 0 {
		t.Fatalf("Estimate(zero value) = %d, want 0", got)
	}
}
