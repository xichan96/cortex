package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTrace(t *testing.T, line string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "trace-test.jsonl"), []byte(line+"\n"), 0o600); err != nil {
		t.Fatalf("write trace: %v", err)
	}
	return dir
}

func TestRunRequiresDir(t *testing.T) {
	if err := run(nil, ioDiscard{}); err == nil || !strings.Contains(err.Error(), "--dir") {
		t.Fatalf("run() error = %v, want --dir required", err)
	}
}

func TestRunRejectsUnknownFormat(t *testing.T) {
	dir := writeTrace(t, `{"schema_version":1,"seq":1,"session_id":"s","trace_id":"t","turn_id":1,"type":"turn_start","payload":{}}`)
	if err := run([]string{"--dir", dir, "--format", "yaml"}, ioDiscard{}); err == nil || !strings.Contains(err.Error(), "unsupported") {
		t.Fatalf("run() error = %v, want unsupported format", err)
	}
}

func TestRunWritesJSONL(t *testing.T) {
	line := `{"schema_version":1,"seq":1,"session_id":"s","trace_id":"t","turn_id":1,"type":"turn_start","payload":{}}`
	dir := writeTrace(t, line)
	var out bytes.Buffer
	if err := run([]string{"--dir", dir, "--jsonl"}, &out); err != nil {
		t.Fatalf("run: %v", err)
	}
	if !strings.Contains(out.String(), `"type":"turn_start"`) {
		t.Fatalf("jsonl output = %q, want the raw event", out.String())
	}
}

func TestRunRendersTextAndJSON(t *testing.T) {
	line := `{"schema_version":1,"seq":1,"session_id":"s","trace_id":"t","turn_id":1,"type":"turn_start","payload":{}}`
	dir := writeTrace(t, line)

	var text bytes.Buffer
	if err := run([]string{"--dir", dir}, &text); err != nil {
		t.Fatalf("text run: %v", err)
	}
	if text.Len() == 0 {
		t.Fatal("text output is empty")
	}

	var asJSON bytes.Buffer
	if err := run([]string{"--dir", dir, "--format", "json"}, &asJSON); err != nil {
		t.Fatalf("json run: %v", err)
	}
	if !strings.Contains(asJSON.String(), `"trace_id": "t"`) {
		t.Fatalf("json output = %q, want reduced trace", asJSON.String())
	}
}

func TestRunMissingTrace(t *testing.T) {
	if err := run([]string{"--dir", t.TempDir()}, ioDiscard{}); err == nil || !strings.Contains(err.Error(), "no trace events") {
		t.Fatalf("run() error = %v, want no trace events", err)
	}
}

type ioDiscard struct{}

func (ioDiscard) Write(p []byte) (int, error) { return len(p), nil }
