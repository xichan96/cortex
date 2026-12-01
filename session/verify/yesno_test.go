package verify

import "testing"

func TestParseYesNoAnswer(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		reply      string
		wantOK     bool
		wantReason string
	}{
		{name: "empty reply", reply: "", wantOK: false, wantReason: "empty model reply"},
		{name: "whitespace only reply", reply: " \n\t ", wantOK: false, wantReason: "empty model reply"},
		{name: "bare yes", reply: "Yes", wantOK: true},
		{name: "lowercase yes with trailing space", reply: "  yes  ", wantOK: true},
		{name: "yes with punctuation", reply: "Yes!", wantOK: true},
		{name: "yes comma explanation", reply: "Yes, the build passes", wantOK: true},
		{name: "yes full sentence", reply: "Yes the command completed", wantOK: true},
		{name: "yes on first line", reply: "Yes\nthe rest is ignored", wantOK: true},
		{name: "yes followed by digit", reply: "yes123", wantOK: true},
		{name: "yes glued to word does not pass", reply: "yesplease", wantOK: false, wantReason: "yesplease"},
		{name: "yesterday is not yes", reply: "Yesterday it passed", wantOK: false, wantReason: "Yesterday it passed"},
		{name: "bare no", reply: "no", wantOK: false, wantReason: ""},
		{name: "uppercase bare no", reply: "NO", wantOK: false, wantReason: ""},
		{name: "no with punctuation only", reply: "No.", wantOK: false, wantReason: ""},
		{name: "no with close paren only", reply: "NO)", wantOK: false, wantReason: ""},
		{name: "no with colon", reply: "no: missing artifact", wantOK: false, wantReason: "missing artifact"},
		{name: "no with comma", reply: "No, tests failed", wantOK: false, wantReason: "tests failed"},
		{name: "no with dash", reply: "no-way", wantOK: false, wantReason: "way"},
		{name: "no with following line", reply: "No\nBecause it failed", wantOK: false, wantReason: "Because it failed"},
		{name: "no with blank following line", reply: "no\n\nsecond", wantOK: false, wantReason: "second"},
		{name: "nope is not no", reply: "nope", wantOK: false, wantReason: "nope"},
		{name: "not is not no", reply: "not sure", wantOK: false, wantReason: "not sure"},
		{name: "unparseable reply", reply: "Maybe later", wantOK: false, wantReason: "Maybe later"},
		{name: "unparseable reply is trimmed", reply: "  Maybe later  ", wantOK: false, wantReason: "Maybe later"},
		{name: "leading newline is trimmed", reply: "\nbecause", wantOK: false, wantReason: "because"},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ok, reason := ParseYesNoAnswer(tt.reply)
			if ok != tt.wantOK {
				t.Fatalf("ok = %v, want %v (reason %q)", ok, tt.wantOK, reason)
			}
			if reason != tt.wantReason {
				t.Fatalf("reason = %q, want %q", reason, tt.wantReason)
			}
		})
	}
}

func TestNoWordBoundary(t *testing.T) {
	t.Parallel()

	tests := []struct {
		in   string
		want bool
	}{
		{in: "no", want: true},
		{in: "n", want: false},
		{in: "", want: false},
		{in: "no ", want: true},
		{in: "no:", want: true},
		{in: "no,", want: true},
		{in: "no.", want: true},
		{in: "no-", want: true},
		{in: "no)", want: true},
		{in: "not", want: false},
		{in: "nope", want: false},
	}
	for _, tt := range tests {
		if got := noWordBoundary(tt.in); got != tt.want {
			t.Errorf("noWordBoundary(%q) = %v, want %v", tt.in, got, tt.want)
		}
	}
}

func TestIsASCIILetter(t *testing.T) {
	t.Parallel()

	for _, b := range []byte{'a', 'z', 'A', 'Z'} {
		if !isASCIILetter(b) {
			t.Errorf("isASCIILetter(%q) = false, want true", b)
		}
	}
	for _, b := range []byte{'0', ' ', '-', 0xE2, '_'} {
		if isASCIILetter(b) {
			t.Errorf("isASCIILetter(%q) = true, want false", b)
		}
	}
}
