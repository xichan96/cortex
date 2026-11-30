package attachment

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestParseToleratesBadJSON(t *testing.T) {
	if got := Parse(""); len(got) != 0 {
		t.Fatalf("empty = %#v", got)
	}
	if got := Parse("not json"); len(got) != 0 {
		t.Fatalf("bad json = %#v", got)
	}
	got := Parse(`[{"kind":"file","ref":"a.txt"}]`)
	if len(got) != 1 || got[0].Ref != "a.txt" {
		t.Fatalf("parsed = %#v", got)
	}
}

func TestNormalize(t *testing.T) {
	valid := []struct {
		name string
		in   Attachment
		want Attachment
	}{
		{
			name: "file trims and clears content",
			in:   Attachment{Kind: " file ", Ref: " a.txt ", Title: " t ", Content: "ignored"},
			want: Attachment{Kind: KindFile, Ref: "a.txt", Title: "t"},
		},
		{
			name: "reference clears content",
			in:   Attachment{Kind: KindReference, Ref: "msg_1#2", Content: "data:...", Title: "pic"},
			want: Attachment{Kind: KindReference, Ref: "msg_1#2", Title: "pic"},
		},
		{
			name: "skill clears content",
			in:   Attachment{Kind: KindSkill, Ref: "alpha", Content: "body"},
			want: Attachment{Kind: KindSkill, Ref: "alpha"},
		},
		{
			name: "research keeps content",
			in:   Attachment{Kind: KindResearch, Ref: "r1", Title: "R", Content: " snippet "},
			want: Attachment{Kind: KindResearch, Ref: "r1", Title: "R", Content: "snippet"},
		},
	}
	for _, tc := range valid {
		got, ok := Normalize(tc.in)
		if !ok {
			t.Fatalf("%s: rejected", tc.name)
		}
		if got != tc.want {
			t.Fatalf("%s: got %#v, want %#v", tc.name, got, tc.want)
		}
	}

	reject := []Attachment{
		{Kind: "unknown", Ref: "x"},
		{Kind: KindFile, Ref: ""},
		{Kind: KindFile, Ref: "a\tb"},
		{Kind: KindFile, Ref: "src/*.ts"},
		{Kind: KindFile, Ref: strings.Repeat("a", MaxRefRunes+1)},
		{Kind: KindReference, Ref: "not-a-ref"},
		{Kind: KindReference, Ref: "msg#x"},
	}
	for _, item := range reject {
		if _, ok := Normalize(item); ok {
			t.Fatalf("Normalize(%#v) should reject", item)
		}
	}

	// Long titles are truncated, not rejected.
	long := strings.Repeat("字", MaxTitleRunes+10)
	got, ok := Normalize(Attachment{Kind: KindResearch, Ref: "r", Title: long})
	if !ok || utf8.RuneCountInString(got.Title) != MaxTitleRunes {
		t.Fatalf("title truncation = %q (%d runes)", got.Title, utf8.RuneCountInString(got.Title))
	}

	// Research content above the cap is truncated.
	big := strings.Repeat("中", MaxContentRunes+50)
	got, ok = Normalize(Attachment{Kind: KindResearch, Ref: "r", Content: big})
	if !ok || utf8.RuneCountInString(got.Content) != MaxContentRunes {
		t.Fatalf("content truncation = %d runes", utf8.RuneCountInString(got.Content))
	}
}

func TestParseReferenceRef(t *testing.T) {
	cases := []struct {
		ref   string
		id    string
		index int
		ok    bool
	}{
		{"msg_1#0", "msg_1", 0, true},
		{"3f2a-uuid#12", "3f2a-uuid", 12, true},
		{" msg#3 ", "msg", 3, true},
		{"#3", "", 0, false},
		{"msg#", "", 0, false},
		{"msg#-1", "", 0, false},
		{"msg#x", "", 0, false},
		{"msg#12345", "", 0, false},
		{"msg with space#1", "", 0, false},
		{"msg#1#2", "", 0, false},
		{strings.Repeat("a", MaxReferenceMessageIDRunes+1) + "#0", "", 0, false},
	}
	for _, tc := range cases {
		id, index, ok := ParseReferenceRef(tc.ref)
		if ok != tc.ok || (ok && (id != tc.id || index != tc.index)) {
			t.Fatalf("ParseReferenceRef(%q) = (%q,%d,%v), want (%q,%d,%v)",
				tc.ref, id, index, ok, tc.id, tc.index, tc.ok)
		}
	}
}

func TestTruncateRunesAndFirstNonEmpty(t *testing.T) {
	if got := TruncateRunes("你好世界", 2); got != "你好" {
		t.Fatalf("TruncateRunes = %q", got)
	}
	if got := TruncateRunes("abc", 0); got != "abc" {
		t.Fatalf("n<=0 should not truncate, got %q", got)
	}
	if got := FirstNonEmpty(" ", "", "x", "y"); got != "x" {
		t.Fatalf("FirstNonEmpty = %q", got)
	}
	if got := FirstNonEmpty(" ", ""); got != "" {
		t.Fatalf("FirstNonEmpty empty = %q", got)
	}
}

func TestKindValid(t *testing.T) {
	for _, k := range []Kind{KindFile, KindSkill, KindResearch, KindReference} {
		if !k.Valid() {
			t.Fatalf("%q should be valid", k)
		}
	}
	if Kind("").Valid() {
		t.Fatal("empty kind should be invalid")
	}
}

func TestHasControlRunes(t *testing.T) {
	if HasControlRunes("a\tb") != true {
		t.Fatal("tab should count as control")
	}
	if HasControlRunes("你好/abc") {
		t.Fatal("plain text should be clean")
	}
}
