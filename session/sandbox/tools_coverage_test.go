package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/types"
)

func TestSandboxWrapperFallbackMetadata(t *testing.T) {
	sb := newSandboxToolHost(t, HostOptions{Root: t.TempDir()})
	wrappers := []types.Tool{
		NewSandboxedBashTool(nil, sb),
		NewSandboxedReadFileTool(nil, sb),
		NewSandboxedWriteFileTool(nil, sb),
	}
	for _, tool := range wrappers {
		meta := tool.Metadata()
		if meta.SourceNodeName != "sandbox" || meta.ToolType != "builtin" || meta.Priority != 10 {
			t.Errorf("%s metadata = %+v, want sandbox builtin fallback", tool.Name(), meta)
		}
		if meta.IsFromToolkit {
			t.Errorf("%s IsFromToolkit = true, want false", tool.Name())
		}
	}
}

func TestSandboxShellCommand(t *testing.T) {
	command, args := sandboxShellCommand("echo hi")
	if !strings.HasSuffix(command, "sh") {
		t.Fatalf("shell = %q, want a POSIX shell", command)
	}
	if len(args) == 0 || args[len(args)-1] != "echo hi" {
		t.Fatalf("args = %v, want the command string last", args)
	}
}

func TestStringSliceArg(t *testing.T) {
	got, err := stringSliceArg([]string{"a", "b"})
	if err != nil || len(got) != 2 || got[1] != "b" {
		t.Fatalf("[]string: got %v, %v", got, err)
	}
	got, err = stringSliceArg([]interface{}{"a", "b"})
	if err != nil || len(got) != 2 || got[0] != "a" {
		t.Fatalf("[]interface{}: got %v, %v", got, err)
	}
	if _, err := stringSliceArg([]interface{}{"a", 1}); err == nil {
		t.Fatal("non-string element must fail")
	}
	if _, err := stringSliceArg("not-a-slice"); err == nil {
		t.Fatal("non-slice input must fail")
	}
}

func TestStringMapArg(t *testing.T) {
	got, err := stringMapArg(map[string]string{"A": "1"})
	if err != nil || got["A"] != "1" {
		t.Fatalf("map[string]string: got %v, %v", got, err)
	}
	got, err = stringMapArg(map[string]interface{}{"A": "1", "B": "2"})
	if err != nil || got["A"] != "1" || got["B"] != "2" {
		t.Fatalf("map[string]interface{}: got %v, %v", got, err)
	}
	if _, err := stringMapArg(map[string]interface{}{"A": 1}); err == nil {
		t.Fatal("non-string value must fail")
	}
	if _, err := stringMapArg([]string{"A"}); err == nil {
		t.Fatal("non-map input must fail")
	}
}

func TestDurationSecondsArg(t *testing.T) {
	tests := []struct {
		name    string
		input   interface{}
		want    time.Duration
		wantErr bool
	}{
		{name: "nil", input: nil},
		{name: "float seconds", input: float64(1.5), want: 1500 * time.Millisecond},
		{name: "int seconds", input: 2, want: 2 * time.Second},
		{name: "zero", input: float64(0)},
		{name: "negative", input: float64(-1), wantErr: true},
		{name: "string", input: "1s", wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := durationSecondsArg(tc.input)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("durationSecondsArg(%v) = %v, want error", tc.input, got)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("durationSecondsArg(%v) = %v, %v; want %v", tc.input, got, err, tc.want)
			}
		})
	}
}

func TestNumericAndIntArg(t *testing.T) {
	tests := []struct {
		name  string
		input interface{}
		want  float64
		ok    bool
	}{
		{"float64", float64(1.5), 1.5, true},
		{"float32", float32(2.5), 2.5, true},
		{"int", 3, 3, true},
		{"int32", int32(4), 4, true},
		{"int64", int64(5), 5, true},
		{"json.Number", json.Number("6.5"), 6.5, true},
		{"bad json.Number", json.Number("nope"), 0, false},
		{"string", "7", 0, false},
		{"nil", nil, 0, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := numericArg(tc.input)
			if ok != tc.ok || got != tc.want {
				t.Fatalf("numericArg(%v) = %v, %v; want %v, %v", tc.input, got, ok, tc.want, tc.ok)
			}
			n, nok := intArg(tc.input)
			if nok != tc.ok {
				t.Fatalf("intArg(%v) ok = %v, want %v", tc.input, nok, tc.ok)
			}
			if nok && n != int(tc.want) {
				t.Fatalf("intArg(%v) = %d, want %d", tc.input, n, int(tc.want))
			}
		})
	}
}

func TestSandboxToolBashRejectsInvalidInput(t *testing.T) {
	sb := newSandboxToolHost(t, HostOptions{Root: t.TempDir()})
	tool := NewSandboxedBashTool(nil, sb)

	tests := []struct {
		name  string
		input map[string]interface{}
		want  string
	}{
		{"missing command", map[string]interface{}{}, "command"},
		{"empty command", map[string]interface{}{"command": "   "}, "command"},
		{"non-string command", map[string]interface{}{"command": 1}, "command"},
		{"background", map[string]interface{}{"command": "echo", "background": true}, "background"},
		{"bad args type", map[string]interface{}{"command": "echo", "args": "nope"}, "args"},
		{"bad args element", map[string]interface{}{"command": "echo", "args": []interface{}{1}}, "args[0]"},
		{"bad env type", map[string]interface{}{"command": "echo", "env": []string{"A=1"}}, "env"},
		{"bad env value", map[string]interface{}{"command": "echo", "env": map[string]interface{}{"A": 1}}, "env"},
		{"bad timeout", map[string]interface{}{"command": "echo", "timeout": "soon"}, "timeout"},
		{"negative timeout", map[string]interface{}{"command": "echo", "timeout": float64(-1)}, "negative"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := tool.Execute(context.Background(), tc.input)
			if err == nil {
				t.Fatalf("Execute(%v) succeeded, want error", tc.input)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want it to mention %q", err, tc.want)
			}
		})
	}
}

func TestSandboxToolBashDirEnvAndStdin(t *testing.T) {
	requireSandboxShell(t)
	root := t.TempDir()
	sb := newSandboxToolHost(t, HostOptions{Root: root})
	tool := NewSandboxedBashTool(nil, sb)

	res, err := tool.Execute(context.Background(), map[string]interface{}{
		"command": "cat",
		"stdin":   "piped input",
	})
	if err != nil {
		t.Fatalf("stdin Execute: %v", err)
	}
	if got := sandboxOutput(t, res)["stdout"]; got != "piped input" {
		t.Fatalf("stdout = %q, want piped stdin", got)
	}

	res, err = tool.Execute(context.Background(), map[string]interface{}{
		"command": "printenv",
		"args":    []interface{}{"CORTEX_SANDBOX_TEST"},
		"env":     map[string]interface{}{"CORTEX_SANDBOX_TEST": "set-by-test"},
	})
	if err != nil {
		t.Fatalf("env Execute: %v", err)
	}
	if got := sandboxOutput(t, res)["stdout"]; got != "set-by-test\n" {
		t.Fatalf("stdout = %q, want env value", got)
	}

	if err := os.MkdirAll(filepath.Join(root, "work"), 0o750); err != nil {
		t.Fatal(err)
	}
	res, err = tool.Execute(context.Background(), map[string]interface{}{
		"command": "pwd",
		"dir":     "work",
	})
	if err != nil {
		t.Fatalf("dir Execute: %v", err)
	}
	got := strings.TrimSpace(sandboxOutput(t, res)["stdout"].(string))
	want, err := filepath.EvalSymlinks(filepath.Join(root, "work"))
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("pwd = %q, want %q", got, want)
	}
}

func TestSandboxToolReadErrorsAndDirectoryListing(t *testing.T) {
	root := t.TempDir()
	sb := newSandboxToolHost(t, HostOptions{Root: root})
	if err := os.MkdirAll(filepath.Join(root, "dir", "sub"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "dir", "a.txt"), []byte("a"), 0o600); err != nil {
		t.Fatal(err)
	}
	tool := NewSandboxedReadFileTool(nil, sb)

	res, err := tool.Execute(context.Background(), map[string]interface{}{"file_path": "dir"})
	if err != nil {
		t.Fatalf("directory read: %v", err)
	}
	listing, ok := res.(string)
	if !ok {
		t.Fatalf("listing type = %T", res)
	}
	if !strings.Contains(listing, "Directory listing for dir:") {
		t.Fatalf("listing = %q, want header", listing)
	}
	if !strings.Contains(listing, "a.txt") || !strings.Contains(listing, "sub/") {
		t.Fatalf("listing = %q, want files and dirs with trailing slash", listing)
	}

	_, err = tool.Execute(context.Background(), map[string]interface{}{"file_path": "missing.txt"})
	if err == nil || !strings.Contains(err.Error(), "sandboxed Read") {
		t.Fatalf("missing file error = %v, want sandboxed Read context", err)
	}
	if errors.Is(err, ErrPathEscape) {
		t.Fatalf("missing file error = %v, must not be a path escape", err)
	}

	if _, err := tool.Execute(context.Background(), map[string]interface{}{}); err == nil {
		t.Fatal("missing file_path must fail")
	}
}

func TestSandboxToolWriteExistingAndInvalid(t *testing.T) {
	root := t.TempDir()
	sb := newSandboxToolHost(t, HostOptions{Root: root})
	tool := NewSandboxedWriteFileTool(nil, sb)

	res, err := tool.Execute(context.Background(), map[string]interface{}{
		"file_path": "existing.txt",
		"content":   "one",
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if !strings.Contains(res.(string), "created successfully") {
		t.Fatalf("create result = %q", res)
	}

	res, err = tool.Execute(context.Background(), map[string]interface{}{
		"file_path": "existing.txt",
		"content":   "two",
	})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if !strings.Contains(res.(string), "updated successfully") {
		t.Fatalf("update result = %q", res)
	}
	data, err := os.ReadFile(filepath.Join(root, "existing.txt")) //nolint:gosec // path is built from t.TempDir.
	if err != nil || string(data) != "two" {
		t.Fatalf("file = %q, %v; want two", data, err)
	}

	if _, err := tool.Execute(context.Background(), map[string]interface{}{"content": "x"}); err == nil {
		t.Fatal("missing file_path must fail")
	}
	if _, err := tool.Execute(context.Background(), map[string]interface{}{"file_path": "x", "content": 1}); err == nil {
		t.Fatal("non-string content must fail")
	}
	// "path" is accepted as an alias of file_path.
	if _, err := tool.Execute(context.Background(), map[string]interface{}{"path": "alias.txt", "content": "x"}); err != nil {
		t.Fatalf("path alias write: %v", err)
	}
}

func TestReadFileResultEdges(t *testing.T) {
	tests := []struct {
		name    string
		content string
		input   map[string]interface{}
		want    string
	}{
		{name: "empty", content: "", input: nil, want: ""},
		{name: "trailing newline dropped", content: "a\nb\n", input: nil, want: "1\ta\n2\tb"},
		{name: "offset beyond end", content: "a\nb", input: map[string]interface{}{"offset": 10}, want: ""},
		{name: "offset below one", content: "a\nb", input: map[string]interface{}{"offset": -1}, want: "1\ta\n2\tb"},
		{name: "non-numeric limit uses default", content: "a", input: map[string]interface{}{"limit": "x"}, want: "1\ta"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := readFileResult("p", tc.content, tc.input); got != tc.want {
				t.Fatalf("readFileResult = %q, want %q", got, tc.want)
			}
		})
	}
}
