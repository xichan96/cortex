package attachment

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/xichan96/cortex/agent/types"
)

func fakeLoader(images map[string]Image) ReferenceLoader {
	return func(_ context.Context, _ string, ref string) (Image, error) {
		img, ok := images[ref]
		if !ok {
			return Image{}, ErrReferenceInvalid
		}
		return img, nil
	}
}

func TestReferencePlannerInjectsImagesInConnectionOrder(t *testing.T) {
	loader := fakeLoader(map[string]Image{
		"m#1": {Data: []byte{1, 2}, MIMEType: "image/png", Size: 10},
		"m#2": {Data: []byte{3, 4}, MIMEType: "image/jpeg", Size: 20},
	})
	planner := &ReferencePlanner{Loader: loader}
	items := []Attachment{
		{Kind: KindReference, Ref: "m#1", Title: "first"},
		{Kind: KindReference, Ref: "m#2", Title: "second"},
	}
	parts, failures := planner.Parts(context.Background(), "conv", items, NewImageBudget(4, 100))
	if len(failures) != 0 {
		t.Fatalf("failures = %#v", failures)
	}
	if len(parts) != 4 {
		t.Fatalf("parts = %d, want 4", len(parts))
	}
	label, ok := parts[0].(types.TextPart)
	if !ok || !strings.Contains(label.Text, "first") {
		t.Fatalf("first label = %#v", parts[0])
	}
	if _, ok := parts[1].(types.ImageDataPart); !ok {
		t.Fatalf("first image = %#v", parts[1])
	}
	label, ok = parts[2].(types.TextPart)
	if !ok || !strings.Contains(label.Text, "second") {
		t.Fatalf("second label = %#v", parts[2])
	}
	img, ok := parts[3].(types.ImageDataPart)
	if !ok || img.MIMEType != "image/jpeg" {
		t.Fatalf("second image = %#v", parts[3])
	}
}

func TestReferencePlannerPrefersNewestAndReportsBudget(t *testing.T) {
	loader := fakeLoader(map[string]Image{
		"old#1": {Data: []byte{1}, MIMEType: "image/png", Size: 60},
		"new#1": {Data: []byte{2}, MIMEType: "image/png", Size: 60},
	})
	planner := &ReferencePlanner{Loader: loader}
	items := []Attachment{
		{Kind: KindReference, Ref: "old#1", Title: "old"},
		{Kind: KindReference, Ref: "new#1", Title: "new"},
	}
	// Only one image fits: the newest one is picked, the older is reported.
	parts, failures := planner.Parts(context.Background(), "conv", items, NewImageBudget(1, 100))
	if len(parts) != 2 {
		t.Fatalf("parts = %d, want label + image", len(parts))
	}
	label := parts[0].(types.TextPart)
	if !strings.Contains(label.Text, "new") {
		t.Fatalf("newest should win, got %q", label.Text)
	}
	if failures["old#1"] != "exceeds this turn's image budget" {
		t.Fatalf("failures = %#v", failures)
	}
	if _, ok := failures["new#1"]; ok {
		t.Fatalf("newest should not fail: %#v", failures)
	}
}

func TestReferencePlannerFailureReasons(t *testing.T) {
	loader := func(_ context.Context, _ string, ref string) (Image, error) {
		switch ref {
		case "big#1":
			return Image{}, ErrReferenceTooLarge
		case "bad#1":
			return Image{}, fmt.Errorf("%w: missing part", ErrReferenceInvalid)
		default:
			return Image{Data: []byte{9}, MIMEType: "image/png", Size: 5}, nil
		}
	}
	planner := &ReferencePlanner{Loader: loader}
	items := []Attachment{
		{Kind: KindFile, Ref: "ignored"},
		{Kind: KindReference, Ref: "big#1"},
		{Kind: KindReference, Ref: "bad#1"},
		{Kind: KindReference, Ref: "ok#1"},
	}
	parts, failures := planner.Parts(context.Background(), "conv", items, NewImageBudget(4, 100))
	if len(parts) != 2 {
		t.Fatalf("parts = %d, want only the valid image", len(parts))
	}
	if failures["big#1"] != "the image exceeds the per-image size limit" {
		t.Fatalf("too-large reason = %q", failures["big#1"])
	}
	if failures["bad#1"] != "the reference is no longer valid" {
		t.Fatalf("invalid reason = %q", failures["bad#1"])
	}
	if _, ok := failures["ok#1"]; ok {
		t.Fatalf("valid image should not fail: %#v", failures)
	}
}

func TestReferencePlannerZeroBudgetAndNilLoader(t *testing.T) {
	items := []Attachment{
		{Kind: KindReference, Ref: "m#1"},
		{Kind: KindReference, Ref: "m#2"},
	}
	planner := &ReferencePlanner{Loader: fakeLoader(map[string]Image{
		"m#1": {Data: []byte{1}, Size: 1},
		"m#2": {Data: []byte{2}, Size: 1},
	})}
	parts, failures := planner.Parts(context.Background(), "conv", items, NewImageBudget(0, 0))
	if len(parts) != 0 {
		t.Fatalf("zero budget parts = %d", len(parts))
	}
	for _, item := range items {
		if failures[item.Ref] != "exceeds this turn's image budget" {
			t.Fatalf("failure[%s] = %q", item.Ref, failures[item.Ref])
		}
	}

	noLoader := &ReferencePlanner{}
	parts, failures = noLoader.Parts(context.Background(), "conv", items, NewImageBudget(4, 100))
	if len(parts) != 0 {
		t.Fatalf("nil loader parts = %d", len(parts))
	}
	for _, item := range items {
		if failures[item.Ref] != "the reference cannot be read" {
			t.Fatalf("nil loader failure[%s] = %q", item.Ref, failures[item.Ref])
		}
	}
}

func TestReferencePlannerLocalizedOutput(t *testing.T) {
	planner := &ReferencePlanner{
		Loader: fakeLoader(map[string]Image{"m#1": {Data: []byte{1}, MIMEType: "image/png", Size: 1}}),
		Reasons: ReferenceReasons{
			OverBudget: "no room",
		},
		Label: func(title string) string { return "LABEL:" + title },
	}
	parts, _ := planner.Parts(context.Background(), "conv",
		[]Attachment{{Kind: KindReference, Ref: "m#1", Title: "pic"}}, NewImageBudget(1, 10))
	if label, ok := parts[0].(types.TextPart); !ok || label.Text != "LABEL:pic" {
		t.Fatalf("custom label = %#v", parts[0])
	}

	_, failures := planner.Parts(context.Background(), "conv",
		[]Attachment{{Kind: KindReference, Ref: "m#1"}}, NewImageBudget(0, 10))
	if failures["m#1"] != "no room" {
		t.Fatalf("custom reason = %q", failures["m#1"])
	}
}
