package attachment

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestPathPolicyFileAllowed(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	policy := PathPolicy{Roots: func(context.Context, string) []string { return []string{root} }}
	if !policy.FileAllowed(context.Background(), "conv", "a.txt") {
		t.Fatal("file in root should be allowed")
	}
	if policy.FileAllowed(context.Background(), "conv", "missing.txt") {
		t.Fatal("missing file should be rejected")
	}

	// A stricter host callback overrides root containment.
	strict := PathPolicy{
		Roots:       policy.Roots,
		PathAllowed: func(context.Context, string, string) bool { return false },
	}
	if strict.FileAllowed(context.Background(), "conv", "a.txt") {
		t.Fatal("PathAllowed should take precedence")
	}
}

func TestPathPolicyCheckAccess(t *testing.T) {
	policy := PathPolicy{}
	if err := policy.CheckAccess(context.Background(), "u", "c"); err != nil {
		t.Fatalf("nil Authorize = %v", err)
	}
	sentinel := errors.New("denied")
	policy.Authorize = func(context.Context, string, string) error { return sentinel }
	if err := policy.CheckAccess(context.Background(), "u", "c"); !errors.Is(err, sentinel) {
		t.Fatalf("Authorize = %v", err)
	}
}

func TestValidator(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	loader := fakeLoader(map[string]Image{
		"m#1": {Data: []byte{1}, MIMEType: "image/png", Size: 1},
	})
	validator := Validator{
		Policy: PathPolicy{Roots: func(context.Context, string) []string { return []string{root} }},
		Loader: loader,
	}
	ctx := context.Background()

	item, err := validator.Validate(ctx, "u", "c", Attachment{Kind: KindFile, Ref: "a.txt", Content: "dropped"})
	if err != nil {
		t.Fatalf("valid file: %v", err)
	}
	if item.Content != "" {
		t.Fatalf("content should be cleared: %#v", item)
	}

	if _, err := validator.Validate(ctx, "u", "c", Attachment{Kind: KindFile, Ref: "missing.txt"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("missing file err = %v", err)
	}
	if _, err := validator.Validate(ctx, "u", "c", Attachment{Kind: "bogus", Ref: "x"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad kind err = %v", err)
	}
	if _, err := validator.Validate(ctx, "u", "c", Attachment{Kind: KindReference, Ref: "m#1"}); err != nil {
		t.Fatalf("valid reference: %v", err)
	}
	if _, err := validator.Validate(ctx, "u", "c", Attachment{Kind: KindReference, Ref: "m#9"}); !errors.Is(err, ErrReferenceInvalid) {
		t.Fatalf("bad reference err = %v", err)
	}

	// Authorize errors pass through untouched.
	denied := errors.New("denied")
	blocked := Validator{
		Policy: PathPolicy{Authorize: func(context.Context, string, string) error { return denied }},
	}
	if _, err := blocked.Validate(ctx, "u", "c", Attachment{Kind: KindResearch, Ref: "r"}); !errors.Is(err, denied) {
		t.Fatalf("authorize err = %v", err)
	}

	// No loader rejects references but still accepts research items.
	noLoader := Validator{Policy: validator.Policy}
	if _, err := noLoader.Validate(ctx, "u", "c", Attachment{Kind: KindReference, Ref: "m#1"}); !errors.Is(err, ErrReferenceInvalid) {
		t.Fatalf("nil loader err = %v", err)
	}
	if _, err := noLoader.Validate(ctx, "u", "c", Attachment{Kind: KindResearch, Ref: "r"}); err != nil {
		t.Fatalf("research without loader: %v", err)
	}
}
