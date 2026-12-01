package tools

import (
	"context"
	"errors"
	"io/fs"
	"strings"
	"testing"

	"github.com/xichan96/cortex/agent/execution"
)

func TestEdgeStat(t *testing.T) {
	notFoundSentinel := errors.New("fs_not_found")
	classify := func(err error) bool { return errors.Is(err, notFoundSentinel) }

	t.Run("found", func(t *testing.T) {
		b := &fakeBackend{id: "edge"}
		b.statFn = func(_ context.Context, p string) (execution.FileInfo, error) {
			return execution.FileInfo{Path: p, Size: 7, MTime: 42}, nil
		}
		info, exists, err := EdgeStat(context.Background(), b, "/a", nil)
		if err != nil || !exists || info.Size != 7 || info.MTime != 42 {
			t.Fatalf("info = %+v, exists = %v, err = %v", info, exists, err)
		}
	})

	t.Run("not found classified", func(t *testing.T) {
		b := &fakeBackend{id: "edge"}
		b.statFn = func(context.Context, string) (execution.FileInfo, error) {
			return execution.FileInfo{}, notFoundSentinel
		}
		info, exists, err := EdgeStat(context.Background(), b, "/missing", classify)
		if err != nil || exists {
			t.Fatalf("info = %+v, exists = %v, err = %v", info, exists, err)
		}
		if info.Path != "/missing" {
			t.Fatalf("info.Path = %q, want the requested path", info.Path)
		}
	})

	t.Run("unclassified error propagates", func(t *testing.T) {
		b := &fakeBackend{id: "edge"}
		b.statFn = func(context.Context, string) (execution.FileInfo, error) {
			return execution.FileInfo{}, notFoundSentinel
		}
		if _, _, err := EdgeStat(context.Background(), b, "/a", nil); !errors.Is(err, notFoundSentinel) {
			t.Fatalf("err = %v, want sentinel", err)
		}
	})

	t.Run("other error not treated as missing", func(t *testing.T) {
		transport := errors.New("transport")
		b := &fakeBackend{id: "edge"}
		b.statFn = func(context.Context, string) (execution.FileInfo, error) {
			return execution.FileInfo{}, transport
		}
		if _, _, err := EdgeStat(context.Background(), b, "/a", classify); !errors.Is(err, transport) {
			t.Fatalf("err = %v, want transport error", err)
		}
	})
}

func TestFileToolPath(t *testing.T) {
	tests := []struct {
		name string
		args map[string]any
		want string
	}{
		{"nil", nil, ""},
		{"file_path", map[string]any{"file_path": "/a"}, "/a"},
		{"path alias", map[string]any{"path": "/b"}, "/b"},
		{"file_path wins", map[string]any{"file_path": "/a", "path": "/b"}, "/a"},
		{"empty file_path falls to path", map[string]any{"file_path": "", "path": "/b"}, "/b"},
		{"non-string", map[string]any{"file_path": 3}, ""},
	}
	for _, tt := range tests {
		if got := fileToolPath(tt.args); got != tt.want {
			t.Errorf("%s: fileToolPath = %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestEdgeMaxReadBytes(t *testing.T) {
	if got := edgeMaxReadBytes(&fakeBackend{id: "edge"}); got != execution.DefaultEdgeMaxReadBytes {
		t.Fatalf("plain backend = %d, want default", got)
	}
	edge := newEdgeBackend("edge:a")
	edge.maxReadBytes = 1024
	if got := edgeMaxReadBytes(edge); got != 1024 {
		t.Fatalf("custom = %d, want 1024", got)
	}
	edge.maxReadBytes = 0
	if got := edgeMaxReadBytes(edge); got != execution.DefaultEdgeMaxReadBytes {
		t.Fatalf("zero = %d, want default", got)
	}
	edge.maxReadBytes = -1
	if got := edgeMaxReadBytes(edge); got != execution.DefaultEdgeMaxReadBytes {
		t.Fatalf("negative = %d, want default", got)
	}
}

// readBackend builds an edge backend whose Stat reports a 12-byte file and
// whose ReadFile returns content.
func readBackend(content string) *fakeEdgeBackend {
	edge := newEdgeBackend("edge:a")
	edge.maxReadBytes = 1 << 20
	edge.statFn = func(_ context.Context, p string) (execution.FileInfo, error) {
		return execution.FileInfo{Path: p, Size: int64(len(content)), MTime: 99}, nil
	}
	edge.readFn = func(context.Context, string, int64, int) ([]byte, bool, error) {
		return []byte(content), false, nil
	}
	return edge
}

func TestExecuteEdgeRead(t *testing.T) {
	t.Run("happy path", func(t *testing.T) {
		edge := readBackend("hello\nworld\n")
		out, err := executeEdgeRead(context.Background(),
			map[string]any{"file_path": "/remote/a.txt"}, edge, nil)
		if err != nil {
			t.Fatalf("executeEdgeRead: %v", err)
		}
		if got := out.(string); got != "1\thello\n2\tworld" {
			t.Fatalf("output = %q", got)
		}
	})

	t.Run("offset and limit", func(t *testing.T) {
		edge := readBackend("hello\nworld\n")
		out, err := executeEdgeRead(context.Background(),
			map[string]any{"file_path": "/remote/a.txt", "offset": 2, "limit": 1}, edge, nil)
		if err != nil {
			t.Fatalf("executeEdgeRead: %v", err)
		}
		if got := out.(string); got != "2\tworld" {
			t.Fatalf("output = %q", got)
		}
	})

	t.Run("path alias", func(t *testing.T) {
		edge := readBackend("x\n")
		if _, err := executeEdgeRead(context.Background(), map[string]any{"path": "/remote/a.txt"}, edge, nil); err != nil {
			t.Fatalf("executeEdgeRead: %v", err)
		}
	})

	t.Run("missing file_path", func(t *testing.T) {
		_, err := executeEdgeRead(context.Background(), map[string]any{}, newEdgeBackend("edge:a"), nil)
		if err == nil || !strings.Contains(err.Error(), "file_path is required") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("not found", func(t *testing.T) {
		edge := newEdgeBackend("edge:a")
		edge.statFn = func(context.Context, string) (execution.FileInfo, error) { return execution.FileInfo{}, fs.ErrNotExist }
		notFound := func(err error) bool { return errors.Is(err, fs.ErrNotExist) }
		_, err := executeEdgeRead(context.Background(), map[string]any{"file_path": "/x"}, edge, notFound)
		if err == nil || !strings.Contains(err.Error(), "File does not exist: /x") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("not found unclassified", func(t *testing.T) {
		edge := newEdgeBackend("edge:a")
		edge.statFn = func(context.Context, string) (execution.FileInfo, error) { return execution.FileInfo{}, fs.ErrNotExist }
		if _, err := executeEdgeRead(context.Background(), map[string]any{"file_path": "/x"}, edge, nil); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("err = %v, want stat error", err)
		}
	})

	t.Run("directory", func(t *testing.T) {
		edge := newEdgeBackend("edge:a")
		edge.statFn = func(_ context.Context, p string) (execution.FileInfo, error) {
			return execution.FileInfo{Path: p, IsDir: true}, nil
		}
		_, err := executeEdgeRead(context.Background(), map[string]any{"file_path": "/dir"}, edge, nil)
		if err == nil || !strings.Contains(err.Error(), "is a directory") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("too large by stat", func(t *testing.T) {
		edge := newEdgeBackend("edge:a")
		edge.maxReadBytes = 2
		edge.statFn = func(_ context.Context, p string) (execution.FileInfo, error) {
			return execution.FileInfo{Path: p, Size: 3}, nil
		}
		_, err := executeEdgeRead(context.Background(), map[string]any{"file_path": "/big"}, edge, nil)
		if err == nil || !strings.Contains(err.Error(), "too large") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("truncated chunk", func(t *testing.T) {
		edge := newEdgeBackend("edge:a")
		edge.statFn = func(_ context.Context, p string) (execution.FileInfo, error) {
			return execution.FileInfo{Path: p, Size: 2}, nil
		}
		edge.readFn = func(context.Context, string, int64, int) ([]byte, bool, error) {
			return []byte("ab"), true, nil
		}
		_, err := executeEdgeRead(context.Background(), map[string]any{"file_path": "/x"}, edge, nil)
		if err == nil || !strings.Contains(err.Error(), "truncated chunk") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("read error", func(t *testing.T) {
		boom := errors.New("read boom")
		edge := readBackend("x")
		edge.readFn = func(context.Context, string, int64, int) ([]byte, bool, error) {
			return nil, false, boom
		}
		if _, err := executeEdgeRead(context.Background(), map[string]any{"file_path": "/x"}, edge, nil); !errors.Is(err, boom) {
			t.Fatalf("err = %v, want read error", err)
		}
	})

	t.Run("binary mirror keeps fs semantics", func(t *testing.T) {
		edge := readBackend("a\x00b")
		_, err := executeEdgeRead(context.Background(), map[string]any{"file_path": "/x"}, edge, nil)
		if err == nil || !strings.Contains(err.Error(), "binary file") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestExecuteEdgeWrite(t *testing.T) {
	t.Run("create", func(t *testing.T) {
		edge := newEdgeBackend("edge:a")
		edge.statFn = func(context.Context, string) (execution.FileInfo, error) { return execution.FileInfo{}, fs.ErrNotExist }
		notFound := func(err error) bool { return errors.Is(err, fs.ErrNotExist) }
		out, err := executeEdgeWrite(context.Background(),
			map[string]any{"file_path": "/remote/new.txt", "content": "hi"}, edge, notFound)
		if err != nil {
			t.Fatalf("executeEdgeWrite: %v", err)
		}
		if got := out.(string); got != "File created successfully at: /remote/new.txt" {
			t.Fatalf("output = %q", got)
		}
		w := edge.lastWrite(t)
		if w.path != "/remote/new.txt" || string(w.data) != "hi" || w.baseMTime != 0 {
			t.Fatalf("write = %+v", w)
		}
	})

	t.Run("update", func(t *testing.T) {
		edge := newEdgeBackend("edge:a")
		edge.statFn = func(_ context.Context, p string) (execution.FileInfo, error) {
			return execution.FileInfo{Path: p, MTime: 5}, nil
		}
		out, err := executeEdgeWrite(context.Background(),
			map[string]any{"file_path": "/remote/a.txt", "content": "new"}, edge, nil)
		if err != nil {
			t.Fatalf("executeEdgeWrite: %v", err)
		}
		if got := out.(string); got != "The file /remote/a.txt has been updated successfully." {
			t.Fatalf("output = %q", got)
		}
		if w := edge.lastWrite(t); w.baseMTime != 0 {
			t.Fatalf("Write must not use optimistic locking, baseMTime = %d", w.baseMTime)
		}
	})

	t.Run("directory", func(t *testing.T) {
		edge := newEdgeBackend("edge:a")
		edge.statFn = func(_ context.Context, p string) (execution.FileInfo, error) {
			return execution.FileInfo{Path: p, IsDir: true}, nil
		}
		_, err := executeEdgeWrite(context.Background(),
			map[string]any{"file_path": "/dir", "content": "x"}, edge, nil)
		if err == nil || !strings.Contains(err.Error(), "path is a directory") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("stat error", func(t *testing.T) {
		boom := errors.New("stat boom")
		edge := newEdgeBackend("edge:a")
		edge.statFn = func(context.Context, string) (execution.FileInfo, error) { return execution.FileInfo{}, boom }
		if _, err := executeEdgeWrite(context.Background(),
			map[string]any{"file_path": "/x", "content": "x"}, edge, nil); !errors.Is(err, boom) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("write error", func(t *testing.T) {
		boom := errors.New("write boom")
		edge := newEdgeBackend("edge:a")
		edge.statFn = func(context.Context, string) (execution.FileInfo, error) { return execution.FileInfo{}, fs.ErrNotExist }
		notFound := func(err error) bool { return errors.Is(err, fs.ErrNotExist) }
		edge.writeFn = func(context.Context, string, []byte, int64) error { return boom }
		if _, err := executeEdgeWrite(context.Background(),
			map[string]any{"file_path": "/x", "content": "x"}, edge, notFound); !errors.Is(err, boom) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("missing path and content", func(t *testing.T) {
		edge := newEdgeBackend("edge:a")
		if _, err := executeEdgeWrite(context.Background(), map[string]any{"content": "x"}, edge, nil); err == nil ||
			!strings.Contains(err.Error(), "file_path is required") {
			t.Fatalf("err = %v", err)
		}
		if _, err := executeEdgeWrite(context.Background(), map[string]any{"file_path": "/x"}, edge, nil); err == nil ||
			!strings.Contains(err.Error(), "content is required") {
			t.Fatalf("err = %v", err)
		}
		if _, err := executeEdgeWrite(context.Background(), map[string]any{"file_path": "/x", "content": 3}, edge, nil); err == nil ||
			!strings.Contains(err.Error(), "content is required") {
			t.Fatalf("err = %v", err)
		}
	})
}

func editBackend(content string) *fakeEdgeBackend {
	edge := newEdgeBackend("edge:a")
	edge.maxReadBytes = 1 << 20
	edge.statFn = func(_ context.Context, p string) (execution.FileInfo, error) {
		return execution.FileInfo{Path: p, Size: int64(len(content)), MTime: 1234}, nil
	}
	edge.readFn = func(context.Context, string, int64, int) ([]byte, bool, error) {
		return []byte(content), false, nil
	}
	return edge
}

func TestExecuteEdgeEdit(t *testing.T) {
	t.Run("happy path writes back with base mtime", func(t *testing.T) {
		edge := editBackend("hello world\n")
		out, err := executeEdgeEdit(context.Background(), map[string]any{
			"file_path": "/remote/a.txt", "old_string": "world", "new_string": "go",
		}, edge, nil)
		if err != nil {
			t.Fatalf("executeEdgeEdit: %v", err)
		}
		if got := out.(string); got != "The file /remote/a.txt has been updated successfully." {
			t.Fatalf("output = %q", got)
		}
		w := edge.lastWrite(t)
		if w.path != "/remote/a.txt" || string(w.data) != "hello go\n" || w.baseMTime != 1234 {
			t.Fatalf("write = %+v", w)
		}
	})

	t.Run("missing file_path", func(t *testing.T) {
		_, err := executeEdgeEdit(context.Background(), map[string]any{"old_string": "a", "new_string": "b"},
			newEdgeBackend("edge:a"), nil)
		if err == nil || !strings.Contains(err.Error(), "file_path is required") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("not found", func(t *testing.T) {
		edge := newEdgeBackend("edge:a")
		edge.statFn = func(context.Context, string) (execution.FileInfo, error) { return execution.FileInfo{}, fs.ErrNotExist }
		notFound := func(err error) bool { return errors.Is(err, fs.ErrNotExist) }
		_, err := executeEdgeEdit(context.Background(), map[string]any{
			"file_path": "/x", "old_string": "a", "new_string": "b",
		}, edge, notFound)
		if err == nil || !strings.Contains(err.Error(), "File does not exist: /x") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("directory", func(t *testing.T) {
		edge := newEdgeBackend("edge:a")
		edge.statFn = func(_ context.Context, p string) (execution.FileInfo, error) {
			return execution.FileInfo{Path: p, IsDir: true}, nil
		}
		_, err := executeEdgeEdit(context.Background(), map[string]any{
			"file_path": "/dir", "old_string": "a", "new_string": "b",
		}, edge, nil)
		if err == nil || !strings.Contains(err.Error(), "cannot edit directory") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("too large", func(t *testing.T) {
		edge := newEdgeBackend("edge:a")
		edge.maxReadBytes = 2
		edge.statFn = func(_ context.Context, p string) (execution.FileInfo, error) {
			return execution.FileInfo{Path: p, Size: 3}, nil
		}
		_, err := executeEdgeEdit(context.Background(), map[string]any{
			"file_path": "/big", "old_string": "a", "new_string": "b",
		}, edge, nil)
		if err == nil || !strings.Contains(err.Error(), "too large") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("truncated chunk", func(t *testing.T) {
		edge := newEdgeBackend("edge:a")
		edge.statFn = func(_ context.Context, p string) (execution.FileInfo, error) {
			return execution.FileInfo{Path: p, Size: 2}, nil
		}
		edge.readFn = func(context.Context, string, int64, int) ([]byte, bool, error) {
			return []byte("ab"), true, nil
		}
		_, err := executeEdgeEdit(context.Background(), map[string]any{
			"file_path": "/x", "old_string": "a", "new_string": "b",
		}, edge, nil)
		if err == nil || !strings.Contains(err.Error(), "truncated chunk") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("read error", func(t *testing.T) {
		boom := errors.New("read boom")
		edge := editBackend("x")
		edge.readFn = func(context.Context, string, int64, int) ([]byte, bool, error) { return nil, false, boom }
		if _, err := executeEdgeEdit(context.Background(), map[string]any{
			"file_path": "/x", "old_string": "a", "new_string": "b",
		}, edge, nil); !errors.Is(err, boom) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("edit error rewrites temp path", func(t *testing.T) {
		edge := editBackend("hello\n")
		_, err := executeEdgeEdit(context.Background(), map[string]any{
			"file_path": "/remote/a.txt", "old_string": "absent", "new_string": "x",
		}, edge, nil)
		if err == nil {
			t.Fatal("expected edit error")
		}
		if !strings.Contains(err.Error(), "/remote/a.txt") {
			t.Fatalf("error should name the remote path: %v", err)
		}
		if strings.Contains(err.Error(), "dojo-edge-file-") {
			t.Fatalf("error leaks the temp mirror path: %v", err)
		}
		if edge.writeCount() != 0 {
			t.Fatalf("failed edit must not write, writes = %d", edge.writeCount())
		}
	})

	t.Run("write error", func(t *testing.T) {
		boom := errors.New("conflict")
		edge := editBackend("hello world\n")
		edge.writeFn = func(context.Context, string, []byte, int64) error { return boom }
		if _, err := executeEdgeEdit(context.Background(), map[string]any{
			"file_path": "/remote/a.txt", "old_string": "world", "new_string": "go",
		}, edge, nil); !errors.Is(err, boom) {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestRewriteTempPathValue(t *testing.T) {
	if got := rewriteTempPathValue(42, "/tmp/x", "/remote/x"); got != 42 {
		t.Fatalf("non-string value = %v, want unchanged", got)
	}
	got := rewriteTempPathValue("temp /tmp/dir/content untouched /tmp/dir2/content", "/tmp/dir/content", "/remote/a")
	if got != "temp /remote/a untouched /tmp/dir2/content" {
		t.Fatalf("rewrite = %q", got)
	}
}

func TestRewriteTempPathError(t *testing.T) {
	if err := rewriteTempPathError(nil, "/tmp/x", "/remote/x"); err != nil {
		t.Fatalf("nil error = %v", err)
	}
	sentinel := errors.New("cause")
	unchanged := rewriteTempPathError(sentinel, "/tmp/x", "/remote/x")
	if unchanged != sentinel {
		t.Fatalf("unchanged error should be returned as-is")
	}
	wrapped := rewriteTempPathError(errors.New("cannot read /tmp/x"), "/tmp/x", "/remote/x")
	if wrapped.Error() != "cannot read /remote/x" {
		t.Fatalf("rewritten = %q", wrapped.Error())
	}

	cause := errors.New("base /tmp/x failed")
	rewritten := rewriteTempPathError(cause, "/tmp/x", "/remote/x")
	if !errors.Is(rewritten, cause) {
		t.Fatal("rewritten error must preserve the unwrap chain")
	}
	var target *rewrittenError
	if !errors.As(rewritten, &target) {
		t.Fatalf("rewritten error type = %T", rewritten)
	}
}
