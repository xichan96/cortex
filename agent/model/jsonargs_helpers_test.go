package model

import (
	"reflect"
	"testing"
)

// TestAppendUnicodeEscape covers the \u decoder extracted from stringValue:
// BMP runes, surrogate pairs, unpaired surrogates, and incomplete/invalid
// sequences that must be kept as literal text.
func TestAppendUnicodeEscape(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"bmp", "\"\\u00e9\"", "é"},
		{"surrogate pair", "\"\\ud83d\\ude00\"", "😀"},
		{"unpaired high surrogate", `"\ud800"`, "�"},
		{"incomplete sequence", `"\u12`, `\u12`},
		{"invalid hex", `"\uZZZZ"`, `\uZZZZ`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := parsePartialJSON(tt.in); got != tt.want {
				t.Fatalf("parsePartialJSON(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

// TestAppendEscapeInvalidKeepsBackslash verifies the extracted escape decoder
// leaves an unknown escape literal and re-reads the escaped byte.
func TestAppendEscapeInvalidKeepsBackslash(t *testing.T) {
	if got := parsePartialJSON(`"a\qb"`); got != `a\qb` {
		t.Fatalf("invalid escape = %q, want %q", got, `a\qb`)
	}
}

// TestObjectMemberOmitsMissingValues covers the member parser extracted from
// object: absent values, trailing commas, and a missing colon.
func TestObjectMemberOmitsMissingValues(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want map[string]any
	}{
		{"missing value before close", `{"a": }`, map[string]any{}},
		{"missing value before comma", `{"a":, "b": 1}`, map[string]any{"b": float64(1)}},
		{"truncated key", `{"a"`, map[string]any{}},
		{"truncated colon", `{"a":`, map[string]any{}},
		{"missing colon", `{"a" 1 "b": 2}`, map[string]any{"a": float64(1), "b": float64(2)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := parsePartialJSON(tt.in).(map[string]any)
			if !ok {
				t.Fatalf("not an object: %#v", parsePartialJSON(tt.in))
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("parsePartialJSON(%q) = %#v, want %#v", tt.in, got, tt.want)
			}
		})
	}
}

// TestScalarValueDispatch verifies the scalar dispatch extracted from value:
// literals, numbers, strings, and unknown words (which report ok=false).
func TestScalarValueDispatch(t *testing.T) {
	tests := []struct {
		name   string
		in     string
		want   any
		wantOK bool
	}{
		{"true", `true`, true, true},
		{"false", `false`, false, true},
		{"null", `null`, nil, true},
		{"literal prefix", `tru`, true, true},
		{"number", `12.5`, float64(12.5), true},
		{"string", `"x"`, "x", true},
		{"unknown word", `@@@`, nil, false},
		{"empty", ``, nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := &partialParser{text: tt.in}
			got, ok := p.value()
			if ok != tt.wantOK || !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("value(%q) = (%#v, %v), want (%#v, %v)", tt.in, got, ok, tt.want, tt.wantOK)
			}
		})
	}
}

// TestSkipUnknownWordProgress verifies the unknown-token skipper always
// advances at least one byte so container loops cannot spin.
func TestSkipUnknownWordProgress(t *testing.T) {
	p := &partialParser{text: "@@@ tail"}
	got, ok := p.skipUnknownWord()
	if got != nil || ok {
		t.Fatalf("skipUnknownWord = (%v, %v), want (nil, false)", got, ok)
	}
	if p.pos != len("@@@") {
		t.Fatalf("pos = %d, want %d (stopped before delimiter)", p.pos, len("@@@"))
	}
}
