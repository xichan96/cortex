package execution

import (
	"context"
	"errors"
	"io/fs"
	"strings"
	"testing"
	"time"
)

// fakeEdgeRemote records requests and returns canned responses.
type fakeEdgeRemote struct {
	execReq  *EdgeExecRequest
	readReq  *EdgeFSReadRequest
	writeReq *EdgeFSWriteRequest
	listReq  *EdgeFSListRequest
	statReq  *EdgeFSStatRequest

	execRes  *EdgeExecResult
	readRes  *EdgeFSReadResult
	writeRes *EdgeFSWriteResult
	listRes  *EdgeFSListResult
	statRes  *EdgeFSStatResult
	device   *EdgeAgentDevice
	online   bool

	execErr, readErr, writeErr, listErr, statErr, describeErr error

	describes int
	execCalls int
}

func (f *fakeEdgeRemote) Exec(_ context.Context, req *EdgeExecRequest) (*EdgeExecResult, error) {
	f.execReq = req
	f.execCalls++
	if f.execErr != nil {
		return nil, f.execErr
	}
	if f.execRes != nil {
		return f.execRes, nil
	}
	return &EdgeExecResult{OK: true, ExitCode: 0}, nil
}

func (f *fakeEdgeRemote) Read(_ context.Context, req *EdgeFSReadRequest) (*EdgeFSReadResult, error) {
	f.readReq = req
	if f.readErr != nil {
		return nil, f.readErr
	}
	if f.readRes != nil {
		return f.readRes, nil
	}
	return &EdgeFSReadResult{OK: true, Path: req.Path, Content: "", EOF: true}, nil
}

func (f *fakeEdgeRemote) Write(_ context.Context, req *EdgeFSWriteRequest) (*EdgeFSWriteResult, error) {
	f.writeReq = req
	if f.writeErr != nil {
		return nil, f.writeErr
	}
	if f.writeRes != nil {
		return f.writeRes, nil
	}
	return &EdgeFSWriteResult{OK: true, Path: req.Path}, nil
}

func (f *fakeEdgeRemote) List(_ context.Context, req *EdgeFSListRequest) (*EdgeFSListResult, error) {
	f.listReq = req
	if f.listErr != nil {
		return nil, f.listErr
	}
	if f.listRes != nil {
		return f.listRes, nil
	}
	return &EdgeFSListResult{OK: true, Path: req.Path}, nil
}

func (f *fakeEdgeRemote) Stat(_ context.Context, req *EdgeFSStatRequest) (*EdgeFSStatResult, error) {
	f.statReq = req
	if f.statErr != nil {
		return nil, f.statErr
	}
	if f.statRes != nil {
		return f.statRes, nil
	}
	return &EdgeFSStatResult{OK: true, Path: req.Path}, nil
}

func (f *fakeEdgeRemote) Online(string) bool { return f.online }

func (f *fakeEdgeRemote) Describe(_ context.Context, deviceID string) (*EdgeAgentDevice, error) {
	f.describes++
	if f.describeErr != nil {
		return nil, f.describeErr
	}
	if f.device != nil {
		return f.device, nil
	}
	return &EdgeAgentDevice{ID: deviceID, OS: "linux", Arch: "amd64", Online: true}, nil
}

func newTestEdge(t *testing.T, remote *fakeEdgeRemote, tweaks ...func(*EdgeOptions)) *EdgeBackend {
	t.Helper()
	opts := EdgeOptions{
		Remote:    remote,
		DeviceID:  "dev1",
		UserID:    "u1",
		SessionID: "s1",
		Workspace: "/work",
		Alias:     "build",
	}
	for _, tweak := range tweaks {
		tweak(&opts)
	}
	b, err := NewEdgeBackend(opts)
	if err != nil {
		t.Fatalf("NewEdgeBackend: %v", err)
	}
	return b
}

func TestEdgeBackendIdentity(t *testing.T) {
	b := newTestEdge(t, &fakeEdgeRemote{})
	if b.ID() != "edge:dev1" {
		t.Fatalf("ID = %q", b.ID())
	}
	if b.Kind() != KindEdge {
		t.Fatalf("Kind = %q", b.Kind())
	}
	if _, err := NewEdgeBackend(EdgeOptions{DeviceID: "dev1"}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("missing remote err = %v", err)
	}
	if _, err := NewEdgeBackend(EdgeOptions{Remote: &fakeEdgeRemote{}}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("missing device err = %v", err)
	}
}

func TestEdgeBackendExecMapsRequestAndResult(t *testing.T) {
	remote := &fakeEdgeRemote{execRes: &EdgeExecResult{
		OK: true, ExitCode: 0, Stdout: "out\n", Stderr: "err\n",
		DurationMS: 42, Truncated: true, RunID: "run-9",
	}}
	b := newTestEdge(t, remote)
	res, err := b.Exec(context.Background(), ExecRequest{
		Mode:           ExecShell,
		Command:        "echo hi",
		Timeout:        1500 * time.Millisecond,
		MaxOutputBytes: 1234,
		RunID:          "call-1",
	})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	req := remote.execReq
	if req.DeviceID != "dev1" || req.UserID != "u1" || req.SessionID != "s1" {
		t.Fatalf("identity = %+v", req)
	}
	if req.Command != "echo hi" || req.Cwd != "/work" {
		t.Fatalf("command/cwd = %+v", req)
	}
	if req.TimeoutMS != 1500 || req.MaxOutputBytes != 1234 {
		t.Fatalf("timeout/output = %+v", req)
	}
	if res.BackendID != "edge:dev1" || res.RunID != "run-9" || res.ExitCode != 0 {
		t.Fatalf("result = %+v", res)
	}
	if string(res.Stdout) != "out\n" || string(res.Stderr) != "err\n" {
		t.Fatalf("streams = %q/%q", res.Stdout, res.Stderr)
	}
	if res.Duration != 42*time.Millisecond || !res.Truncated {
		t.Fatalf("duration/truncated = %v/%v", res.Duration, res.Truncated)
	}
}

func TestEdgeBackendExecHonorsDirAndZeroTimeout(t *testing.T) {
	remote := &fakeEdgeRemote{}
	b := newTestEdge(t, remote)
	if _, err := b.Exec(context.Background(), ExecRequest{
		Mode: ExecShell, Command: "pwd", Dir: "/tmp/other",
	}); err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if remote.execReq.Cwd != "/tmp/other" {
		t.Fatalf("cwd = %q", remote.execReq.Cwd)
	}
	if remote.execReq.TimeoutMS != 0 {
		t.Fatalf("timeout = %d, want 0 (daemon default)", remote.execReq.TimeoutMS)
	}
}

// TestEdgeBackendResolvesRelativePathsAgainstWorkspace pins the edge-side
// workspace semantics: the daemon resolves relative paths against its own cwd,
// not the session workspace, so EdgeBackend must join them before sending.
// Caller-facing values keep the original path.
func TestEdgeBackendResolvesRelativePathsAgainstWorkspace(t *testing.T) {
	remote := &fakeEdgeRemote{
		statRes: &EdgeFSStatResult{OK: true, Path: "/work/notes/a.txt", Size: 3},
		listRes: &EdgeFSListResult{OK: true, Path: "/work/notes"},
	}
	b := newTestEdge(t, remote) // Workspace: /work
	ctx := context.Background()

	if _, _, err := b.ReadFile(ctx, "notes/a.txt", 0, 0); err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if remote.readReq.Path != "/work/notes/a.txt" {
		t.Fatalf("read path = %q", remote.readReq.Path)
	}

	if err := b.WriteFile(ctx, "notes/a.txt", []byte("x"), 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if remote.writeReq.Path != "/work/notes/a.txt" {
		t.Fatalf("write path = %q", remote.writeReq.Path)
	}

	info, err := b.Stat(ctx, "notes/a.txt")
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if remote.statReq.Path != "/work/notes/a.txt" {
		t.Fatalf("stat path = %q", remote.statReq.Path)
	}
	// The normalized path is internal: callers still see what they asked for.
	if info.Path != "notes/a.txt" || info.Name != "a.txt" {
		t.Fatalf("info = %+v", info)
	}

	if _, err := b.List(ctx, "notes"); err != nil {
		t.Fatalf("List: %v", err)
	}
	if remote.listReq.Path != "/work/notes" {
		t.Fatalf("list path = %q", remote.listReq.Path)
	}

	if _, err := b.Exec(ctx, ExecRequest{Mode: ExecShell, Command: "pwd", Dir: "notes"}); err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if remote.execReq.Cwd != "/work/notes" {
		t.Fatalf("cwd = %q", remote.execReq.Cwd)
	}
}

func TestEdgeBackendPathResolutionSpecialCases(t *testing.T) {
	ctx := context.Background()
	remote := &fakeEdgeRemote{}
	b := newTestEdge(t, remote) // Workspace: /work

	// Absolute paths and ~ paths are sent verbatim.
	if _, _, err := b.ReadFile(ctx, "/srv/abs.txt", 0, 0); err != nil {
		t.Fatalf("ReadFile absolute: %v", err)
	}
	if remote.readReq.Path != "/srv/abs.txt" {
		t.Fatalf("absolute read path = %q", remote.readReq.Path)
	}
	if _, _, err := b.ReadFile(ctx, "~/notes.txt", 0, 0); err != nil {
		t.Fatalf("ReadFile tilde: %v", err)
	}
	if remote.readReq.Path != "~/notes.txt" {
		t.Fatalf("tilde read path = %q", remote.readReq.Path)
	}

	// Exec Dir: relative joins, absolute/~ pass through, empty falls back to
	// the workspace (existing behaviour).
	cases := map[string]string{
		"sub":    "/work/sub",
		"/abs":   "/abs",
		"~/proj": "~/proj",
		"":       "/work",
	}
	for dir, want := range cases {
		if _, err := b.Exec(ctx, ExecRequest{Mode: ExecShell, Command: "pwd", Dir: dir}); err != nil {
			t.Fatalf("Exec(%q): %v", dir, err)
		}
		if remote.execReq.Cwd != want {
			t.Fatalf("Exec(%q) cwd = %q, want %q", dir, remote.execReq.Cwd, want)
		}
	}

	// Empty workspace: relative paths are left to the device.
	noWS := newTestEdge(t, remote, func(o *EdgeOptions) { o.Workspace = "" })
	if _, _, err := noWS.ReadFile(ctx, "rel/a.txt", 0, 0); err != nil {
		t.Fatalf("ReadFile without workspace: %v", err)
	}
	if remote.readReq.Path != "rel/a.txt" {
		t.Fatalf("no-workspace read path = %q", remote.readReq.Path)
	}
	if err := noWS.WriteFile(ctx, "rel/a.txt", []byte("x"), 0); err != nil {
		t.Fatalf("WriteFile without workspace: %v", err)
	}
	if remote.writeReq.Path != "rel/a.txt" {
		t.Fatalf("no-workspace write path = %q", remote.writeReq.Path)
	}

	// Errors report the caller's original path, not the joined target.
	remote.readErr = errors.New("boom")
	_, _, err := b.ReadFile(ctx, "rel/a.txt", 0, 0)
	if err == nil || !strings.Contains(err.Error(), `"rel/a.txt"`) ||
		strings.Contains(err.Error(), "/work/rel/a.txt") {
		t.Fatalf("err = %v, want original path only", err)
	}
}

func TestEdgeBackendRejectsArgvEnvAndStdin(t *testing.T) {
	cases := map[string]ExecRequest{
		"argv":  {Mode: ExecArgv, Argv: []string{"echo", "hi"}},
		"env":   {Mode: ExecShell, Command: "env", Env: map[string]string{"A": "B"}},
		"stdin": {Mode: ExecShell, Command: "cat", Stdin: []byte("x")},
	}
	for name, req := range cases {
		t.Run(name, func(t *testing.T) {
			remote := &fakeEdgeRemote{}
			b := newTestEdge(t, remote)
			if _, err := b.Exec(context.Background(), req); !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("err = %v, want ErrInvalidRequest", err)
			}
			if remote.execCalls != 0 {
				t.Fatalf("remote called %d times", remote.execCalls)
			}
		})
	}
}

func TestEdgeBackendExecFailures(t *testing.T) {
	t.Run("remote error", func(t *testing.T) {
		remote := &fakeEdgeRemote{execErr: errors.New("device offline")}
		b := newTestEdge(t, remote)
		if _, err := b.Exec(context.Background(), ExecRequest{Mode: ExecShell, Command: "ls"}); err == nil ||
			!strings.Contains(err.Error(), "device offline") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("non-zero exit is a normal result", func(t *testing.T) {
		// EdgeExecResult.OK == (ExitCode == 0): grep with no match / a failing
		// test is OK=false but must not become a Go error.
		remote := &fakeEdgeRemote{execRes: &EdgeExecResult{
			OK: false, ExitCode: 2, Stderr: "no match", DurationMS: 3,
		}}
		b := newTestEdge(t, remote)
		res, err := b.Exec(context.Background(), ExecRequest{Mode: ExecShell, Command: "grep x"})
		if err != nil {
			t.Fatalf("non-zero exit must not be an error: %v", err)
		}
		if res.ExitCode != 2 || string(res.Stderr) != "no match" || res.Duration != 3*time.Millisecond {
			t.Fatalf("result not preserved: %+v", res)
		}
	})
}

func TestEdgeBackendReadMapping(t *testing.T) {
	remote := &fakeEdgeRemote{readRes: &EdgeFSReadResult{
		OK: true, Content: "hello", EOF: false,
	}}
	b := newTestEdge(t, remote)
	data, more, err := b.ReadFile(context.Background(), "notes/a.txt", 3, 5)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(data) != "hello" || !more {
		t.Fatalf("data/more = %q/%v", data, more)
	}
	if remote.readReq.Offset != 3 || remote.readReq.Limit != 5 || remote.readReq.Path != "/work/notes/a.txt" {
		t.Fatalf("request = %+v", remote.readReq)
	}

	// Non-positive limit uses the backend default.
	if _, _, err := b.ReadFile(context.Background(), "x", 0, 0); err != nil {
		t.Fatalf("ReadFile default limit: %v", err)
	}
	if remote.readReq.Limit != int64(DefaultEdgeMaxReadBytes) {
		t.Fatalf("limit = %d, want %d", remote.readReq.Limit, DefaultEdgeMaxReadBytes)
	}

	// A caller-supplied limit is capped to the backend maximum as well.
	if _, _, err := b.ReadFile(context.Background(), "x", 0, int(DefaultEdgeMaxReadBytes)*2); err != nil {
		t.Fatalf("ReadFile capped limit: %v", err)
	}
	if remote.readReq.Limit != int64(DefaultEdgeMaxReadBytes) {
		t.Fatalf("capped limit = %d, want %d", remote.readReq.Limit, DefaultEdgeMaxReadBytes)
	}

	if _, _, err := b.ReadFile(context.Background(), "x", -1, 1); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("negative offset err = %v", err)
	}
}

func TestEdgeBackendReadLimitIsConfigurable(t *testing.T) {
	remote := &fakeEdgeRemote{}
	b := newTestEdge(t, remote, func(o *EdgeOptions) { o.MaxReadBytes = 1024 })
	if b.MaxReadBytes() != 1024 {
		t.Fatalf("MaxReadBytes = %d, want 1024", b.MaxReadBytes())
	}
	if _, _, err := b.ReadFile(context.Background(), "x", 0, 0); err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if remote.readReq.Limit != 1024 {
		t.Fatalf("default limit = %d, want 1024", remote.readReq.Limit)
	}
	if _, _, err := b.ReadFile(context.Background(), "x", 0, 1<<20); err != nil {
		t.Fatalf("ReadFile capped: %v", err)
	}
	if remote.readReq.Limit != 1024 {
		t.Fatalf("capped limit = %d, want 1024", remote.readReq.Limit)
	}
}

func TestEdgeBackendReadRejectsBinaryAndPropagatesErrors(t *testing.T) {
	remote := &fakeEdgeRemote{readRes: &EdgeFSReadResult{OK: true, Binary: true, EOF: true}}
	b := newTestEdge(t, remote)
	if _, _, err := b.ReadFile(context.Background(), "bin", 0, 0); err == nil ||
		!strings.Contains(err.Error(), "binary") {
		t.Fatalf("binary err = %v", err)
	}

	remote.readErr = errors.New("path escapes allowed roots")
	if _, _, err := b.ReadFile(context.Background(), "x", 0, 0); err == nil ||
		!strings.Contains(err.Error(), "path escapes allowed roots") {
		t.Fatalf("remote err = %v", err)
	}

	remote.readErr = nil
	remote.readRes = &EdgeFSReadResult{OK: false}
	if _, _, err := b.ReadFile(context.Background(), "x", 0, 0); err == nil {
		t.Fatal("expected error for !OK")
	}
}

func TestEdgeBackendWriteMapping(t *testing.T) {
	remote := &fakeEdgeRemote{}
	b := newTestEdge(t, remote)
	if err := b.WriteFile(context.Background(), "a/b.txt", []byte("content"), 123); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	req := remote.writeReq
	if req.Path != "/work/a/b.txt" || req.Content != "content" || req.BaseMtime != 123 || !req.Mkdirs {
		t.Fatalf("request = %+v", req)
	}
	if req.DeviceID != "dev1" || req.UserID != "u1" || req.SessionID != "s1" {
		t.Fatalf("identity = %+v", req)
	}

	remote.writeErr = errors.New("write conflict")
	if err := b.WriteFile(context.Background(), "a/b.txt", nil, 1); err == nil ||
		!strings.Contains(err.Error(), "write conflict") {
		t.Fatalf("err = %v", err)
	}

	// Oversized content is rejected before reaching the device.
	tooLarge := make([]byte, DefaultMaxWriteBytes+1)
	if err := b.WriteFile(context.Background(), "a/b.txt", tooLarge, 0); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("oversized write err = %v, want ErrTooLarge", err)
	}
}

func TestEdgeBackendStatAndListMapping(t *testing.T) {
	remote := &fakeEdgeRemote{
		statRes: &EdgeFSStatResult{
			OK: true, Path: "/work/a.txt", Size: 9, Mtime: 1700,
			Mode: uint32(fs.FileMode(0o644)), Dir: false, Symlink: true,
		},
		listRes: &EdgeFSListResult{
			OK: true, Path: "/work",
			Entries: []EdgeFSEntry{
				{Name: "dir", Path: "/work/dir", Dir: true, Size: 0, Mtime: 10},
				{Name: "f", Path: "/work/f", Size: 3, Mtime: 20, Symlink: true},
			},
		},
	}
	b := newTestEdge(t, remote)

	info, err := b.Stat(context.Background(), "/work/a.txt")
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if info.Path != "/work/a.txt" || info.Name != "a.txt" || info.Size != 9 ||
		info.MTime != 1700 || info.Mode != fs.FileMode(0o644) || info.IsDir || !info.Symlink {
		t.Fatalf("info = %+v", info)
	}

	entries, err := b.List(context.Background(), "/work")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("entries = %+v", entries)
	}
	if entries[0].Path != "/work/dir" || !entries[0].IsDir || entries[0].Name != "dir" {
		t.Fatalf("dir entry = %+v", entries[0])
	}
	if entries[1].Path != "/work/f" || entries[1].Size != 3 || !entries[1].Symlink || entries[1].MTime != 20 {
		t.Fatalf("file entry = %+v", entries[1])
	}
}

func TestEdgeBackendCancelUnsupported(t *testing.T) {
	b := newTestEdge(t, &fakeEdgeRemote{})
	if err := b.Cancel(context.Background(), "run-1"); !errors.Is(err, ErrCancelUnsupported) {
		t.Fatalf("err = %v", err)
	}
}

func TestEdgeBackendManifestDeclaresDevice(t *testing.T) {
	remote := &fakeEdgeRemote{device: &EdgeAgentDevice{
		ID: "dev1", Name: "build-box", OS: "linux", Arch: "arm64",
		Capabilities: []string{"exec", "fs.read", "docker", "docker"},
	}}
	b := newTestEdge(t, remote)
	m, err := b.Manifest(context.Background())
	if err != nil {
		t.Fatalf("Manifest: %v", err)
	}
	if m.BackendID != "edge:dev1" || m.Kind != KindEdge || m.Name != "build-box" ||
		m.OS != "linux" || m.Arch != "arm64" {
		t.Fatalf("manifest = %+v", m)
	}
	if !m.Network || m.InstallPolicy != InstallPolicyAdmin {
		t.Fatalf("network/install = %v/%q", m.Network, m.InstallPolicy)
	}
	if len(m.WorkspaceRoots) != 1 || m.WorkspaceRoots[0] != "/work" {
		t.Fatalf("roots = %v", m.WorkspaceRoots)
	}
	if len(m.Capabilities) != 3 {
		t.Fatalf("capabilities = %+v", m.Capabilities)
	}
	for _, cap := range m.Capabilities {
		if !cap.Available || cap.Source != "declared" {
			t.Fatalf("capability = %+v", cap)
		}
	}
	if !strings.HasPrefix(m.Revision, "sha256:") {
		t.Fatalf("revision = %q", m.Revision)
	}
	if m.GeneratedAt.IsZero() {
		t.Fatal("generated_at is zero")
	}
}

func TestEdgeBackendManifestCacheTTLAndRevision(t *testing.T) {
	clock := time.Unix(1000, 0)
	remote := &fakeEdgeRemote{device: &EdgeAgentDevice{
		ID: "dev1", OS: "linux", Arch: "amd64", Capabilities: []string{"exec"},
	}}
	b := newTestEdge(t, remote, func(o *EdgeOptions) {
		o.TTL = time.Minute
		o.Now = func() time.Time { return clock }
	})

	first, err := b.Manifest(context.Background())
	if err != nil {
		t.Fatalf("Manifest: %v", err)
	}
	if remote.describes != 1 {
		t.Fatalf("describes = %d", remote.describes)
	}
	// Within TTL the cached manifest is returned without Describe.
	clock = clock.Add(30 * time.Second)
	second, err := b.Manifest(context.Background())
	if err != nil {
		t.Fatalf("Manifest cached: %v", err)
	}
	if remote.describes != 1 {
		t.Fatalf("Describe called inside TTL: %d", remote.describes)
	}
	if second.Revision != first.Revision {
		t.Fatalf("revision changed without capability change: %q/%q", first.Revision, second.Revision)
	}

	// After TTL it refreshes; a capability change changes the revision.
	clock = clock.Add(40 * time.Second)
	remote.device = &EdgeAgentDevice{
		ID: "dev1", OS: "linux", Arch: "amd64", Capabilities: []string{"exec", "docker"},
	}
	third, err := b.Manifest(context.Background())
	if err != nil {
		t.Fatalf("Manifest refresh: %v", err)
	}
	if remote.describes != 2 {
		t.Fatalf("Describe not called after TTL: %d", remote.describes)
	}
	if third.Revision == first.Revision {
		t.Fatalf("revision did not change with capabilities: %q", third.Revision)
	}
}

func TestEdgeBackendManifestFallsBackToStaleCache(t *testing.T) {
	clock := time.Unix(2000, 0)
	remote := &fakeEdgeRemote{device: &EdgeAgentDevice{
		ID: "dev1", OS: "linux", Arch: "amd64", Capabilities: []string{"exec"},
	}}
	b := newTestEdge(t, remote, func(o *EdgeOptions) {
		o.TTL = time.Minute
		o.Now = func() time.Time { return clock }
	})
	first, err := b.Manifest(context.Background())
	if err != nil {
		t.Fatalf("Manifest: %v", err)
	}

	clock = clock.Add(2 * time.Minute)
	remote.describeErr = errors.New("gateway unavailable")
	stale, err := b.Manifest(context.Background())
	if err != nil {
		t.Fatalf("stale cache should be returned: %v", err)
	}
	if stale.Revision != first.Revision {
		t.Fatalf("stale revision = %q, want %q", stale.Revision, first.Revision)
	}

	// Without a cache the error is surfaced.
	remote.describeErr = errors.New("gateway unavailable")
	fresh := newTestEdge(t, remote)
	if _, err := fresh.Manifest(context.Background()); err == nil ||
		!strings.Contains(err.Error(), "gateway unavailable") {
		t.Fatalf("err = %v", err)
	}
}
