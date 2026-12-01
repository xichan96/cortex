package model

import "testing"

// FuzzParseToolArguments asserts that arbitrary model output never panics the
// tool-argument repairer. The parser is on the untrusted model-output path.
func FuzzParseToolArguments(f *testing.F) {
	for _, seed := range []string{
		`{}`,
		`{"path":"a"}`,
		`{"a":1,"b":[1,2,3]}`,
		"```json\n{\"a\":1}\n```",
		`{"a":`,
		"\x00\xff",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, text string) {
		_, _ = ParseToolArguments(text)
	})
}
