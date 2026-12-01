package fs

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// --- FileTool -------------------------------------------------------------

func TestFileToolNameDescriptionSchemaMetadata(t *testing.T) {
	tool := NewFileTool(t.TempDir())
	if tool.Name() != "file" {
		t.Errorf("Name = %q, want file", tool.Name())
	}
	if strings.TrimSpace(tool.Description()) == "" {
		t.Error("Description is empty")
	}
	schema := tool.Schema()
	if schema["type"] != "object" {
		t.Errorf("schema type = %v, want object", schema["type"])
	}
	props := schema["properties"].(map[string]interface{})
	for _, key := range []string{"operation", "path", "content", "target_path"} {
		if _, ok := props[key]; !ok {
			t.Errorf("schema missing %q", key)
		}
	}
	req := schema["required"].([]string)
	if len(req) != 2 || req[0] != "operation" || req[1] != "path" {
		t.Errorf("required = %v, want [operation path]", req)
	}
	m := tool.Metadata()
	if m.SourceNodeName != "file" || m.ToolType != "fs" || m.IsFromToolkit {
		t.Errorf("metadata = %+v", m)
	}
}

func TestFileToolCRUD(t *testing.T) {
	ws := t.TempDir()
	tool := NewFileTool(ws)
	ctx := context.Background()

	if _, err := tool.Execute(ctx, map[string]interface{}{
		"operation": "Write", "path": "a.txt", "content": "hello",
	}); err != nil {
		t.Fatalf("Write: %v", err)
	}

	read, err := tool.Execute(ctx, map[string]interface{}{"operation": "Read", "path": "a.txt"})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	rm := read.(map[string]interface{})
	if rm["content"] != "hello" || rm["size"] != 5 {
		t.Errorf("Read = %+v", rm)
	}

	if _, err := tool.Execute(ctx, map[string]interface{}{
		"operation": "append_file", "path": "a.txt", "content": " world",
	}); err != nil {
		t.Fatalf("append_file: %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(ws, "a.txt")); string(got) != "hello world" { //nolint:gosec // controlled test fixture path/permissions
		t.Errorf("appended content = %q", got)
	}

	if _, err := tool.Execute(ctx, map[string]interface{}{"operation": "create_dir", "path": "sub"}); err != nil {
		t.Fatalf("create_dir: %v", err)
	}
	if info, err := os.Stat(filepath.Join(ws, "sub")); err != nil || !info.IsDir() {
		t.Fatalf("sub not created: %v", err)
	}

	list, err := tool.Execute(ctx, map[string]interface{}{"operation": "list_dir", "path": "."})
	if err != nil {
		t.Fatalf("list_dir: %v", err)
	}
	lm := list.(map[string]interface{})
	if lm["count"] != 2 {
		t.Errorf("list count = %v, want 2", lm["count"])
	}
	if entries, ok := lm["entries"].([]string); !ok || len(entries) != 2 {
		t.Errorf("entries = %v", lm["entries"])
	}

	exists, err := tool.Execute(ctx, map[string]interface{}{"operation": "exists", "path": "missing.txt"})
	if err != nil {
		t.Fatalf("exists: %v", err)
	}
	if exists.(map[string]interface{})["exists"] != false {
		t.Errorf("exists = %+v", exists)
	}

	if _, err := tool.Execute(ctx, map[string]interface{}{"operation": "copy", "path": "a.txt", "target_path": "b.txt"}); err != nil {
		t.Fatalf("copy: %v", err)
	}
	if _, err := tool.Execute(ctx, map[string]interface{}{"operation": "move", "path": "b.txt", "target_path": "c.txt"}); err != nil {
		t.Fatalf("move: %v", err)
	}
	if _, err := os.Stat(filepath.Join(ws, "c.txt")); err != nil {
		t.Fatalf("moved file missing: %v", err)
	}

	isFile, err := tool.Execute(ctx, map[string]interface{}{"operation": "is_file", "path": "c.txt"})
	if err != nil {
		t.Fatalf("is_file: %v", err)
	}
	if isFile.(map[string]interface{})["is_file"] != true {
		t.Errorf("is_file = %+v", isFile)
	}
	isDir, err := tool.Execute(ctx, map[string]interface{}{"operation": "is_dir", "path": "sub"})
	if err != nil {
		t.Fatalf("is_dir: %v", err)
	}
	if isDir.(map[string]interface{})["is_dir"] != true {
		t.Errorf("is_dir = %+v", isDir)
	}

	if _, err := tool.Execute(ctx, map[string]interface{}{"operation": "delete_file", "path": "c.txt"}); err != nil {
		t.Fatalf("delete_file: %v", err)
	}
	if _, err := tool.Execute(ctx, map[string]interface{}{"operation": "delete_dir", "path": "sub"}); err != nil {
		t.Fatalf("delete_dir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(ws, "sub")); !os.IsNotExist(err) {
		t.Errorf("sub still exists, err = %v", err)
	}
}

func TestFileToolErrors(t *testing.T) {
	ws := t.TempDir()
	tool := NewFileTool(ws)
	ctx := context.Background()
	outside := filepath.Join(t.TempDir(), "escape.txt")

	cases := []struct {
		name  string
		ctx   context.Context
		input map[string]interface{}
	}{
		{"operation not string", ctx, map[string]interface{}{"operation": 1, "path": "a"}},
		{"path missing", ctx, map[string]interface{}{"operation": "Read"}},
		{"path not string", ctx, map[string]interface{}{"operation": "Read", "path": 5}},
		{"unsupported operation", ctx, map[string]interface{}{"operation": "chmod", "path": "a"}},
		{"read missing file", ctx, map[string]interface{}{"operation": "Read", "path": "absent.txt"}},
		{"read directory", ctx, map[string]interface{}{"operation": "Read", "path": "."}},
		{"write missing content", ctx, map[string]interface{}{"operation": "Write", "path": "a.txt"}},
		{"append missing content", ctx, map[string]interface{}{"operation": "append_file", "path": "a.txt"}},
		{"copy missing target", ctx, map[string]interface{}{"operation": "copy", "path": "a.txt"}},
		{"move missing target", ctx, map[string]interface{}{"operation": "move", "path": "a.txt"}},
		{"copy target outside", ctx, map[string]interface{}{"operation": "copy", "path": "a.txt", "target_path": outside}},
		{"move target outside", ctx, map[string]interface{}{"operation": "move", "path": "a.txt", "target_path": outside}},
		{"path outside workspace", ctx, map[string]interface{}{"operation": "Read", "path": outside}},
		{"copy missing source", ctx, map[string]interface{}{"operation": "copy", "path": "absent.txt", "target_path": "b.txt"}},
		{"is_file missing", ctx, map[string]interface{}{"operation": "is_file", "path": "absent.txt"}},
		{"is_dir missing", ctx, map[string]interface{}{"operation": "is_dir", "path": "absent.txt"}},
		{"list missing dir", ctx, map[string]interface{}{"operation": "list_dir", "path": "absent"}},
		{"canceled context", canceledCtx(), map[string]interface{}{"operation": "Read", "path": "a"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := tool.Execute(tc.ctx, tc.input); err == nil {
				t.Fatalf("Execute(%v) succeeded, want error", tc.input)
			}
		})
	}
}

func canceledCtx() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

// --- common.go ------------------------------------------------------------

func TestContextWithApprovedPrefix(t *testing.T) {
	if got := ContextWithApprovedPrefix(nil, "/x"); got == nil {
		t.Fatal("nil context must be replaced")
	}
	base := context.Background()
	if got := ContextWithApprovedPrefix(base, ""); got != base {
		t.Error("empty dir must return the original context")
	}
	if got := ContextWithApprovedPrefix(base, "."); got != base {
		t.Error("dot dir must return the original context")
	}

	ctx := ContextWithApprovedPrefix(base, "/one")
	ctx = ContextWithApprovedPrefix(ctx, "/two/three")
	list, ok := ctx.Value(prefixApproveCtxKey{}).([]string)
	if !ok || len(list) != 2 {
		t.Fatalf("prefix list = %v, want 2 entries", list)
	}
	if list[0] != "/one" || list[1] != "/two/three" {
		t.Errorf("prefix list = %v", list)
	}
}

func TestIsUnderApprovedPrefix(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o750); err != nil {
		t.Fatal(err)
	}
	ctx := ContextWithApprovedPrefix(context.Background(), root)

	cases := []struct {
		name string
		path string
		want bool
	}{
		{"exact prefix", root, true},
		{"child", filepath.Join(root, "sub", "a.txt"), true},
		{"sibling with shared name prefix", root + "-evil/file.txt", false},
		{"parent", filepath.Dir(root), false},
		{"unrelated", filepath.Join(t.TempDir(), "x"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isUnderApprovedPrefix(ctx, tc.path); got != tc.want {
				t.Errorf("isUnderApprovedPrefix(%q) = %v, want %v", tc.path, got, tc.want)
			}
		})
	}

	if isUnderApprovedPrefix(context.Background(), root) {
		t.Error("no approved prefixes must not match")
	}
	empty := context.WithValue(context.Background(), prefixApproveCtxKey{}, []string{""})
	if isUnderApprovedPrefix(empty, root) {
		t.Error("empty prefix entries must be skipped")
	}
}

func TestContextWithApprovedPathMerges(t *testing.T) {
	base := context.Background()
	if got := ContextWithApprovedPath(nil, "/a"); got == nil {
		t.Fatal("nil context must be replaced")
	}
	ctx := ContextWithApprovedPath(base, "/a")
	ctx = ContextWithApprovedPath(ctx, "/b")
	m, ok := ctx.Value(pathApproveCtxKey{}).(map[string]struct{})
	if !ok || len(m) != 2 {
		t.Fatalf("approved set = %v, want 2 entries", m)
	}
	if !isPathApproved(ctx, "/a") || !isPathApproved(ctx, "/b") {
		t.Error("both approved paths must match")
	}
	if isPathApproved(ctx, "/c") {
		t.Error("unapproved path matched")
	}
	if isPathApproved(nil, "/a") {
		t.Error("nil context must not approve anything")
	}
	if isPathApproved(base, "/a") {
		t.Error("context without approval must not approve")
	}
	// Cleaning applies on both insert and lookup.
	ctx = ContextWithApprovedPath(base, "/a/../b")
	if !isPathApproved(ctx, "/b") {
		t.Error("cleaned approved path must match")
	}
}

func TestSafePathWorkspaceStar(t *testing.T) {
	if _, err := SafePath(context.Background(), "*", "   "); err == nil {
		t.Fatal("empty requested path must error for wildcard workspace")
	}
	abs := filepath.Join(t.TempDir(), "a.txt")
	got, err := SafePath(context.Background(), "*", abs+"/../a.txt")
	if err != nil {
		t.Fatalf("absolute: %v", err)
	}
	if got != abs {
		t.Errorf("got %q, want %q", got, abs)
	}

	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	got, err = SafePath(context.Background(), "*", "relative.txt")
	if err != nil {
		t.Fatalf("relative: %v", err)
	}
	if got != filepath.Join(wd, "relative.txt") {
		t.Errorf("got %q, want %q", got, filepath.Join(wd, "relative.txt"))
	}
}

func TestSafePathApprovedPrefixAndNilContext(t *testing.T) {
	ws := t.TempDir()
	approvedRoot := t.TempDir()
	target := filepath.Join(approvedRoot, "nested", "a.txt")

	ctx := ContextWithApprovedPrefix(context.Background(), approvedRoot)
	got, err := SafePath(ctx, ws, target)
	if err != nil {
		t.Fatalf("approved prefix rejected: %v", err)
	}
	if got != target {
		t.Errorf("got %q, want %q", got, target)
	}

	// nil context: outside path must be rejected without panicking.
	if _, err := SafePath(nil, ws, target); err == nil {
		t.Fatal("unapproved path with nil context must be rejected")
	}

	// Explicit approval works with a nil context too, because SafePath hands
	// it to isUnderApprovedPrefix/isPathApproved which handle nil.
	ctx = ContextWithApprovedPath(nil, target)
	if _, err := SafePath(ctx, ws, target); err != nil {
		t.Fatalf("approved path with nil-derived context rejected: %v", err)
	}
}

func TestEffectiveWorkingDirAndDefaultWorkspace(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if got := EffectiveWorkingDir("*"); got != wd {
		t.Errorf("EffectiveWorkingDir(*) = %q, want %q", got, wd)
	}
	if got := EffectiveWorkingDir("/some/explicit"); got != "/some/explicit" {
		t.Errorf("EffectiveWorkingDir explicit = %q", got)
	}
	if got := defaultWorkspace(""); got != "." {
		t.Errorf("defaultWorkspace(\"\") = %q, want .", got)
	}
	if got := defaultWorkspace("ws"); got != "ws" {
		t.Errorf("defaultWorkspace(ws) = %q", got)
	}
}

func TestPathArg(t *testing.T) {
	cases := []struct {
		name  string
		input map[string]interface{}
		want  string
	}{
		{"file_path", map[string]interface{}{"file_path": "/a"}, "/a"},
		{"legacy path", map[string]interface{}{"path": "/b"}, "/b"},
		{"empty file_path falls back", map[string]interface{}{"file_path": "", "path": "/c"}, "/c"},
		{"file_path wins", map[string]interface{}{"file_path": "/d", "path": "/e"}, "/d"},
		{"non-string file_path", map[string]interface{}{"file_path": 1, "path": "/f"}, "/f"},
		{"none", map[string]interface{}{}, ""},
		{"empty legacy", map[string]interface{}{"path": ""}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := pathArg(tc.input); got != tc.want {
				t.Errorf("pathArg(%v) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}

// --- read.go --------------------------------------------------------------

func TestLooksBinary(t *testing.T) {
	cases := []struct {
		name string
		b    []byte
		want bool
	}{
		{"text", []byte("plain text"), false},
		{"nul in small input", []byte{'a', 0, 'b'}, true},
		{"empty", nil, false},
		{"nul just before 8192", append(make([]byte, 8191), 0), true},
		{"nul after 8192 ignored", append(bytes.Repeat([]byte("a"), 9000), 0), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := looksBinary(tc.b); got != tc.want {
				t.Errorf("looksBinary(len=%d) = %v, want %v", len(tc.b), got, tc.want)
			}
		})
	}
}

func TestIntArg(t *testing.T) {
	cases := []struct {
		name   string
		value  interface{}
		want   int
		wantOK bool
	}{
		{"float64", float64(3.9), 3, true},
		{"int", 4, 4, true},
		{"int64", int64(5), 5, true},
		{"json number", json.Number("6"), 6, true},
		{"bad json number", json.Number("nope"), 0, false},
		{"nil", nil, 0, false},
		{"string", "7", 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := intArg(map[string]interface{}{"k": tc.value}, "k")
			if got != tc.want || ok != tc.wantOK {
				t.Errorf("intArg(%v) = (%d, %v), want (%d, %v)", tc.value, got, ok, tc.want, tc.wantOK)
			}
		})
	}
	if _, ok := intArg(map[string]interface{}{}, "missing"); ok {
		t.Error("missing key must report false")
	}
}

func TestReadDescriptionAndArgVariants(t *testing.T) {
	ws := writeTestFile(t, "l1\nl2\nl3\n")
	tool := NewReadTool(ws)
	if strings.TrimSpace(tool.Description()) == "" {
		t.Error("Read Description is empty")
	}

	// Legacy "path" key, offsets passed as Go ints and json.Number.
	res, err := tool.Execute(context.Background(), map[string]interface{}{
		"path": "test.txt", "offset": 2, "limit": int64(1),
	})
	if err != nil {
		t.Fatalf("read with legacy path: %v", err)
	}
	if !strings.HasPrefix(res.(string), "2\tl2") {
		t.Errorf("read = %q", res)
	}

	res, err = tool.Execute(context.Background(), map[string]interface{}{
		"file_path": "test.txt", "offset": json.Number("1"), "limit": json.Number("2"),
	})
	if err != nil {
		t.Fatalf("read with json.Number: %v", err)
	}
	if !strings.HasPrefix(res.(string), "1\tl1\n2\tl2") {
		t.Errorf("read = %q", res)
	}

	// Offset below 1 and non-positive limit fall back to defaults.
	res, err = tool.Execute(context.Background(), map[string]interface{}{
		"file_path": "test.txt", "offset": float64(0), "limit": float64(-5),
	})
	if err != nil {
		t.Fatalf("read with defaults: %v", err)
	}
	if res != "1\tl1\n2\tl2\n3\tl3" {
		t.Errorf("read = %q", res)
	}
}

func TestReadRejectsOversizedFile(t *testing.T) {
	ws := t.TempDir()
	p := filepath.Join(ws, "big.bin")
	f, err := os.Create(p) //nolint:gosec // controlled test fixture path
	if err != nil {
		t.Fatal(err)
	}
	// Sparse file: no real 32MB of I/O, but Stat reports the full size.
	if err := f.Truncate(maxReadFileBytes + 1); err != nil {
		_ = f.Close()
		t.Skipf("truncate unavailable: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	tool := NewReadTool(ws)
	_, err = tool.Execute(context.Background(), map[string]interface{}{"file_path": "big.bin"})
	if err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("Read(oversized) = %v, want too-large error", err)
	}
}

func TestReadUnreadableFile(t *testing.T) {
	ws := t.TempDir()
	p := filepath.Join(ws, "secret.txt")
	if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, 0o000); err != nil { //nolint:gosec // controlled test fixture path/permissions
		t.Skipf("chmod unavailable: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(p, 0o600) }) //nolint:gosec // controlled test fixture path/permissions

	tool := NewReadTool(ws)
	_, err := tool.Execute(context.Background(), map[string]interface{}{"file_path": "secret.txt"})
	if err == nil {
		t.Skip("process can read mode-000 files (likely root); unreadable branch not reachable")
	}
}

func TestReadCanceledContext(t *testing.T) {
	tool := NewReadTool(t.TempDir())
	if _, err := tool.Execute(canceledCtx(), map[string]interface{}{"file_path": "x"}); err == nil {
		t.Fatal("canceled context must return an error")
	}
}

// --- write.go -------------------------------------------------------------

func TestWriteDescriptionAndErrors(t *testing.T) {
	ws := t.TempDir()
	tool := NewWriteTool(ws)
	if strings.TrimSpace(tool.Description()) == "" {
		t.Error("Write Description is empty")
	}
	if _, err := tool.Execute(canceledCtx(), map[string]interface{}{"file_path": "x", "content": "y"}); err == nil {
		t.Fatal("canceled context must return an error")
	}
	if _, err := tool.Execute(context.Background(), map[string]interface{}{"content": "y"}); err == nil {
		t.Fatal("missing file_path must error")
	}
	if _, err := tool.Execute(context.Background(), map[string]interface{}{"file_path": "x"}); err == nil {
		t.Fatal("missing content must error")
	}
	if err := os.Mkdir(filepath.Join(ws, "dir"), 0o750); err != nil {
		t.Fatal(err)
	}
	if _, err := tool.Execute(context.Background(), map[string]interface{}{"file_path": "dir", "content": "y"}); err == nil {
		t.Fatal("writing over a directory must error")
	}
	outside := filepath.Join(t.TempDir(), "out.txt")
	if _, err := tool.Execute(context.Background(), map[string]interface{}{"file_path": outside, "content": "y"}); err == nil {
		t.Fatal("path outside workspace must error")
	}
}

func TestWritePreservesFileModeAndLegacyPathKey(t *testing.T) {
	ws := t.TempDir()
	p := filepath.Join(ws, "f.txt")
	if err := os.WriteFile(p, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	tool := NewWriteTool(ws)
	if _, err := tool.Execute(context.Background(), map[string]interface{}{
		"path": "f.txt", "content": "new",
	}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, want 0600", info.Mode().Perm())
	}
	if got, _ := os.ReadFile(p); string(got) != "new" { //nolint:gosec // controlled test fixture path/permissions
		t.Errorf("content = %q", got)
	}
}

func TestWriteAtomicFailureInReadOnlyDir(t *testing.T) {
	ws := t.TempDir()
	p := filepath.Join(ws, "f.txt")
	if err := os.WriteFile(p, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(ws, 0o500); err != nil { //nolint:gosec // controlled test fixture path/permissions
		t.Skipf("chmod unavailable: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(ws, 0o750) }) //nolint:gosec // controlled test fixture path/permissions

	tool := NewWriteTool(ws)
	if _, err := tool.Execute(context.Background(), map[string]interface{}{
		"file_path": "f.txt", "content": "new",
	}); err == nil {
		t.Skip("process can write to mode-0500 directories (likely root)")
	}
	if got, _ := os.ReadFile(p); string(got) != "old" { //nolint:gosec // controlled test fixture path/permissions
		t.Errorf("failed write must not alter the file, got %q", got)
	}
}

// --- edit.go --------------------------------------------------------------

func TestEditDescriptionAndArgErrors(t *testing.T) {
	ws, _ := writeEditFile(t, "a\n")
	tool := NewEditTool(ws)
	if strings.TrimSpace(tool.Description()) == "" {
		t.Error("Edit Description is empty")
	}
	if _, err := tool.Execute(canceledCtx(), map[string]interface{}{
		"file_path": "f.txt", "old_string": "a", "new_string": "b",
	}); err == nil {
		t.Fatal("canceled context must error")
	}

	cases := []struct {
		name  string
		input map[string]interface{}
		want  string
	}{
		{"missing file_path", map[string]interface{}{"old_string": "a", "new_string": "b"}, "file_path is required"},
		{"missing old_string", map[string]interface{}{"file_path": "f.txt", "new_string": "b"}, "old_string is required"},
		{"missing new_string", map[string]interface{}{"file_path": "f.txt", "old_string": "a"}, "new_string is required"},
		{"empty old_string", map[string]interface{}{"file_path": "f.txt", "old_string": "", "new_string": "b"}, "must not be empty"},
		{"empty hunks fall back", map[string]interface{}{"file_path": "f.txt", "hunks": []interface{}{}}, "old_string is required"},
		{"hunk missing old", map[string]interface{}{"file_path": "f.txt", "hunks": []interface{}{
			map[string]interface{}{"new_string": "b"},
		}}, "hunk old_string is required"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := tool.Execute(context.Background(), tc.input)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}

	if err := os.Mkdir(filepath.Join(ws, "sub"), 0o750); err != nil {
		t.Fatal(err)
	}
	_, err := tool.Execute(context.Background(), map[string]interface{}{
		"file_path": "sub", "old_string": "a", "new_string": "b",
	})
	if err == nil || !strings.Contains(err.Error(), "cannot edit directory") {
		t.Fatalf("editing a directory = %v", err)
	}
}

func TestEditLegacyKeys(t *testing.T) {
	ws, p := writeEditFile(t, "alpha\nbeta\n")
	tool := NewEditTool(ws)

	if _, err := tool.Execute(context.Background(), map[string]interface{}{
		"file_path": "f.txt", "old_str": "alpha", "new_str": "A",
	}); err != nil {
		t.Fatalf("legacy single keys: %v", err)
	}
	if got := readEditFile(t, p); got != "A\nbeta\n" {
		t.Fatalf("content = %q", got)
	}

	if _, err := tool.Execute(context.Background(), map[string]interface{}{
		"file_path": "f.txt",
		"hunks": []interface{}{
			map[string]interface{}{"old_str": "beta", "new_str": "B"},
		},
	}); err != nil {
		t.Fatalf("legacy hunk keys: %v", err)
	}
	if got := readEditFile(t, p); got != "A\nB\n" {
		t.Fatalf("content = %q", got)
	}
}

func TestEditToleranceReplaceAll(t *testing.T) {
	// Trailing-space difference forces the line-tolerance ladder; replace_all
	// then splices every matched range in the tolerance path.
	ws, p := writeEditFile(t, "abc \nabc\n")
	tool := NewEditTool(ws)
	if _, err := tool.Execute(context.Background(), map[string]interface{}{
		"file_path":   "f.txt",
		"old_string":  "abc\nabc",
		"new_string":  "xyz",
		"replace_all": true,
	}); err != nil {
		t.Fatalf("tolerance replace_all: %v", err)
	}
	if got := readEditFile(t, p); got != "xyz" {
		t.Fatalf("content = %q, want xyz", got)
	}
}

func TestEditToleranceAmbiguousReportsLineNumbers(t *testing.T) {
	// The exact-substring scan misses because of indentation, so the
	// line-tolerance ladder decides uniqueness and must print line numbers.
	ws, _ := writeEditFile(t, "foo\n  foo\nbar\nfoo\n  foo\n")
	tool := NewEditTool(ws)
	_, err := tool.Execute(context.Background(), map[string]interface{}{
		"file_path":  "f.txt",
		"old_string": "foo\nfoo",
		"new_string": "x",
	})
	if err == nil || !strings.Contains(err.Error(), "line(s) 1, 4") {
		t.Fatalf("error = %v, want line(s) 1, 4", err)
	}
}

func TestEditAtomicFailureInReadOnlyDir(t *testing.T) {
	ws := t.TempDir()
	sub := filepath.Join(ws, "ro")
	if err := os.Mkdir(sub, 0o750); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(sub, "f.txt")
	if err := os.WriteFile(p, []byte("old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sub, 0o500); err != nil { //nolint:gosec // controlled test fixture path/permissions
		t.Skipf("chmod unavailable: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(sub, 0o750) }) //nolint:gosec // controlled test fixture path/permissions

	tool := NewEditTool(ws)
	if _, err := tool.Execute(context.Background(), map[string]interface{}{
		"file_path": "ro/f.txt", "old_string": "old", "new_string": "new",
	}); err == nil {
		t.Skip("process can write to mode-0500 directories (likely root)")
	}
	if got, _ := os.ReadFile(p); string(got) != "old\n" { //nolint:gosec // controlled test fixture path/permissions
		t.Errorf("failed edit must not alter the file, got %q", got)
	}
}

func TestEditRejectsHunksWithInvalidShape(t *testing.T) {
	ws, _ := writeEditFile(t, "a\n")
	tool := NewEditTool(ws)
	// A hunk that is not an object cannot be unmarshalled into rawHunk.
	_, err := tool.Execute(context.Background(), map[string]interface{}{
		"file_path": "f.txt",
		"hunks":     []interface{}{"not-an-object"},
	})
	if err == nil || !strings.Contains(err.Error(), "invalid hunks") {
		t.Fatalf("error = %v, want invalid hunks", err)
	}
}

func TestFormatLineNumbers(t *testing.T) {
	if got := formatLineNumbers([]int{0, 2, 10}); got != "1, 3, 11" {
		t.Errorf("formatLineNumbers = %q, want 1, 3, 11", got)
	}
}
