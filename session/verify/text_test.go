package verify

import "testing"

func TestTextContains(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		text     string
		needle   string
		wantOK   bool
		wantWord string
	}{
		{name: "empty needle always passes", text: "anything", needle: "   ", wantOK: true},
		{name: "both empty passes", text: "", needle: "", wantOK: true},
		{name: "substring present", text: "build succeeded in 3s", needle: "succeeded", wantOK: true},
		{name: "needle is trimmed before matching", text: "build succeeded", needle: "  succeeded \n", wantOK: true},
		{name: "substring missing", text: "build failed", needle: "succeeded", wantOK: false, wantWord: "text does not contain required substring"},
		{name: "matching is case sensitive", text: "BUILD SUCCEEDED", needle: "succeeded", wantOK: false, wantWord: "text does not contain required substring"},
		{name: "multiline text", text: "line one\nline two", needle: "line two", wantOK: true},
		{name: "unicode text", text: "编译成功 ✅", needle: "成功", wantOK: true},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ok, reason := TextContains(tt.text, tt.needle)
			if ok != tt.wantOK {
				t.Fatalf("ok = %v, want %v (reason %q)", ok, tt.wantOK, reason)
			}
			if reason != tt.wantWord {
				t.Fatalf("reason = %q, want %q", reason, tt.wantWord)
			}
		})
	}
}

func TestOptionalSubstring(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		text string
		sub  string
		want bool
	}{
		{name: "empty sub passes", text: "anything", sub: "", want: true},
		{name: "whitespace sub passes", text: "anything", sub: " \t ", want: true},
		{name: "present", text: "hello world", sub: "world", want: true},
		{name: "present after trimming", text: "hello world", sub: " world ", want: true},
		{name: "absent", text: "hello world", sub: "planet", want: false},
		{name: "case sensitive", text: "Hello", sub: "hello", want: false},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := OptionalSubstring(tt.text, tt.sub); got != tt.want {
				t.Fatalf("OptionalSubstring(%q, %q) = %v, want %v", tt.text, tt.sub, got, tt.want)
			}
		})
	}
}
