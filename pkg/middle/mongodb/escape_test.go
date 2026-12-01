package mongodb

import "testing"

func TestEscapeLikeString(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "empty", in: "", want: ""},
		{name: "plain text", in: "hello world", want: "hello world"},
		{name: "percent", in: "50%", want: "50"},
		{name: "underscore", in: "a_b", want: "ab"},
		{name: "backslash", in: `a\b`, want: "ab"},
		{name: "square brackets", in: "a[b]c", want: "abc"},
		{name: "parentheses", in: "f(x)", want: "fx"},
		{name: "asterisk", in: "a*b", want: "ab"},
		{name: "dot", in: "a.b", want: "ab"},
		{name: "dollar", in: "$where", want: "where"},
		{name: "caret", in: "^start", want: "start"},
		{name: "question mark", in: "what?", want: "what"},
		{
			name: "all regex metacharacters",
			in:   `a%b_c\d[e]f(g)h*i.j$k^l?m`,
			want: "abcdefghijklm",
		},
		{name: "unicode is preserved", in: "你好.世界", want: "你好世界"},
		{name: "emoji is preserved", in: "ok✅", want: "ok✅"},
		{name: "only metacharacters", in: `.%_[]()*$^?\`, want: ""},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := EscapeLikeString(tt.in); got != tt.want {
				t.Fatalf("EscapeLikeString(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}
