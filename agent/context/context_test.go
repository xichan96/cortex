package context

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xichan96/cortex/agent/context/attachment"
	"github.com/xichan96/cortex/agent/context/preamble"
	"github.com/xichan96/cortex/agent/types"
)

type fakeAttachments struct {
	items []attachment.Attachment
	err   error
	calls int
}

func (f *fakeAttachments) ContextAttachments(context.Context, string) ([]attachment.Attachment, error) {
	f.calls++
	return f.items, f.err
}

type fakeInstructions struct{ block string }

func (f fakeInstructions) WorkspaceInstructions(context.Context, string) string { return f.block }

type fakeExecution struct{ note string }

func (f fakeExecution) ExecutionPlaneNote(context.Context, string) string { return f.note }

type fakeSkills struct {
	skill     preamble.Skill
	found     bool
	expansion preamble.SkillExpansion
	err       error
	args      string
	maxBytes  int
}

func (f *fakeSkills) LookupSkill(context.Context, string) (preamble.Skill, bool) {
	return f.skill, f.found
}

func (f *fakeSkills) ExpandSkill(_ context.Context, _, args string, maxBytes int) (preamble.SkillExpansion, error) {
	f.args, f.maxBytes = args, maxBytes
	return f.expansion, f.err
}

func TestNewDefaultsImageBudget(t *testing.T) {
	builder := New(Options{})
	budget := builder.RemainingImageBudget([]int{1024})
	if budget.Images != DefaultMaxImages-1 {
		t.Fatalf("images = %d", budget.Images)
	}
	if budget.Bytes != DefaultMaxImageBytes-1024 {
		t.Fatalf("bytes = %d", budget.Bytes)
	}

	custom := New(Options{MaxImages: 1, MaxImageBytes: 10})
	if budget := custom.RemainingImageBudget(nil); budget.Images != 1 || budget.Bytes != 10 {
		t.Fatalf("custom budget = %+v", budget)
	}
}

func TestLoadAttachments(t *testing.T) {
	items := []attachment.Attachment{{Kind: attachment.KindFile, Ref: "a.txt"}}
	provider := &fakeAttachments{items: items}
	builder := New(Options{Attachments: provider})
	got := builder.LoadAttachments(context.Background(), "conv")
	if len(got) != 1 || got[0].Ref != "a.txt" {
		t.Fatalf("items = %#v", got)
	}

	provider.err = errors.New("broken row")
	if got := builder.LoadAttachments(context.Background(), "conv"); got != nil {
		t.Fatalf("load error should yield nil, got %#v", got)
	}
	if got := New(Options{}).LoadAttachments(context.Background(), "conv"); got != nil {
		t.Fatalf("nil provider = %#v", got)
	}
	if got := (*Builder)(nil).LoadAttachments(context.Background(), "conv"); got != nil {
		t.Fatalf("nil builder = %#v", got)
	}
}

func TestPreambleComposesPrefixAndItems(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	builder := New(Options{
		Instructions:   fakeInstructions{block: "INSTRUCTIONS\n"},
		ExecutionPlane: fakeExecution{note: "PLANE"},
		Paths: attachment.PathPolicy{
			Roots: func(context.Context, string) []string { return []string{root} },
		},
	})
	got := builder.Preamble(context.Background(), "conv", []attachment.Attachment{
		{Kind: attachment.KindFile, Ref: "a.txt"},
	}, nil)
	if !strings.HasPrefix(got, "INSTRUCTIONS\nPLANE\n\n") {
		t.Fatalf("prefix order = %q", got)
	}
	if !strings.Contains(got, "hello") {
		t.Fatalf("file content missing: %q", got)
	}

	// No items: only the host prefix is returned, note separated by a blank line.
	empty := builder.Preamble(context.Background(), "conv", nil, nil)
	if empty != "INSTRUCTIONS\nPLANE\n\n" {
		t.Fatalf("empty preamble = %q", empty)
	}
}

func TestPreambleSkipsEmptyExecutionNote(t *testing.T) {
	builder := New(Options{
		Instructions:   fakeInstructions{block: "I"},
		ExecutionPlane: fakeExecution{note: ""},
	})
	if got := builder.Preamble(context.Background(), "c", nil, nil); got != "I" {
		t.Fatalf("preamble = %q", got)
	}
}

func TestPreambleNilBuilder(t *testing.T) {
	if got := (*Builder)(nil).Preamble(context.Background(), "c", nil, nil); got != "" {
		t.Fatalf("nil preamble = %q", got)
	}
}

func TestReferencePartsDelegates(t *testing.T) {
	loader := func(context.Context, string, string) (attachment.Image, error) {
		return attachment.Image{Data: []byte{1, 2}, MIMEType: "image/png", Size: 4}, nil
	}
	builder := New(Options{References: loader})
	parts, failures := builder.ReferenceParts(context.Background(), "c", []attachment.Attachment{
		{Kind: attachment.KindReference, Ref: "m#1", Title: "pic"},
	}, attachment.NewImageBudget(1, 10))
	if len(parts) != 2 || len(failures) != 0 {
		t.Fatalf("parts = %d, failures = %#v", len(parts), failures)
	}
	if img, ok := parts[1].(types.ImageDataPart); !ok || len(img.Data) != 2 {
		t.Fatalf("image = %#v", parts[1])
	}

	// No loader: references are reported but never injected.
	nilLoader := New(Options{})
	parts, failures = nilLoader.ReferenceParts(context.Background(), "c", []attachment.Attachment{
		{Kind: attachment.KindReference, Ref: "m#1"},
	}, attachment.NewImageBudget(1, 10))
	if len(parts) != 0 || failures["m#1"] == "" {
		t.Fatalf("nil loader = %d parts, %#v", len(parts), failures)
	}
}

func TestExpandSkillCommandDelegates(t *testing.T) {
	skills := &fakeSkills{found: true, expansion: preamble.SkillExpansion{Text: "BODY"}}
	builder := New(Options{Skills: skills, MaxSkillBytes: 99})
	got := builder.ExpandSkillCommand(context.Background(), []types.MessagePart{
		types.TextPart{Text: "/skill:alpha run"},
	})
	if got.Skill != "alpha" || len(got.Extra) != 1 || got.Extra[0].(types.TextPart).Text != "BODY" {
		t.Fatalf("expansion = %#v", got)
	}
	if skills.args != "run" || skills.maxBytes != 99 {
		t.Fatalf("provider call = (%q,%d)", skills.args, skills.maxBytes)
	}
}

func TestValidate(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	loader := func(context.Context, string, string) (attachment.Image, error) {
		return attachment.Image{Data: []byte{1}, MIMEType: "image/png", Size: 1}, nil
	}
	builder := New(Options{
		Paths: attachment.PathPolicy{
			Roots: func(context.Context, string) []string { return []string{root} },
		},
		References: loader,
	})

	item, err := builder.Validate(context.Background(), "u", "c", attachment.Attachment{
		Kind: attachment.KindFile, Ref: "a.txt", Content: "dropped",
	})
	if err != nil || item.Content != "" {
		t.Fatalf("valid file = %#v, %v", item, err)
	}
	if _, err := builder.Validate(context.Background(), "u", "c", attachment.Attachment{
		Kind: attachment.KindFile, Ref: "missing.txt",
	}); !errors.Is(err, attachment.ErrInvalid) {
		t.Fatalf("missing file err = %v", err)
	}

	// Authorize errors win before normalization.
	denied := errors.New("denied")
	blocked := New(Options{Paths: attachment.PathPolicy{
		Authorize: func(context.Context, string, string) error { return denied },
	}})
	if _, err := blocked.Validate(context.Background(), "u", "c", attachment.Attachment{
		Kind: attachment.KindResearch, Ref: "r",
	}); !errors.Is(err, denied) {
		t.Fatalf("authorize err = %v", err)
	}

	var nilBuilder *Builder
	if _, err := nilBuilder.Validate(context.Background(), "u", "c", attachment.Attachment{
		Kind: attachment.KindResearch, Ref: "r",
	}); !errors.Is(err, attachment.ErrInvalid) {
		t.Fatalf("nil builder err = %v", err)
	}
}
