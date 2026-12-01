package tools

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xichan96/cortex/agent/execution"
)

func TestShellQuote(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"empty", "", "''"},
		{"plain", "abc", "'abc'"},
		{"space", "a b", "'a b'"},
		{"single quote", "it's", `'it'\''s'`},
		{"double quote", `say "hi"`, `'say "hi"'`},
		{"newline", "line1\nline2", "'line1\nline2'"},
		{"command substitution", "$(rm -rf /)", "'$(rm -rf /)'"},
		{"backticks", "`id`", "'`id`'"},
		{"shell operators", "a; b && c || d", "'a; b && c || d'"},
		{"backslash", `back\slash`, `'back\slash'`},
		{"dollar var", "$HOME", "'$HOME'"},
		{"leading dash", "--files", "'--files'"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ShellQuote(tt.in)
			if got != tt.want {
				t.Fatalf("ShellQuote(%q) = %q, want %q", tt.in, got, tt.want)
			}
			// A quoted argument must be entirely literal: it starts and ends
			// with a quote, so no shell metacharacter can escape it.
			if !strings.HasPrefix(got, "'") || !strings.HasSuffix(got, "'") {
				t.Fatalf("ShellQuote(%q) = %q is not quoted", tt.in, got)
			}
		})
	}
}

func TestEdgeSearchPathArg(t *testing.T) {
	tests := []struct {
		name     string
		args     map[string]any
		worksp   string
		wantRel  string
		provided bool
		wantErr  string
	}{
		{"nil args", nil, "/ws", ".", false, ""},
		{"empty path", map[string]any{"path": ""}, "/ws", ".", false, ""},
		{"non-string path", map[string]any{"path": 3}, "/ws", ".", false, ""},
		{"relative", map[string]any{"path": "sub/dir"}, "/ws", "sub/dir", true, ""},
		{"cleaned relative", map[string]any{"path": "./sub/../sub/x"}, "/ws", "sub/x", true, ""},
		{"absolute inside workspace", map[string]any{"path": "/ws/sub"}, "/ws", "sub", true, ""},
		{"absolute workspace root", map[string]any{"path": "/ws"}, "/ws", ".", true, ""},
		{"absolute without workspace", map[string]any{"path": "/ws/sub"}, "", "", false, "未绑定设备工作区"},
		{"absolute outside workspace", map[string]any{"path": "/other/x"}, "/ws", "", false, "不在设备工作区"},
		{"parent escape", map[string]any{"path": "../x"}, "/ws", "", false, "越出设备工作区"},
		{"bare parent", map[string]any{"path": ".."}, "/ws", "", false, "越出设备工作区"},
		{"home path", map[string]any{"path": "~/x"}, "/ws", "", false, "不支持 ~"},
		{"NUL", map[string]any{"path": "/ws/a\x00b"}, "/ws", "", false, "NUL"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rel, provided, err := edgeSearchPathArg(tt.args, tt.worksp)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if rel != tt.wantRel || provided != tt.provided {
				t.Fatalf("rel,provided = %q,%v; want %q,%v", rel, provided, tt.wantRel, tt.provided)
			}
		})
	}
}

func TestParseRipgrepFiles(t *testing.T) {
	tests := []struct {
		name    string
		out     string
		worksp  string
		want    []string
		wantErr string
	}{
		{"empty", "", "/ws", nil, ""},
		{"nul terminated", "a.go\x00b.go\x00", "/ws", []string{"a.go", "b.go"}, ""},
		{"skips dot and empty", ".\x00\x00a.go", "/ws", []string{"a.go"}, ""},
		{"absolute inside", "/ws/sub/a.go\x00", "/ws", []string{"sub/a.go"}, ""},
		{"absolute outside", "/other/a.go\x00", "/ws", nil, "不在工作区"},
		{"absolute without workspace", "/ws/a.go\x00", "", nil, "未绑定工作区"},
		{"parent escape", "../a.go\x00", "/ws", nil, "越出工作区"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseRipgrepFiles([]byte(tt.out), tt.worksp)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if strings.Join(got, ",") != strings.Join(tt.want, ",") {
				t.Fatalf("files = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestEdgeMirrorRelPath(t *testing.T) {
	tests := []struct {
		name    string
		path    string
		worksp  string
		want    string
		wantErr string
	}{
		{"relative", "sub/a.go", "/ws", "sub/a.go", ""},
		{"cleaned", "sub/./a.go", "/ws", "sub/a.go", ""},
		{"absolute inside", "/ws/sub/a.go", "/ws", "sub/a.go", ""},
		{"absolute without workspace", "/ws/a.go", "", "", "未绑定工作区"},
		{"absolute outside", "/other/a.go", "/ws", "", "不在工作区"},
		{"absolute parent", "/ws/../a.go", "/ws", "", "不在工作区"},
		{"relative parent", "../a.go", "/ws", "", "越出工作区"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := edgeMirrorRelPath(tt.path, tt.worksp)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("got %q, err %v; want %q", got, err, tt.want)
			}
		})
	}
}

func TestRipgrepMissing(t *testing.T) {
	tests := []struct {
		name string
		res  execution.ExecResult
		want bool
	}{
		{"exit 127", execution.ExecResult{ExitCode: 127}, true},
		{"command not found", execution.ExecResult{ExitCode: 2, Stderr: []byte("sh: rg: command not found")}, true},
		{"not found with rg", execution.ExecResult{ExitCode: 2, Stderr: []byte("rg: not found")}, true},
		{"other failure", execution.ExecResult{ExitCode: 2, Stderr: []byte("permission denied")}, false},
	}
	for _, tt := range tests {
		if got := ripgrepMissing(tt.res); got != tt.want {
			t.Errorf("%s: ripgrepMissing = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestEdgeRipgrep(t *testing.T) {
	newBackend := func(res execution.ExecResult, err error) *fakeEdgeBackend {
		edge := newEdgeBackend("edge:a")
		edge.execFn = func(context.Context, execution.ExecRequest) (execution.ExecResult, error) {
			return res, err
		}
		return edge
	}

	t.Run("success", func(t *testing.T) {
		edge := newBackend(execution.ExecResult{ExitCode: 0, Stdout: []byte("a.go\x00")}, nil)
		out, empty, err := edgeRipgrep(context.Background(), edge, "rg --files")
		if err != nil || empty || string(out) != "a.go\x00" {
			t.Fatalf("out = %q, empty = %v, err = %v", out, empty, err)
		}
		req := edge.lastExec(t)
		if req.Mode != execution.ExecShell || req.Command != "rg --files" {
			t.Fatalf("request = %+v", req)
		}
		if req.Timeout != edgeSearchTimeout || req.MaxOutputBytes != executionMaxOutputBytes || req.Dir != "" {
			t.Fatalf("request = %+v", req)
		}
	})

	t.Run("no matches", func(t *testing.T) {
		out, empty, err := edgeRipgrep(context.Background(),
			newBackend(execution.ExecResult{ExitCode: 1}, nil), "rg")
		if err != nil || !empty || out != nil {
			t.Fatalf("out = %q, empty = %v, err = %v", out, empty, err)
		}
	})

	t.Run("exec error", func(t *testing.T) {
		boom := errors.New("transport")
		_, _, err := edgeRipgrep(context.Background(), newBackend(execution.ExecResult{}, boom), "rg")
		if !errors.Is(err, boom) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("truncated output", func(t *testing.T) {
		_, _, err := edgeRipgrep(context.Background(),
			newBackend(execution.ExecResult{ExitCode: 0, Truncated: true}, nil), "rg")
		if err == nil || !strings.Contains(err.Error(), "截断") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("ripgrep missing", func(t *testing.T) {
		_, _, err := edgeRipgrep(context.Background(),
			newBackend(execution.ExecResult{ExitCode: 127}, nil), "rg")
		if err == nil || !strings.Contains(err.Error(), "ripgrep") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("failure with stderr", func(t *testing.T) {
		_, _, err := edgeRipgrep(context.Background(),
			newBackend(execution.ExecResult{ExitCode: 2, Stderr: []byte(" boom \n")}, nil), "rg")
		if err == nil || !strings.Contains(err.Error(), "exit 2") || !strings.Contains(err.Error(), "boom") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("failure without stderr", func(t *testing.T) {
		_, _, err := edgeRipgrep(context.Background(),
			newBackend(execution.ExecResult{ExitCode: 2}, nil), "rg")
		if err == nil || !strings.Contains(err.Error(), "无错误输出") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestEdgeGlobPattern(t *testing.T) {
	tests := []struct {
		name    string
		pattern string
		worksp  string
		want    string
		wantErr string
	}{
		{"relative unchanged", "**/*.go", "/ws", "**/*.go", ""},
		{"absolute inside", "/ws/sub/**/*.go", "/ws", "sub/**/*.go", ""},
		{"absolute workspace", "/ws/**/*.go", "/ws", "**/*.go", ""},
		{"absolute without workspace", "/ws/**/*.go", "", "", "未绑定设备工作区"},
		{"absolute outside", "/other/**/*.go", "/ws", "", "不在设备工作区"},
		{"NUL", "/ws/a\x00b", "/ws", "", "NUL"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := edgeGlobPattern(tt.pattern, tt.worksp)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("got %q, err %v; want %q", got, err, tt.want)
			}
		})
	}
}

// searchBackend builds an edge backend with a workspace and a canned ripgrep
// result. Optional stat behaviour is configured by the caller.
func searchBackend(stdout string, exitCode int) *fakeEdgeBackend {
	edge := newEdgeBackend("edge:a")
	edge.workspace = "/ws"
	edge.execFn = func(context.Context, execution.ExecRequest) (execution.ExecResult, error) {
		return execution.ExecResult{ExitCode: exitCode, Stdout: []byte(stdout)}, nil
	}
	return edge
}

func TestExecuteEdgeGlob(t *testing.T) {
	t.Run("happy path", func(t *testing.T) {
		edge := searchBackend("sub/a.go\x00sub/b.txt\x00", 0)
		args := map[string]any{"pattern": "**/*.go"}
		out, err := executeEdgeGlob(context.Background(), args, edge, nil)
		if err != nil {
			t.Fatalf("executeEdgeGlob: %v", err)
		}
		if got := out.(string); got != "sub/a.go" {
			t.Fatalf("output = %q", got)
		}
		req := edge.lastExec(t)
		if want := "rg --files --null --no-config -- '.'"; req.Command != want {
			t.Fatalf("command = %q, want %q", req.Command, want)
		}
		if _, mutated := args["path"]; mutated {
			t.Fatalf("caller args must not be mutated: %v", args)
		}
	})

	t.Run("explicit directory path", func(t *testing.T) {
		edge := searchBackend("sub/a.go\x00", 0)
		edge.statFn = func(_ context.Context, p string) (execution.FileInfo, error) {
			return execution.FileInfo{Path: p, IsDir: true}, nil
		}
		out, err := executeEdgeGlob(context.Background(), map[string]any{
			"pattern": "**/*.go", "path": "sub",
		}, edge, nil)
		if err != nil {
			t.Fatalf("executeEdgeGlob: %v", err)
		}
		if got := out.(string); got != "sub/a.go" {
			t.Fatalf("output = %q", got)
		}
		if req := edge.lastExec(t); !strings.Contains(req.Command, "-- 'sub'") {
			t.Fatalf("command = %q", req.Command)
		}
		// The device is stat'ed with the workspace-relative path.
		if stats := edge.statCalls(); len(stats) != 1 || stats[0] != "sub" {
			t.Fatalf("stat calls = %v, want [sub]", stats)
		}
	})

	t.Run("explicit file path", func(t *testing.T) {
		edge := searchBackend("a.txt\x00", 0)
		edge.statFn = func(_ context.Context, p string) (execution.FileInfo, error) {
			return execution.FileInfo{Path: p}, nil
		}
		out, err := executeEdgeGlob(context.Background(), map[string]any{
			"pattern": "*.txt", "path": "a.txt",
		}, edge, nil)
		if err != nil {
			t.Fatalf("executeEdgeGlob: %v", err)
		}
		if got := out.(string); got != "a.txt" {
			t.Fatalf("output = %q", got)
		}
	})

	t.Run("absolute pattern inside workspace", func(t *testing.T) {
		edge := searchBackend("sub/a.go\x00", 0)
		out, err := executeEdgeGlob(context.Background(), map[string]any{"pattern": "/ws/sub/**/*.go"}, edge, nil)
		if err != nil {
			t.Fatalf("executeEdgeGlob: %v", err)
		}
		if got := out.(string); got != "sub/a.go" {
			t.Fatalf("output = %q", got)
		}
	})

	t.Run("pattern required", func(t *testing.T) {
		_, err := executeEdgeGlob(context.Background(), map[string]any{}, searchBackend("", 0), nil)
		if err == nil || !strings.Contains(err.Error(), "pattern is required") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("missing explicit path", func(t *testing.T) {
		edge := searchBackend("", 0)
		edge.statFn = func(context.Context, string) (execution.FileInfo, error) {
			return execution.FileInfo{}, fs.ErrNotExist
		}
		notFound := func(err error) bool { return errors.Is(err, fs.ErrNotExist) }
		_, err := executeEdgeGlob(context.Background(), map[string]any{
			"pattern": "**/*.go", "path": "missing",
		}, edge, notFound)
		if err == nil || !strings.Contains(err.Error(), "path does not exist on the device") {
			t.Fatalf("err = %v", err)
		}
		if edge.execCount() != 0 {
			t.Fatalf("Stat must run before rg, exec = %d", edge.execCount())
		}
	})

	t.Run("stat error propagates", func(t *testing.T) {
		boom := errors.New("stat boom")
		edge := searchBackend("", 0)
		edge.statFn = func(context.Context, string) (execution.FileInfo, error) {
			return execution.FileInfo{}, boom
		}
		if _, err := executeEdgeGlob(context.Background(), map[string]any{
			"pattern": "**/*.go", "path": "sub",
		}, edge, nil); !errors.Is(err, boom) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("path escapes workspace", func(t *testing.T) {
		_, err := executeEdgeGlob(context.Background(), map[string]any{
			"pattern": "**/*.go", "path": "../x",
		}, searchBackend("", 0), nil)
		if err == nil || !strings.Contains(err.Error(), "越出设备工作区") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("empty result", func(t *testing.T) {
		out, err := executeEdgeGlob(context.Background(), map[string]any{
			"pattern": "**/*.go",
		}, searchBackend("", 1), nil)
		if err != nil {
			t.Fatalf("executeEdgeGlob: %v", err)
		}
		if got := out.(string); got != "" {
			t.Fatalf("output = %q, want empty", got)
		}
	})

	t.Run("rg failure", func(t *testing.T) {
		_, err := executeEdgeGlob(context.Background(), map[string]any{
			"pattern": "**/*.go",
		}, searchBackend("", 2), nil)
		if err == nil || !strings.Contains(err.Error(), "exit 2") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("too many files", func(t *testing.T) {
		stdout := strings.Repeat("a.go\x00", maxEdgeGlobMirrorFiles+1)
		_, err := executeEdgeGlob(context.Background(), map[string]any{
			"pattern": "**/*.go",
		}, searchBackend(stdout, 0), nil)
		if err == nil || !strings.Contains(err.Error(), "设备文件列表过大") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestExecuteEdgeGrep(t *testing.T) {
	t.Run("happy path count", func(t *testing.T) {
		edge := searchBackend("a.txt\x00", 0)
		edge.readFn = func(context.Context, string, int64, int) ([]byte, bool, error) {
			return []byte("hello\nworld hello\n"), false, nil
		}
		out, err := executeEdgeGrep(context.Background(), map[string]any{
			"pattern": "hello", "output_mode": "count",
		}, edge, nil)
		if err != nil {
			t.Fatalf("executeEdgeGrep: %v", err)
		}
		got := out.(string)
		if !strings.Contains(got, "a.txt:2") || !strings.Contains(got, "Found 2 total occurrences") {
			t.Fatalf("output = %q", got)
		}
	})

	t.Run("flags and explicit path", func(t *testing.T) {
		edge := searchBackend("sub/a.txt\x00", 0)
		edge.statFn = func(_ context.Context, p string) (execution.FileInfo, error) {
			return execution.FileInfo{Path: p, IsDir: true}, nil
		}
		edge.readFn = func(context.Context, string, int64, int) ([]byte, bool, error) {
			return []byte("HELLO\n"), false, nil
		}
		out, err := executeEdgeGrep(context.Background(), map[string]any{
			"pattern": "hello", "path": "sub", "-i": true, "multiline": true, "output_mode": "count",
		}, edge, nil)
		if err != nil {
			t.Fatalf("executeEdgeGrep: %v", err)
		}
		req := edge.lastExec(t)
		for _, want := range []string{"rg -l --null --no-config", " -i", " -U", "-e 'hello'", "-- 'sub'"} {
			if !strings.Contains(req.Command, want) {
				t.Fatalf("command = %q, want %q", req.Command, want)
			}
		}
		if !strings.Contains(out.(string), "sub/a.txt:1") {
			t.Fatalf("output = %q", out)
		}
	})

	t.Run("pattern required", func(t *testing.T) {
		_, err := executeEdgeGrep(context.Background(), map[string]any{}, searchBackend("", 0), nil)
		if err == nil || !strings.Contains(err.Error(), "pattern is required") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("path error", func(t *testing.T) {
		_, err := executeEdgeGrep(context.Background(), map[string]any{
			"pattern": "x", "path": "~/x",
		}, searchBackend("", 0), nil)
		if err == nil || !strings.Contains(err.Error(), "不支持 ~") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("missing explicit path", func(t *testing.T) {
		edge := searchBackend("", 0)
		edge.statFn = func(context.Context, string) (execution.FileInfo, error) {
			return execution.FileInfo{}, fs.ErrNotExist
		}
		notFound := func(err error) bool { return errors.Is(err, fs.ErrNotExist) }
		_, err := executeEdgeGrep(context.Background(), map[string]any{
			"pattern": "x", "path": "missing",
		}, edge, notFound)
		if err == nil || !strings.Contains(err.Error(), "path does not exist on the device") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("too many candidate files", func(t *testing.T) {
		edge := searchBackend("a.txt\x00b.txt\x00", 0)
		_, err := ExecuteEdgeGrepLimited(context.Background(), map[string]any{"pattern": "x"}, edge, 1, 1<<20)
		if err == nil || !strings.Contains(err.Error(), "匹配文件过多") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("mirror byte budget", func(t *testing.T) {
		edge := searchBackend("a.txt\x00", 0)
		edge.readFn = func(context.Context, string, int64, int) ([]byte, bool, error) {
			return []byte("hello"), false, nil
		}
		_, err := ExecuteEdgeGrepLimited(context.Background(), map[string]any{"pattern": "x"}, edge, 10, 3)
		if err == nil || !strings.Contains(err.Error(), "匹配文件总内容超过") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("unreadable candidate skipped", func(t *testing.T) {
		edge := searchBackend("a.txt\x00", 0)
		edge.readFn = func(context.Context, string, int64, int) ([]byte, bool, error) {
			return nil, false, errors.New("permission denied")
		}
		out, err := executeEdgeGrep(context.Background(), map[string]any{"pattern": "x"}, edge, nil)
		if err != nil {
			t.Fatalf("executeEdgeGrep: %v", err)
		}
		if got := out.(string); got != "" {
			t.Fatalf("output = %q, want empty", got)
		}
	})

	t.Run("context canceled", func(t *testing.T) {
		edge := searchBackend("a.txt\x00", 0)
		edge.readFn = func(context.Context, string, int64, int) ([]byte, bool, error) {
			return []byte("x"), false, nil
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := executeEdgeGrep(ctx, map[string]any{"pattern": "x"}, edge, nil); !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	})

	t.Run("rg failure", func(t *testing.T) {
		_, err := executeEdgeGrep(context.Background(), map[string]any{"pattern": "x"}, searchBackend("", 2), nil)
		if err == nil || !strings.Contains(err.Error(), "exit 2") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestReadEdgeSearchFile(t *testing.T) {
	t.Run("chunked read advances offset", func(t *testing.T) {
		edge := newEdgeBackend("edge:a")
		edge.readFn = func(_ context.Context, _ string, offset int64, _ int) ([]byte, bool, error) {
			if offset == 0 {
				return []byte("ab"), true, nil
			}
			return []byte("c"), false, nil
		}
		got, err := readEdgeSearchFile(context.Background(), edge, "a.txt", 100)
		if err != nil || string(got) != "abc" {
			t.Fatalf("got %q, err %v", got, err)
		}
		edge.mu.Lock()
		defer edge.mu.Unlock()
		if len(edge.reads) != 2 || edge.reads[0].offset != 0 || edge.reads[1].offset != 2 {
			t.Fatalf("reads = %+v", edge.reads)
		}
	})

	t.Run("budget exceeded", func(t *testing.T) {
		edge := newEdgeBackend("edge:a")
		edge.readFn = func(context.Context, string, int64, int) ([]byte, bool, error) {
			return []byte("abc"), false, nil
		}
		if _, err := readEdgeSearchFile(context.Background(), edge, "a.txt", 2); !errors.Is(err, errEdgeSearchTooLarge) {
			t.Fatalf("err = %v, want errEdgeSearchTooLarge", err)
		}
	})

	t.Run("read error", func(t *testing.T) {
		boom := errors.New("boom")
		edge := newEdgeBackend("edge:a")
		edge.readFn = func(context.Context, string, int64, int) ([]byte, bool, error) {
			return nil, false, boom
		}
		if _, err := readEdgeSearchFile(context.Background(), edge, "a.txt", 10); !errors.Is(err, boom) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("canceled context", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := readEdgeSearchFile(ctx, newEdgeBackend("edge:a"), "a.txt", 10); !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("empty chunk terminates", func(t *testing.T) {
		edge := newEdgeBackend("edge:a")
		edge.readFn = func(context.Context, string, int64, int) ([]byte, bool, error) {
			return nil, true, nil
		}
		got, err := readEdgeSearchFile(context.Background(), edge, "a.txt", 10)
		if err != nil || len(got) != 0 {
			t.Fatalf("got %q, err %v", got, err)
		}
	})
}

func TestEnsureMirrorSearchRoot(t *testing.T) {
	ctx := context.Background()

	t.Run("no explicit path", func(t *testing.T) {
		if err := ensureMirrorSearchRoot(ctx, newEdgeBackend("edge:a"), t.TempDir(), ".", false, nil); err != nil {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("creates directory", func(t *testing.T) {
		root := t.TempDir()
		edge := newEdgeBackend("edge:a")
		edge.statFn = func(_ context.Context, p string) (execution.FileInfo, error) {
			return execution.FileInfo{Path: p, IsDir: true}, nil
		}
		if err := ensureMirrorSearchRoot(ctx, edge, root, "sub", true, nil); err != nil {
			t.Fatalf("err = %v", err)
		}
		info, err := os.Stat(filepath.Join(root, "sub"))
		if err != nil || !info.IsDir() {
			t.Fatalf("mirror dir missing: %v", err)
		}
	})

	t.Run("creates empty file", func(t *testing.T) {
		root := t.TempDir()
		edge := newEdgeBackend("edge:a")
		edge.statFn = func(_ context.Context, p string) (execution.FileInfo, error) {
			return execution.FileInfo{Path: p}, nil
		}
		if err := ensureMirrorSearchRoot(ctx, edge, root, "sub/a.txt", true, nil); err != nil {
			t.Fatalf("err = %v", err)
		}
		info, err := os.Stat(filepath.Join(root, "sub", "a.txt"))
		if err != nil || info.IsDir() || info.Size() != 0 {
			t.Fatalf("mirror file = %+v, err %v", info, err)
		}
	})

	t.Run("does not truncate existing mirror file", func(t *testing.T) {
		root := t.TempDir()
		dest := filepath.Join(root, "a.txt")
		if err := os.WriteFile(dest, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		edge := newEdgeBackend("edge:a")
		edge.statFn = func(_ context.Context, p string) (execution.FileInfo, error) {
			return execution.FileInfo{Path: p}, nil
		}
		if err := ensureMirrorSearchRoot(ctx, edge, root, "a.txt", true, nil); err != nil {
			t.Fatalf("err = %v", err)
		}
		data, err := os.ReadFile(dest) //nolint:gosec // test fixture path is controlled
		if err != nil || string(data) != "keep" {
			t.Fatalf("content = %q, err %v; want keep", data, err)
		}
	})

	t.Run("missing path", func(t *testing.T) {
		edge := newEdgeBackend("edge:a")
		edge.statFn = func(context.Context, string) (execution.FileInfo, error) {
			return execution.FileInfo{}, fs.ErrNotExist
		}
		notFound := func(err error) bool { return errors.Is(err, fs.ErrNotExist) }
		err := ensureMirrorSearchRoot(ctx, edge, t.TempDir(), "missing", true, notFound)
		if err == nil || !strings.Contains(err.Error(), "path does not exist on the device") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("stat error", func(t *testing.T) {
		boom := errors.New("stat boom")
		edge := newEdgeBackend("edge:a")
		edge.statFn = func(context.Context, string) (execution.FileInfo, error) {
			return execution.FileInfo{}, boom
		}
		if err := ensureMirrorSearchRoot(ctx, edge, t.TempDir(), "x", true, nil); !errors.Is(err, boom) {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestWriteMirrorFile(t *testing.T) {
	root := t.TempDir()
	if err := writeMirrorFile(root, "a/b/c.txt", []byte("data")); err != nil {
		t.Fatalf("writeMirrorFile: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(root, "a", "b", "c.txt")) //nolint:gosec // test fixture path is controlled
	if err != nil || string(data) != "data" {
		t.Fatalf("content = %q, err %v", data, err)
	}

	// A regular file used as the mirror root makes MkdirAll fail.
	fileRoot := filepath.Join(t.TempDir(), "root")
	if err := os.WriteFile(fileRoot, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeMirrorFile(fileRoot, "a.txt", nil); err == nil {
		t.Fatal("writeMirrorFile under a file root should fail")
	}
}

func TestSearchBoolArg(t *testing.T) {
	tests := []struct {
		name string
		v    any
		want bool
	}{
		{"true", true, true},
		{"false", false, false},
		{"string true", "true", true},
		{"string TRUE", "TRUE", true},
		{"string false", "false", false},
		{"number", 1, false},
		{"nil", nil, false},
	}
	for _, tt := range tests {
		if got := searchBoolArg(map[string]any{"k": tt.v}, "k"); got != tt.want {
			t.Errorf("%s: searchBoolArg = %v, want %v", tt.name, got, tt.want)
		}
	}
	if searchBoolArg(nil, "k") {
		t.Error("nil args should be false")
	}
}

func TestEdgeWorkspace(t *testing.T) {
	edge := newEdgeBackend("edge:a")
	edge.workspace = "  /ws  "
	if got := edgeWorkspace(edge); got != "/ws" {
		t.Fatalf("edgeWorkspace = %q", got)
	}
	if got := edgeWorkspace(&fakeBackend{id: "edge"}); got != "" {
		t.Fatalf("backend without Workspace = %q, want empty", got)
	}
}

func TestCloneSearchArgs(t *testing.T) {
	original := map[string]any{"pattern": "x"}
	clone := cloneSearchArgs(original)
	clone["path"] = "sub"
	if _, ok := original["path"]; ok {
		t.Fatal("cloneSearchArgs must not share the map")
	}
	if clone["pattern"] != "x" {
		t.Fatalf("clone lost original values: %v", clone)
	}
}

func TestSearchTempDisplayAndRewrite(t *testing.T) {
	if got := searchTempDisplay(""); got != "." {
		t.Fatalf("searchTempDisplay(\"\") = %q", got)
	}
	if got := searchTempDisplay("  /ws "); got != "/ws" {
		t.Fatalf("searchTempDisplay = %q", got)
	}
	if got := rewriteSearchTempValue("/tmp/mirror/a.go", "/tmp/mirror", "/ws"); got != "/ws/a.go" {
		t.Fatalf("rewriteSearchTempValue = %v", got)
	}
	err := rewriteSearchTempError(errors.New("bad /tmp/mirror/a.go"), "/tmp/mirror", "")
	if err == nil || err.Error() != "bad ./a.go" {
		t.Fatalf("rewriteSearchTempError = %v", err)
	}
}
