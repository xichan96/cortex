package manager

import (
	"errors"
	"strings"
	"testing"

	"github.com/xichan96/cortex/agent/types"
)

func TestEnvelopeFromResultError(t *testing.T) {
	env := EnvelopeFromResult("general", nil, errors.New("boom"))
	if env.Status != StatusError {
		t.Fatalf("status = %q, want %q", env.Status, StatusError)
	}
	if !strings.Contains(env.Error, "boom") {
		t.Fatalf("error = %q", env.Error)
	}
	if env.TimestampMS == 0 {
		t.Fatal("timestamp must be set")
	}
}

func TestEnvelopeFromResultNil(t *testing.T) {
	env := EnvelopeFromResult("general", nil, nil)
	if env.Status != StatusCompleted {
		t.Fatalf("status = %q, want completed", env.Status)
	}
}

func TestEnvelopeFromResultDefaults(t *testing.T) {
	if env := EnvelopeFromResult("general", &Result{}, nil); env.Status != StatusCompleted {
		t.Fatalf("empty result status = %q, want completed", env.Status)
	}
	errorResult := &Result{Error: "provider failed"}
	if env := EnvelopeFromResult("general", errorResult, nil); env.Status != StatusError {
		t.Fatalf("result with error status = %q, want error", env.Status)
	}
}

func TestEnvelopeFromResultCopiesFields(t *testing.T) {
	files := []string{"a.go"}
	res := &Result{
		Output:       "done",
		Status:       StatusTimeout,
		DurationMS:   1234,
		Iterations:   7,
		FilesChanged: files,
		Usage:        types.Usage{TotalTokens: 42},
	}
	env := EnvelopeFromResult("general", res, nil)
	if env.Status != StatusTimeout || env.Output != "done" ||
		env.DurationMS != 1234 || env.Iterations != 7 || env.Usage.TotalTokens != 42 {
		t.Fatalf("envelope = %+v", env)
	}
	// FilesChanged 必须是副本。
	files[0] = "mutated.go"
	if env.FilesChanged[0] != "a.go" {
		t.Fatalf("FilesChanged aliased caller slice: %v", env.FilesChanged)
	}
}

func TestAgentPath(t *testing.T) {
	if got := AgentPath("general"); got != "/root/general" {
		t.Fatalf("AgentPath = %q", got)
	}
	if RootAgent() != "/root" {
		t.Fatalf("RootAgent = %q", RootAgent())
	}
}
