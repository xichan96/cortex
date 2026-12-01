package execution

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// DefaultEdgeManifestTTL is how long an edge device description is reused
// before Manifest asks the edge gateway again.
const DefaultEdgeManifestTTL = time.Minute

// DefaultEdgeMaxReadBytes caps one edge ReadFile. It matches cortex Read's
// 32MB whole-file limit: a remote file is mirrored locally before the tool
// formats its line window, so the edge cap must not be lower than the tool
// cap. LocalBackend keeps its tighter 8MB DefaultMaxReadBytes.
const DefaultEdgeMaxReadBytes = 32 << 20

// EdgeRemote is the minimal edge-agent surface EdgeBackend needs. It is
// declared here (rather than importing the agent package) so the execution
// package stays self-contained and the agent's EdgeExecutor satisfies it
// structurally without a dependency edge.
type EdgeRemote interface {
	Exec(ctx context.Context, req *EdgeExecRequest) (*EdgeExecResult, error)
	Read(ctx context.Context, req *EdgeFSReadRequest) (*EdgeFSReadResult, error)
	Write(ctx context.Context, req *EdgeFSWriteRequest) (*EdgeFSWriteResult, error)
	List(ctx context.Context, req *EdgeFSListRequest) (*EdgeFSListResult, error)
	Stat(ctx context.Context, req *EdgeFSStatRequest) (*EdgeFSStatResult, error)
	Online(deviceID string) bool
	Describe(ctx context.Context, deviceID string) (*EdgeAgentDevice, error)
}

// EdgeBackendID returns the canonical backend ID for a device.
func EdgeBackendID(deviceID string) BackendID {
	return BackendID("edge:" + deviceID)
}

// EdgeOptions configures an EdgeBackend.
type EdgeOptions struct {
	// Remote is the edge executor used for every operation. Required.
	Remote EdgeRemote
	// DeviceID is the target edge device. Required.
	DeviceID string
	// UserID and SessionID are forwarded for authorization and auditing.
	UserID    string
	SessionID string
	// Workspace is the default working directory and the backend's only
	// declared root. Empty means the edge daemon default.
	Workspace string
	// Alias is the session binding alias, used in diagnostics.
	Alias string
	// TTL controls how long a Describe result is reused. <= 0 uses
	// DefaultEdgeManifestTTL.
	TTL time.Duration
	// Now defaults to time.Now.
	Now func() time.Time
	// MaxReadBytes caps one ReadFile call. <= 0 uses DefaultEdgeMaxReadBytes.
	// It is independent of the local backend's limit because remote file tools
	// mirror the content before formatting it.
	MaxReadBytes int64
}

// EdgeBackend adapts the edge agent protocol to the execution plane. One
// instance is created per session (and per target device) because the edge
// protocol carries user/session identity on every call.
//
// Exec supports shell mode only: the edge protocol accepts a command string
// and the daemon runs it through a shell. Argv cannot be represented without
// changing its meaning, so it is rejected instead of being joined.
type EdgeBackend struct {
	remote       EdgeRemote
	id           BackendID
	deviceID     string
	userID       string
	sessionID    string
	workspace    string
	alias        string
	ttl          time.Duration
	now          func() time.Time
	maxReadBytes int64

	mu       sync.Mutex
	cached   Manifest
	cachedAt time.Time
}

var _ Backend = (*EdgeBackend)(nil)

// NewEdgeBackend validates opts and returns a backend for one device.
func NewEdgeBackend(opts EdgeOptions) (*EdgeBackend, error) {
	if opts.Remote == nil {
		return nil, fmt.Errorf("%w: edge remote is required", ErrInvalidRequest)
	}
	deviceID := strings.TrimSpace(opts.DeviceID)
	if deviceID == "" {
		return nil, fmt.Errorf("%w: edge device ID is required", ErrInvalidRequest)
	}
	if opts.TTL <= 0 {
		opts.TTL = DefaultEdgeManifestTTL
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.MaxReadBytes <= 0 {
		opts.MaxReadBytes = DefaultEdgeMaxReadBytes
	}
	return &EdgeBackend{
		remote:       opts.Remote,
		id:           EdgeBackendID(deviceID),
		deviceID:     deviceID,
		userID:       opts.UserID,
		sessionID:    opts.SessionID,
		workspace:    opts.Workspace,
		alias:        opts.Alias,
		ttl:          opts.TTL,
		now:          opts.Now,
		maxReadBytes: opts.MaxReadBytes,
	}, nil
}

// ID returns "edge:<deviceID>".
func (b *EdgeBackend) ID() BackendID { return b.id }

// Kind returns KindEdge.
func (b *EdgeBackend) Kind() Kind { return KindEdge }

// DeviceID returns the target device.
func (b *EdgeBackend) DeviceID() string { return b.deviceID }

// Alias returns the session binding alias, if any.
func (b *EdgeBackend) Alias() string { return b.alias }

// Workspace returns the session-bound workspace, or "" when the session uses
// the edge daemon's default working directory. Search tools use it to map an
// absolute path argument to a workspace-relative path without crossing the wire
// just to ask.
func (b *EdgeBackend) Workspace() string { return b.workspace }

// MaxReadBytes returns the per-call ReadFile cap. Callers that need to reject
// an oversized file before reading can compare Stat.Size against it.
func (b *EdgeBackend) MaxReadBytes() int64 { return b.maxReadBytes }

// Manifest describes the device as declared over the edge protocol. Descriptions
// are cached for TTL. When Describe fails but a previous result exists, the
// last good manifest is returned: an edge gateway hiccup should not make the
// session's environment look empty. With no cached value the error is
// returned.
func (b *EdgeBackend) Manifest(ctx context.Context) (Manifest, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	if !b.cachedAt.IsZero() && now.Sub(b.cachedAt) < b.ttl {
		return cloneManifest(b.cached), nil
	}
	dev, err := b.remote.Describe(ctx, b.deviceID)
	if err != nil || dev == nil {
		if !b.cachedAt.IsZero() {
			return cloneManifest(b.cached), nil
		}
		if err == nil {
			err = errors.New("device returned no description")
		}
		return Manifest{}, fmt.Errorf("execution: describe edge device %s: %w", b.deviceID, err)
	}
	m := b.buildManifest(dev, now)
	b.cached = m
	b.cachedAt = now
	return cloneManifest(m), nil
}

func (b *EdgeBackend) buildManifest(dev *EdgeAgentDevice, at time.Time) Manifest {
	caps := make([]Capability, 0, len(dev.Capabilities))
	seen := make(map[string]struct{}, len(dev.Capabilities))
	for _, name := range dev.Capabilities {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		caps = append(caps, Capability{Name: name, Available: true, Source: "declared"})
	}
	roots := []string{}
	if ws := strings.TrimSpace(b.workspace); ws != "" {
		roots = append(roots, ws)
	}
	m := Manifest{
		BackendID:      b.id,
		Kind:           KindEdge,
		Name:           dev.Name,
		OS:             dev.OS,
		Arch:           dev.Arch,
		WorkspaceRoots: roots,
		Capabilities:   caps,
		Network:        true,
		InstallPolicy:  InstallPolicyAdmin,
		GeneratedAt:    at,
	}
	m.Revision = manifestRevision(m)
	return m
}

// Exec runs a shell command on the device. The edge protocol has no argv,
// env or stdin channel, so those forms are rejected rather than silently
// altered.
func (b *EdgeBackend) Exec(ctx context.Context, req ExecRequest) (ExecResult, error) {
	result := ExecResult{BackendID: b.id, RunID: req.RunID, ExitCode: -1}
	if req.Mode != ExecShell {
		return result, fmt.Errorf("%w: edge backend supports shell mode only", ErrInvalidRequest)
	}
	if len(req.Env) > 0 {
		return result, fmt.Errorf("%w: edge backend does not support env overrides", ErrInvalidRequest)
	}
	if len(req.Stdin) > 0 {
		return result, fmt.Errorf("%w: edge backend does not support stdin", ErrInvalidRequest)
	}
	if err := req.Validate(); err != nil {
		return result, err
	}
	cwd := b.resolvePath(req.Dir)
	if strings.TrimSpace(cwd) == "" {
		cwd = b.workspace
	}
	res, err := b.remote.Exec(ctx, &EdgeExecRequest{
		DeviceID:       b.deviceID,
		UserID:         b.userID,
		SessionID:      b.sessionID,
		Command:        req.Command,
		Cwd:            cwd,
		TimeoutMS:      durationMillis(req.Timeout),
		MaxOutputBytes: req.MaxOutputBytes,
	})
	if err != nil {
		return result, fmt.Errorf("execution: edge exec on %s: %w", b.label(), err)
	}
	if res == nil {
		return result, fmt.Errorf("execution: edge exec on %s returned no result", b.label())
	}
	result.ExitCode = res.ExitCode
	result.Stdout = []byte(res.Stdout)
	result.Stderr = []byte(res.Stderr)
	result.Duration = time.Duration(res.DurationMS) * time.Millisecond
	result.Truncated = res.Truncated
	if res.RunID != "" {
		result.RunID = res.RunID
	}
	// EdgeExecResult.OK is (ExitCode == 0), so a non-zero exit — grep with no
	// match, a failing test, `false` — is a completed command, not a backend
	// failure. Match the Backend contract: only transport errors are errors.
	return result, nil
}

// ReadFile reads at most limit bytes from offset. A non-positive limit uses
// the backend's MaxReadBytes (DefaultEdgeMaxReadBytes by default). Binary
// files are rejected: the execution plane carries bytes, but tools consuming
// it expect text, and the edge protocol cannot round-trip arbitrary binary
// content safely.
func (b *EdgeBackend) ReadFile(ctx context.Context, path string, offset int64, limit int) ([]byte, bool, error) {
	if offset < 0 {
		return nil, false, fmt.Errorf("%w: offset must not be negative", ErrInvalidRequest)
	}
	effective := int64(limit)
	if effective <= 0 {
		effective = b.maxReadBytes
	}
	if effective > b.maxReadBytes {
		effective = b.maxReadBytes
	}
	res, err := b.remote.Read(ctx, &EdgeFSReadRequest{
		DeviceID:  b.deviceID,
		UserID:    b.userID,
		SessionID: b.sessionID,
		Path:      b.resolvePath(path),
		Offset:    offset,
		Limit:     effective,
	})
	if err != nil {
		return nil, false, fmt.Errorf("execution: edge read %q on %s: %w", path, b.label(), err)
	}
	if res == nil {
		return nil, false, fmt.Errorf("execution: edge read %q on %s returned no result", path, b.label())
	}
	// Errors and results keep using the caller's path: the normalized target is
	// an internal detail and must not leak into tool output.
	if !res.OK {
		return nil, false, fmt.Errorf("execution: edge read %q on %s failed", path, b.label())
	}
	if res.Binary {
		return nil, false, fmt.Errorf("%w: %q on %s is binary; its content is not available as text", ErrInvalidRequest, path, b.label())
	}
	return []byte(res.Content), !res.EOF, nil
}

// WriteFile replaces a file on the device, creating parent directories. A
// positive baseMtime is enforced by the edge daemon as an optimistic lock.
func (b *EdgeBackend) WriteFile(ctx context.Context, path string, data []byte, baseMTime int64) error {
	if int64(len(data)) > DefaultMaxWriteBytes {
		return fmt.Errorf("%w: %d bytes exceeds limit %d", ErrTooLarge, len(data), DefaultMaxWriteBytes)
	}
	res, err := b.remote.Write(ctx, &EdgeFSWriteRequest{
		DeviceID:  b.deviceID,
		UserID:    b.userID,
		SessionID: b.sessionID,
		Path:      b.resolvePath(path),
		Content:   string(data),
		BaseMtime: baseMTime,
		Mkdirs:    true,
	})
	if err != nil {
		return fmt.Errorf("execution: edge write %q on %s: %w", path, b.label(), err)
	}
	if res == nil {
		return fmt.Errorf("execution: edge write %q on %s returned no result", path, b.label())
	}
	if !res.OK {
		return fmt.Errorf("execution: edge write %q on %s failed", path, b.label())
	}
	return nil
}

// Stat returns metadata for path. Name is derived from the virtual path because
// the edge stat result does not carry one.
func (b *EdgeBackend) Stat(ctx context.Context, path string) (FileInfo, error) {
	res, err := b.remote.Stat(ctx, &EdgeFSStatRequest{
		DeviceID:  b.deviceID,
		UserID:    b.userID,
		SessionID: b.sessionID,
		Path:      b.resolvePath(path),
	})
	if err != nil {
		return FileInfo{}, fmt.Errorf("execution: edge stat %q on %s: %w", path, b.label(), err)
	}
	if res == nil {
		return FileInfo{}, fmt.Errorf("execution: edge stat %q on %s returned no result", path, b.label())
	}
	if !res.OK {
		return FileInfo{}, fmt.Errorf("execution: edge stat %q on %s failed", path, b.label())
	}
	return FileInfo{
		Path:    path,
		Name:    filepath.Base(path),
		Size:    res.Size,
		Mode:    fs.FileMode(res.Mode),
		MTime:   res.Mtime,
		IsDir:   res.Dir,
		Symlink: res.Symlink,
	}, nil
}

// List returns the entries the device reported. Entry paths are used verbatim:
// the edge daemon already resolves them against its allowed roots.
func (b *EdgeBackend) List(ctx context.Context, path string) ([]FileInfo, error) {
	res, err := b.remote.List(ctx, &EdgeFSListRequest{
		DeviceID:  b.deviceID,
		UserID:    b.userID,
		SessionID: b.sessionID,
		Path:      b.resolvePath(path),
	})
	if err != nil {
		return nil, fmt.Errorf("execution: edge list %q on %s: %w", path, b.label(), err)
	}
	if res == nil {
		return nil, fmt.Errorf("execution: edge list %q on %s returned no result", path, b.label())
	}
	if !res.OK {
		return nil, fmt.Errorf("execution: edge list %q on %s failed", path, b.label())
	}
	out := make([]FileInfo, 0, len(res.Entries))
	for _, entry := range res.Entries {
		out = append(out, FileInfo{
			Path:    entry.Path,
			Name:    entry.Name,
			Size:    entry.Size,
			MTime:   entry.Mtime,
			IsDir:   entry.Dir,
			Symlink: entry.Symlink,
		})
	}
	return out, nil
}

// Cancel is not supported: the edge protocol has no cancel message yet. Runs
// end through their timeout or when the device process exits.
func (b *EdgeBackend) Cancel(_ context.Context, runID string) error {
	return fmt.Errorf("%w: edge device %s (run %q)", ErrCancelUnsupported, b.label(), runID)
}

// resolvePath applies the same workspace semantics as cortex's local fs tools.
//
// The edge daemon resolves relative paths against its own working directory,
// not the session's bound workspace, so a relative path must be joined here
// before it crosses the wire. Absolute paths, "~" paths (the daemon expands
// them against the device user's home) and an empty workspace are sent
// verbatim. Callers keep using the original path in results and errors.
func (b *EdgeBackend) resolvePath(path string) string {
	return resolveEdgePath(b.workspace, path)
}

func resolveEdgePath(workspace, path string) string {
	if path == "" || strings.HasPrefix(path, "~") {
		return path
	}
	if filepath.IsAbs(path) {
		return path
	}
	if ws := strings.TrimSpace(workspace); ws != "" {
		return filepath.Join(ws, path)
	}
	return path
}

// label prefers the session alias so errors point at what the user selected.
func (b *EdgeBackend) label() string {
	if alias := strings.TrimSpace(b.alias); alias != "" {
		return alias
	}
	return b.deviceID
}

// durationMillis converts a Go duration to the edge protocol's milliseconds.
// Zero stays zero (the daemon default); positive sub-millisecond values round
// up so they do not become "no timeout".
func durationMillis(d time.Duration) int {
	if d <= 0 {
		return 0
	}
	ms := d / time.Millisecond
	if ms < 1 {
		return 1
	}
	return int(ms)
}
