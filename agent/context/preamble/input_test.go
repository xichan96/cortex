package preamble

import (
	"testing"

	"github.com/xichan96/cortex/agent/types"
)

func TestBuildRoundInputOrdersPreambleFirst(t *testing.T) {
	input := BuildRoundInput(
		[]types.MessagePart{types.TextPart{Text: "user"}},
		[]types.MessagePart{
			types.TextPart{Text: "label"},
			types.ImageDataPart{Data: []byte{1, 2, 3}, MIMEType: "image/png"},
		},
		"PREAMBLE\n",
		"",
	)
	if len(input.Parts) != 4 {
		t.Fatalf("parts = %d, want 4", len(input.Parts))
	}
	if text, ok := input.Parts[0].(types.TextPart); !ok || text.Text != "PREAMBLE\n" {
		t.Fatalf("first part = %#v, want preamble", input.Parts[0])
	}
	if text, ok := input.Parts[1].(types.TextPart); !ok || text.Text != "user" {
		t.Fatalf("second part = %#v, want user text", input.Parts[1])
	}
	if text, ok := input.Parts[2].(types.TextPart); !ok || text.Text != "label" {
		t.Fatalf("third part = %#v", input.Parts[2])
	}
	if _, ok := input.Parts[3].(types.ImageDataPart); !ok {
		t.Fatalf("last part = %#v, want image", input.Parts[3])
	}
}

func TestBuildRoundInputFallsBackToText(t *testing.T) {
	input := BuildRoundInput(nil, nil, "", "plain")
	if len(input.Parts) != 0 {
		t.Fatalf("parts = %#v", input.Parts)
	}
	if input.Text != "plain" {
		t.Fatalf("text = %q", input.Text)
	}

	// A preamble alone keeps the parts path, so Text stays empty.
	withPreamble := BuildRoundInput(nil, nil, "P", "plain")
	if len(withPreamble.Parts) != 1 || withPreamble.Text != "" {
		t.Fatalf("preamble-only input = %#v", withPreamble)
	}
}

func TestBuildRoundInputDoesNotMutateInputSlices(t *testing.T) {
	parts := []types.MessagePart{types.TextPart{Text: "user"}}
	extra := []types.MessagePart{types.TextPart{Text: "extra"}}
	_ = BuildRoundInput(parts, extra, "P", "")
	if len(parts) != 1 || parts[0].(types.TextPart).Text != "user" {
		t.Fatalf("parts mutated: %#v", parts)
	}
	if len(extra) != 1 || extra[0].(types.TextPart).Text != "extra" {
		t.Fatalf("extra mutated: %#v", extra)
	}
}
