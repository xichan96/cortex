package prompts

import (
	"strings"
	"testing"
)

func TestToolGuidanceCoversPiStyleRules(t *testing.T) {
	cases := []struct {
		name string
		text string
		want []string
	}{
		{"read", ReadToolGuidance, []string{"parallel", "do not re-read", "directory paths are rejected"}},
		{"edit", EditToolGuidance, []string{"hunks", "same file", "one response", "do not read the file back"}},
		{"write", WriteToolGuidance, []string{"new files", "complete rewrites"}},
	}
	for _, tc := range cases {
		if strings.TrimSpace(tc.text) == "" {
			t.Errorf("%s guidance is empty", tc.name)
		}
		lower := strings.ToLower(tc.text)
		for _, w := range tc.want {
			if !strings.Contains(lower, strings.ToLower(w)) {
				t.Errorf("%s guidance missing %q", tc.name, w)
			}
		}
	}
}
