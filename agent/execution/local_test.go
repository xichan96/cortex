package execution

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func newTestLocal(t *testing.T, tweaks ...func(*LocalOptions)) (*LocalBackend, string) {
	t.Helper()
	root := t.TempDir()
	opts := LocalOptions{
		Root:           root,
		DefaultTimeout: 10 * time.Second,
		MaxOutputBytes: 1 << 20,
		MaxReadBytes:   1 << 20,
		MaxWriteBytes:  1 << 20,
		Prober: NewProber(ProbeOptions{
			BackendID: LocalBackendID,
			Kind:      KindLocal,
			Roots:     []string{root},
			Network:   true,
			Commands:  []ProbeCommand{{Name: "jq"}},
			LookPath:  func(string) (string, error) { return "/fake/bin/jq", nil },
		}),
	}
	for _, tweak := range tweaks {
		tweak(&opts)
	}
	b, err := NewLocalBackend(opts)
	if err != nil {
		t.Fatalf("NewLocalBackend: %v", err)
	}
	return b, root
}

func requireShell(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell tests require a POSIX sh")
	}
}

func TestLocalBackendWriteReadStatList(t *testing.T) {
	b, root := newTestLocal(t)
	ctx := context.Background()

	if err := b.WriteFile(ctx, "notes/a.txt", []byte("hello world"), 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "notes", "a.txt")); err != nil {
		t.Fatalf("file not written: %v", err)
	}

	info, err := b.Stat(ctx, "notes/a.txt")
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if info.Name != "a.txt" || info.Size != int64(len("hello world")) || info.IsDir || info.MTime == 0 {
		t.Fatalf("unexpected stat: %+v", info)
	}

	data, truncated, err := b.ReadFile(ctx, "notes/a.txt", 0, 0)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(data) != "hello world" || truncated {
		t.Fatalf("ReadFile = %q truncated=%v", data, truncated)
	}

	entries, err := b.List(ctx, "")
	if err != nil {
		t.Fatalf("List root: %v", err)
	}
	if len(entries) != 1 || entries[0].Name != "notes" || !entries[0].IsDir {
		t.Fatalf("unexpected root listing: %+v", entries)
	}

	entries, err = b.List(ctx, "notes")
	if err != nil {
		t.Fatalf("List notes: %v", err)
	}
	if len(entries) != 1 || entries[0].Path != filepath.Join("notes", "a.txt") || entries[0].Name != "a.txt" {
		t.Fatalf("unexpected notes listing: %+v", entries)
	}
}

func TestLocalBackendReadOffsetsAndLimits(t *testing.T) {
	b, _ := newTestLocal(t)
	ctx := context.Background()
	if err := b.WriteFile(ctx, "data.txt", []byte("abcdefghij"), 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	data, truncated, err := b.ReadFile(ctx, "data.txt", 2, 3)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(data) != "cde" || !truncated {
		t.Fatalf("ReadFile = %q truncated=%v, want cde/true", data, truncated)
	}

	data, truncated, err = b.ReadFile(ctx, "data.txt", 8, 5)
	if err != nil {
		t.Fatalf("ReadFile tail: %v", err)
	}
	if string(data) != "ij" || truncated {
		t.Fatalf("ReadFile tail = %q truncated=%v, want ij/false", data, truncated)
	}

	data, truncated, err = b.ReadFile(ctx, "data.txt", 50, 5)
	if err != nil {
		t.Fatalf("ReadFile past EOF: %v", err)
	}
	if len(data) != 0 || truncated {
		t.Fatalf("ReadFile past EOF = %q truncated=%v", data, truncated)
	}

	limited, _ := newTestLocal(t, func(o *LocalOptions) { o.MaxReadBytes = 4 })
	if err := limited.WriteFile(ctx, "data.txt", []byte("abcdefghij"), 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	data, truncated, err = limited.ReadFile(ctx, "data.txt", 0, 0)
	if err != nil {
		t.Fatalf("ReadFile limited: %v", err)
	}
	if string(data) != "abcd" || !truncated {
		t.Fatalf("limited ReadFile = %q truncated=%v, want abcd/true", data, truncated)
	}
}

func TestLocalBackendReadFileReadsOnlyRequestedWindow(t *testing.T) {
	limited, root := newTestLocal(t, func(o *LocalOptions) { o.MaxReadBytes = 1024 })
	path := filepath.Join(root, "big.bin")
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	const size = 32 << 20
	if err := f.Truncate(size); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	data, more, err := limited.ReadFile(context.Background(), "big.bin", 0, 0)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if len(data) != 1024 || !more {
		t.Fatalf("read window = %d bytes more=%v, want 1024/true", len(data), more)
	}

	data, more, err = limited.ReadFile(context.Background(), "big.bin", size-10, 0)
	if err != nil {
		t.Fatalf("ReadFile tail: %v", err)
	}
	if len(data) != 10 || more {
		t.Fatalf("tail window = %d bytes more=%v, want 10/false", len(data), more)
	}
}

func TestLocalBackendRejectsPathEscapes(t *testing.T) {
	b, root := newTestLocal(t)
	ctx := context.Background()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("secret"), 0o644); err != nil {
		t.Fatalf("write outside file: %v", err)
	}

	cases := []struct {
		name string
		call func() error
	}{
		{"read lexical", func() error { _, _, err := b.ReadFile(ctx, "../outside.txt", 0, 0); return err }},
		{"write lexical", func() error { return b.WriteFile(ctx, "../escape.txt", []byte("x"), 0) }},
		{"stat lexical", func() error { _, err := b.Stat(ctx, "../../etc/passwd"); return err }},
		{"list lexical", func() error { _, err := b.List(ctx, ".."); return err }},
		{"read absolute", func() error { _, _, err := b.ReadFile(ctx, filepath.Join(outside, "secret.txt"), 0, 0); return err }},
	}
	for _, tc := range cases {
		if err := tc.call(); !errors.Is(err, ErrPathEscape) {
			t.Fatalf("%s: err = %v, want ErrPathEscape", tc.name, err)
		}
	}

	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, _, err := b.ReadFile(ctx, "link/secret.txt", 0, 0); !errors.Is(err, ErrPathEscape) {
		t.Fatalf("read via symlink: err = %v, want ErrPathEscape", err)
	}
	if err := b.WriteFile(ctx, "link/written.txt", []byte("x"), 0); !errors.Is(err, ErrPathEscape) {
		t.Fatalf("write via symlink: err = %v, want ErrPathEscape", err)
	}
	if _, err := b.List(ctx, "link"); !errors.Is(err, ErrPathEscape) {
		t.Fatalf("list via symlink: err = %v, want ErrPathEscape", err)
	}
	if _, err := os.Stat(filepath.Join(outside, "written.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("write escaped the root: %v", err)
	}
}

func TestLocalBackendExecShellMode(t *testing.T) {
	requireShell(t)
	b, _ := newTestLocal(t)
	res, err := b.Exec(context.Background(), ExecRequest{
		Mode:    ExecShell,
		Command: `printf '%s' shell-ok`,
		Dir:     "",
	})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if res.ExitCode != 0 || string(res.Stdout) != "shell-ok" || res.BackendID != LocalBackendID {
		t.Fatalf("unexpected result: %+v stdout=%q", res, res.Stdout)
	}
	if res.Duration <= 0 {
		t.Fatalf("duration not recorded: %+v", res)
	}
}

func TestLocalBackendExecShellPrefersBash(t *testing.T) {
	requireShell(t)
	if _, err := os.Stat("/bin/bash"); err != nil {
		t.Skip("/bin/bash not available on this host")
	}
	b, _ := newTestLocal(t)
	if b.shellPath != "/bin/bash" {
		t.Fatalf("shellPath = %q, want /bin/bash", b.shellPath)
	}
	// [[ ]] is a bash extension; dash would reject it. It proves the backend
	// uses bash rather than only recording the path.
	res, err := b.Exec(context.Background(), ExecRequest{
		Mode:    ExecShell,
		Command: `if [[ -n "x" ]]; then printf '%s' bash-ok; fi`,
	})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if res.ExitCode != 0 || string(res.Stdout) != "bash-ok" {
		t.Fatalf("bash syntax failed: exit=%d stdout=%q stderr=%q", res.ExitCode, res.Stdout, res.Stderr)
	}
}

func TestLocalBackendExecArgvMode(t *testing.T) {
	requireShell(t)
	b, _ := newTestLocal(t)
	res, err := b.Exec(context.Background(), ExecRequest{
		Mode: ExecArgv,
		Argv: []string{"/bin/sh", "-c", `printf '%s' argv-ok`},
		Dir:  ".",
	})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if res.ExitCode != 0 || string(res.Stdout) != "argv-ok" {
		t.Fatalf("unexpected result: %+v stdout=%q", res, res.Stdout)
	}
}

func TestLocalBackendExecValidation(t *testing.T) {
	requireShell(t)
	b, _ := newTestLocal(t)
	cases := []struct {
		name string
		req  ExecRequest
	}{
		{"missing mode", ExecRequest{Command: "true"}},
		{"shell with argv", ExecRequest{Mode: ExecShell, Command: "true", Argv: []string{"true"}}},
		{"argv with command", ExecRequest{Mode: ExecArgv, Command: "true", Argv: []string{"true"}}},
		{"empty argv", ExecRequest{Mode: ExecArgv}},
		{"empty shell", ExecRequest{Mode: ExecShell}},
		{"negative timeout", ExecRequest{Mode: ExecShell, Command: "true", Timeout: -time.Second}},
		{"nul command", ExecRequest{Mode: ExecShell, Command: "true\x00"}},
	}
	for _, tc := range cases {
		if _, err := b.Exec(context.Background(), tc.req); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("%s: err = %v, want ErrInvalidRequest", tc.name, err)
		}
	}
}

func parseEnvOutput(t *testing.T, out []byte) map[string]string {
	t.Helper()
	env := make(map[string]string)
	for _, line := range strings.Split(string(out), "\n") {
		if line == "" {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		env[k] = v
	}
	return env
}

// TestLocalBackendExecInheritsBashEnvironment documents that local commands see
// the same service environment the Bash tool exposes (proxy, Go and tooling
// variables), instead of a narrow allowlist.
func TestLocalBackendExecInheritsBashEnvironment(t *testing.T) {
	requireShell(t)
	want := map[string]string{
		"GOPROXY":       "https://proxy.example",
		"HTTP_PROXY":    "http://proxy.example:8080",
		"HTTPS_PROXY":   "http://proxy.example:8080",
		"NO_PROXY":      "localhost,127.0.0.1",
		"GOPATH":        "/tmp/dojo-gopath",
		"GOCACHE":       "/tmp/dojo-gocache",
		"SSH_AUTH_SOCK": "/tmp/dojo-agent.sock",
		"KUBECONFIG":    "/tmp/dojo-kubeconfig",
		"DOCKER_HOST":   "unix:///tmp/dojo-docker.sock",
	}
	for k, v := range want {
		t.Setenv(k, v)
	}
	b, _ := newTestLocal(t)
	res, err := b.Exec(context.Background(), ExecRequest{
		Mode: ExecArgv,
		Argv: []string{"/bin/sh", "-c", "env"},
	})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if res.ExitCode != 0 {
		t.Fatalf("exit = %d, stderr = %s", res.ExitCode, res.Stderr)
	}
	env := parseEnvOutput(t, res.Stdout)
	// Login profiles are gone, so these values can only come from inheritance.
	if env["PATH"] == "" {
		t.Fatalf("PATH was not inherited")
	}
	for k, v := range want {
		if env[k] != v {
			t.Fatalf("%s = %q, want %q", k, env[k], v)
		}
	}
}

func TestLocalBackendExecFiltersSecrets(t *testing.T) {
	requireShell(t)
	secrets := map[string]string{
		"DOJO_JWT_SECRET":       "a",
		"GITHUB_TOKEN":          "b",
		"DB_PASSWORD":           "c",
		"MY_PASSWD":             "d",
		"AWS_SECRET_ACCESS_KEY": "e",
		"SOME_API_KEY":          "f",
		"CUSTOM_PRIVATE_KEY":    "g",
		"DATABASE_URL":          "h",
		"REGISTRY_PASS":         "i",
		"FEISHU_WEBHOOK_URL":    "j",
		"CUSTOM_DSN":            "k",
	}
	for k, v := range secrets {
		t.Setenv(k, v)
	}
	b, _ := newTestLocal(t)
	res, err := b.Exec(context.Background(), ExecRequest{
		Mode: ExecArgv,
		Argv: []string{"/bin/sh", "-c", "env"},
		Env: map[string]string{
			"REQUEST_TOKEN": "leak",
			"VISIBLE_VAR":   "ok",
		},
	})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	env := parseEnvOutput(t, res.Stdout)
	for k := range secrets {
		if _, ok := env[k]; ok {
			t.Fatalf("secret %s leaked into the environment", k)
		}
	}
	if _, ok := env["REQUEST_TOKEN"]; ok {
		t.Fatalf("request-scoped secret was not filtered")
	}
	if env["VISIBLE_VAR"] != "ok" {
		t.Fatalf("request-scoped variable missing: %q", env["VISIBLE_VAR"])
	}
}

func TestLocalBackendExecEnvAllowlist(t *testing.T) {
	requireShell(t)
	t.Setenv("ALLOWED_VAR", "yes")
	t.Setenv("OTHER_VAR", "no")
	b, _ := newTestLocal(t, func(o *LocalOptions) {
		o.EnvAllowlist = []string{"PATH", "ALLOWED_*"}
	})
	res, err := b.Exec(context.Background(), ExecRequest{
		Mode: ExecArgv,
		Argv: []string{"/bin/sh", "-c", "env"},
	})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	env := parseEnvOutput(t, res.Stdout)
	if env["ALLOWED_VAR"] != "yes" {
		t.Fatalf("allowlisted variable missing: %q", env["ALLOWED_VAR"])
	}
	if _, ok := env["OTHER_VAR"]; ok {
		t.Fatalf("non-allowlisted variable leaked")
	}
	if env["PATH"] == "" {
		t.Fatalf("PATH not allowlisted")
	}
}

func TestLocalBackendExecNoInheritEnv(t *testing.T) {
	requireShell(t)
	t.Setenv("INHERITED_VAR", "yes")
	b, _ := newTestLocal(t, func(o *LocalOptions) { o.NoInheritEnv = true })
	res, err := b.Exec(context.Background(), ExecRequest{
		Mode: ExecArgv,
		Argv: []string{"/bin/sh", "-c", "env"},
		Env:  map[string]string{"EXPLICIT_VAR": "ok"},
	})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	env := parseEnvOutput(t, res.Stdout)
	if _, ok := env["INHERITED_VAR"]; ok {
		t.Fatalf("inherited variable leaked with NoInheritEnv")
	}
	if env["EXPLICIT_VAR"] != "ok" {
		t.Fatalf("explicit variable missing")
	}
}

func TestLocalBackendExecTimeout(t *testing.T) {
	requireShell(t)
	b, _ := newTestLocal(t)
	res, err := b.Exec(context.Background(), ExecRequest{
		Mode:    ExecShell,
		Command: "sleep 2",
		Timeout: 200 * time.Millisecond,
	})
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("err = %v, want ErrTimeout", err)
	}
	if res.ExitCode != -1 {
		t.Fatalf("exit code = %d, want -1", res.ExitCode)
	}
}

func TestLocalBackendExecOutputLimit(t *testing.T) {
	requireShell(t)
	b, _ := newTestLocal(t)
	res, err := b.Exec(context.Background(), ExecRequest{
		Mode:           ExecShell,
		Command:        "i=0; while [ $i -lt 5000 ]; do printf x; i=$((i+1)); done",
		MaxOutputBytes: 100,
	})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if !res.Truncated {
		t.Fatalf("output not marked truncated")
	}
	if len(res.Stdout) > 100 {
		t.Fatalf("stdout = %d bytes, want <= 100", len(res.Stdout))
	}
}

func TestLocalBackendWriteConflictAndLimit(t *testing.T) {
	b, _ := newTestLocal(t)
	ctx := context.Background()
	if err := b.WriteFile(ctx, "f.txt", []byte("one"), 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	info, err := b.Stat(ctx, "f.txt")
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if err := b.WriteFile(ctx, "f.txt", []byte("two"), info.MTime); err != nil {
		t.Fatalf("WriteFile with current mtime: %v", err)
	}
	if err := b.WriteFile(ctx, "f.txt", []byte("three"), info.MTime+100000); !errors.Is(err, ErrWriteConflict) {
		t.Fatalf("stale mtime: err = %v, want ErrWriteConflict", err)
	}
	if err := b.WriteFile(ctx, "missing.txt", []byte("x"), info.MTime); !errors.Is(err, ErrWriteConflict) {
		t.Fatalf("missing file with base mtime: err = %v, want ErrWriteConflict", err)
	}

	limited, _ := newTestLocal(t, func(o *LocalOptions) { o.MaxWriteBytes = 4 })
	if err := limited.WriteFile(ctx, "big.txt", []byte("12345"), 0); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("oversized write: err = %v, want ErrTooLarge", err)
	}
}

func TestLocalBackendCancelUnsupported(t *testing.T) {
	b, _ := newTestLocal(t)
	if err := b.Cancel(context.Background(), "run-1"); !errors.Is(err, ErrCancelUnsupported) {
		t.Fatalf("Cancel err = %v, want ErrCancelUnsupported", err)
	}
}

func TestLocalBackendManifest(t *testing.T) {
	b, root := newTestLocal(t)
	m, err := b.Manifest(context.Background())
	if err != nil {
		t.Fatalf("Manifest: %v", err)
	}
	if m.BackendID != LocalBackendID || m.Kind != KindLocal {
		t.Fatalf("unexpected identity: %+v", m)
	}
	if len(m.WorkspaceRoots) != 1 || m.WorkspaceRoots[0] != root {
		t.Fatalf("roots = %v, want [%s]", m.WorkspaceRoots, root)
	}
	if m.OS == "" || m.Arch == "" || m.Revision == "" {
		t.Fatalf("manifest missing platform/revision: %+v", m)
	}
	if !m.Network {
		t.Fatalf("local manifest should report Network=true")
	}
	if c, ok := m.CapabilityByName("jq"); !ok || !c.Available || c.Path != "/fake/bin/jq" {
		t.Fatalf("unexpected jq capability: %+v", c)
	}
}

func TestLocalBackendDefaultProberNetwork(t *testing.T) {
	b, err := NewLocalBackend(LocalOptions{Root: t.TempDir()})
	if err != nil {
		t.Fatalf("NewLocalBackend: %v", err)
	}
	if !b.prober.network {
		t.Fatalf("default local prober should report Network=true")
	}
	offline, err := NewLocalBackend(LocalOptions{Root: t.TempDir(), NoNetwork: true})
	if err != nil {
		t.Fatalf("NewLocalBackend offline: %v", err)
	}
	if offline.prober.network {
		t.Fatalf("NoNetwork should be reported as Network=false")
	}
}

func TestLocalBackendRejectsEmptyRoot(t *testing.T) {
	if _, err := NewLocalBackend(LocalOptions{Root: strings.Repeat(" ", 3)}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("err = %v, want ErrInvalidRequest", err)
	}
}
