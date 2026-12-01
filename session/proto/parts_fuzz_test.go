package sessionproto

import "testing"

// FuzzParseImageDataURL covers the untrusted wire path for inline images.
func FuzzParseImageDataURL(f *testing.F) {
	for _, seed := range []string{
		"data:image/png;base64,iVBORw0KGgo=",
		"data:text/plain;base64,aGVsbG8=",
		"data:image/png;base64,",
		"not-a-data-url",
		"",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		_, _, _ = ParseImageDataURL(raw)
	})
}
