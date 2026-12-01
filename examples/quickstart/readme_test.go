package main

import (
	"os"
	"strings"
	"testing"
)

// TestREADMEQuickstartMatches keeps the README snippets and this program in
// sync. The first ```go block in each README must be exactly the body of
// examples/quickstart/main.go starting at "package main".
func TestREADMEQuickstartMatches(t *testing.T) {
	source, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatalf("read main.go: %v", err)
	}
	body := string(source)
	if i := strings.Index(body, "package main"); i >= 0 {
		body = body[i:]
	}
	body = strings.TrimSpace(body)

	for _, path := range []string{"../../README.md", "../../README-CN.md"} {
		readme, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		text := string(readme)
		start := strings.Index(text, "```go\n")
		if start < 0 {
			t.Fatalf("%s: no go code block", path)
		}
		start += len("```go\n")
		end := strings.Index(text[start:], "\n```")
		if end < 0 {
			t.Fatalf("%s: unterminated go code block", path)
		}
		got := strings.TrimSpace(text[start : start+end])
		if got != body {
			t.Fatalf("%s quickstart block drifted from examples/quickstart/main.go\n--- README ---\n%s\n--- main.go ---\n%s", path, got, body)
		}
	}
}
