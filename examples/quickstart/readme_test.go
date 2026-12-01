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
		readme, err := os.ReadFile(path) //nolint:gosec // fixed README paths in the repo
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

	snippet, err := os.ReadFile("memory_snippet.txt")
	if err != nil {
		t.Fatalf("read memory_snippet.txt: %v", err)
	}
	wantMemory := strings.TrimSpace(string(snippet))
	readmeCN, err := os.ReadFile("../../README-CN.md")
	if err != nil {
		t.Fatalf("read README-CN.md: %v", err)
	}
	found := false
	for _, block := range goBlocks(string(readmeCN)) {
		if strings.Contains(block, "redismemory.NewRedisMemoryProvider") {
			found = true
			if strings.TrimSpace(block) != wantMemory {
				t.Fatalf("README-CN.md memory block drifted from examples/quickstart/memory_snippet.txt\n--- README ---\n%s\n--- snippet ---\n%s", block, wantMemory)
			}
		}
	}
	if !found {
		t.Fatal("README-CN.md memory example is missing")
	}
}

func goBlocks(text string) []string {
	var blocks []string
	for {
		start := strings.Index(text, "```go\n")
		if start < 0 {
			return blocks
		}
		start += len("```go\n")
		end := strings.Index(text[start:], "\n```")
		if end < 0 {
			return blocks
		}
		blocks = append(blocks, text[start:start+end])
		text = text[start+end+len("\n```"):]
	}
}
