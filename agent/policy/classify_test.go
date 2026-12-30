package policy

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestNormalizeVerdict(t *testing.T) {
	cases := []struct {
		raw  string
		want Verdict
		ok   bool
	}{
		{"allow", VerdictAllow, true},
		{"  ASK ", VerdictAsk, true},
		{"Deny", VerdictDeny, true},
		{"", "", false},
		{"maybe", "", false},
		{"allowed", "", false},
	}
	for _, tc := range cases {
		got, ok := NormalizeVerdict(tc.raw)
		if got != tc.want || ok != tc.ok {
			t.Errorf("NormalizeVerdict(%q) = (%q, %v), want (%q, %v)", tc.raw, got, ok, tc.want, tc.ok)
		}
	}
}

func TestClassifyActionNilClassifierKeepsPrompt(t *testing.T) {
	out := ClassifyAction(context.Background(), nil, ActionClassifyRequest{Tool: "Bash", Command: "git push"})
	if out.Classified || out.Failed || out.Verdict != "" {
		t.Fatalf("nil classifier outcome = %+v, want zero value", out)
	}
	// A typed nil func must not panic and must fail closed.
	var fn ClassifyFunc
	out = ClassifyAction(context.Background(), fn, ActionClassifyRequest{Tool: "Bash", Command: "git push"})
	if !out.Classified || !out.Failed || out.Verdict != VerdictDeny {
		t.Fatalf("typed-nil classifier outcome = %+v, want deny/failed", out)
	}
}

func TestClassifyActionVerdicts(t *testing.T) {
	ctx := context.Background()
	req := ActionClassifyRequest{Tool: "Bash", Command: "git commit -m test", Cwd: "/tmp/ws"}

	out := ClassifyAction(ctx, ClassifyFunc(func(_ context.Context, got ActionClassifyRequest) (string, string, error) {
		if got != req {
			t.Errorf("request = %+v, want %+v", got, req)
		}
		return "allow", "  routine git commit  ", nil
	}), req)
	if !out.Classified || out.Failed || out.Verdict != VerdictAllow || out.Reason != "routine git commit" {
		t.Fatalf("allow outcome = %+v", out)
	}

	out = ClassifyAction(ctx, ClassifyFunc(func(context.Context, ActionClassifyRequest) (string, string, error) {
		return "ask", "risky but maybe intended", nil
	}), req)
	if out.Verdict != VerdictAsk || out.Failed || !out.Classified {
		t.Fatalf("ask outcome = %+v", out)
	}

	out = ClassifyAction(ctx, ClassifyFunc(func(context.Context, ActionClassifyRequest) (string, string, error) {
		return "deny", "pushes to production", nil
	}), req)
	if out.Verdict != VerdictDeny || out.Failed || !out.Classified {
		t.Fatalf("deny outcome = %+v", out)
	}
}

func TestClassifyActionFailsClosed(t *testing.T) {
	ctx := context.Background()
	req := ActionClassifyRequest{Tool: "Bash", Command: "git commit -m test"}

	// An error from the classifier is deny, never a silent allow.
	out := ClassifyAction(ctx, ClassifyFunc(func(context.Context, ActionClassifyRequest) (string, string, error) {
		return "", "", errors.New("gateway timeout")
	}), req)
	if !out.Classified || !out.Failed || out.Verdict != VerdictDeny || !strings.Contains(out.Reason, "gateway timeout") {
		t.Fatalf("error outcome = %+v, want deny with cause", out)
	}

	// An empty verdict is deny.
	out = ClassifyAction(ctx, ClassifyFunc(func(context.Context, ActionClassifyRequest) (string, string, error) {
		return "", "", nil
	}), req)
	if !out.Failed || out.Verdict != VerdictDeny {
		t.Fatalf("empty verdict outcome = %+v, want deny", out)
	}

	// An unknown verdict is deny.
	out = ClassifyAction(ctx, ClassifyFunc(func(context.Context, ActionClassifyRequest) (string, string, error) {
		return "maybe", "unsure", nil
	}), req)
	if !out.Failed || out.Verdict != VerdictDeny || !strings.Contains(out.Reason, "unknown verdict") {
		t.Fatalf("unknown verdict outcome = %+v, want deny", out)
	}

	// A classifier that both errors and returns allow must still deny.
	out = ClassifyAction(ctx, ClassifyFunc(func(context.Context, ActionClassifyRequest) (string, string, error) {
		return "allow", "", errors.New("partial reply")
	}), req)
	if out.Verdict != VerdictDeny {
		t.Fatalf("error+allow outcome = %+v, want deny", out)
	}
}
