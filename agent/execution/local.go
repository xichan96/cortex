package execution

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/xichan96/cortex/dino/sandbox"
)

const (
	// DefaultExecTimeout bounds local commands when neither the request nor
	// LocalOptions sets one.
	DefaultExecTimeout = 30 * time.Second
	// DefaultMaxOutputBytes caps each captured stream of a local command.
	DefaultMaxOutputBytes = 1 << 20
	// DefaultMaxReadBytes caps ReadFile when the caller does not set a limit.
	DefaultMaxReadBytes = 8 << 20
	// DefaultMaxWriteBytes caps a single WriteFile.
	DefaultMaxWriteBytes = 8 << 20
)

// defaultEnvDeny removes credentials from the environment inherited by local
// commands. Patterns are exact names, "PREFIX*" or "*SUFFIX"; see
// DefaultEnvDeny.
var defaultEnvDeny = []string{
	"DOJO_*",
	"AWS_*",
	"AZURE_*",
	"GOOGLE_*",
	"GCP_*",
	"*_TOKEN",
	"*_PASSWORD",
	"*_PASSWD",
	"*_PASS",
	"*_SECRET",
	"*_SECRET_KEY",
	"*_API_KEY",
	"*_PRIVATE_KEY",
	"*_ACCESS_KEY",
	"*_CREDENTIAL",
	"*_CREDENTIALS",
	"*_WEBHOOK*",
	"*_DSN",
	"DATABASE_URL",
	"MYSQL_*",
	"REDIS_*",
	"MINIO_*",
}

// DefaultEnvDeny returns a copy of the credential patterns LocalBackend
// excludes by default. Patterns are exact names, "PREFIX*" or "*SUFFIX".
func DefaultEnvDeny() []string {
	return append([]string(nil), defaultEnvDeny...)
}

// LocalOptions configures a LocalBackend.
type LocalOptions struct {
	// Root is the workspace root. All file paths and command working
	// directories are confined to it. Required.
	Root string
	// ID overrides the backend ID. Defaults to LocalBackendID.
	ID BackendID
	// NoInheritEnv starts commands from an empty environment instead of the
	// Dojo process environment. The default (false) matches Bash: commands
	// inherit the service environment, minus EnvDeny matches.
	NoInheritEnv bool
	// EnvAllowlist, when non-empty, keeps only matching variables after
	// EnvDeny is applied. Patterns are exact names, "PREFIX*" or "*SUFFIX".
	EnvAllowlist []string
	// EnvDeny removes variables from the inherited and request-scoped
	// environment. Nil uses DefaultEnvDeny; an empty non-nil slice disables
	// filtering. Patterns are exact names, "PREFIX*" or "*SUFFIX".
	EnvDeny []string
	// DefaultTimeout applies when ExecRequest.Timeout is zero. <= 0 uses
	// DefaultExecTimeout.
	DefaultTimeout time.Duration
	// MaxOutputBytes is the per-stream command cap. <= 0 uses
	// DefaultMaxOutputBytes.
	MaxOutputBytes int
	// MaxReadBytes caps ReadFile. <= 0 uses DefaultMaxReadBytes.
	MaxReadBytes int64
	// MaxWriteBytes caps WriteFile. <= 0 uses DefaultMaxWriteBytes.
	MaxWriteBytes int64
	// NoNetwork marks the manifest as offline. The default (false) reports
	// Network=true, matching the local service host.
	NoNetwork bool
	// InstallPolicy is reported in the manifest. Empty uses
	// InstallPolicyNone.
	InstallPolicy string
	// Prober overrides manifest collection. Nil builds a prober for this root.
	Prober *Prober
}

// LocalBackend executes commands and file operations on the Dojo host inside
// a workspace root.
//
// Command execution is delegated to cortex sandbox.HostSandbox, which provides
// process-group cancellation, timeouts and output caps. LocalBackend builds
// the child environment itself: it inherits the Dojo process environment like
// Bash did, then removes credential patterns. File helpers are confined to
// Root, including symlink escapes.
//
// Like HostSandbox, this is not an isolation boundary: a command may still
// reach anything the Dojo process can reach.
type LocalBackend struct {
	id            BackendID
	sb            *sandbox.HostSandbox
	root          string
	realRoot      string
	shellPath     string
	inheritEnv    bool
	envAllowlist  []string
	envDeny       []string
	maxReadBytes  int64
	maxWriteBytes int64
	prober        *Prober
}

var _ Backend = (*LocalBackend)(nil)

// NewLocalBackend validates opts and returns a local backend rooted at
// opts.Root.
func NewLocalBackend(opts LocalOptions) (*LocalBackend, error) {
	if strings.TrimSpace(opts.Root) == "" {
		return nil, fmt.Errorf("%w: root is required", ErrInvalidRequest)
	}
	if opts.ID == "" {
		opts.ID = LocalBackendID
	}
	if opts.DefaultTimeout < 0 {
		return nil, fmt.Errorf("%w: default timeout must not be negative", ErrInvalidRequest)
	}
	if opts.DefaultTimeout == 0 {
		opts.DefaultTimeout = DefaultExecTimeout
	}
	if opts.MaxOutputBytes <= 0 {
		opts.MaxOutputBytes = DefaultMaxOutputBytes
	}
	if opts.MaxReadBytes <= 0 {
		opts.MaxReadBytes = DefaultMaxReadBytes
	}
	if opts.MaxWriteBytes <= 0 {
		opts.MaxWriteBytes = DefaultMaxWriteBytes
	}
	if opts.InstallPolicy == "" {
		opts.InstallPolicy = InstallPolicyNone
	}
	deny := opts.EnvDeny
	if deny == nil {
		deny = DefaultEnvDeny()
	}
	// The tool is named Bash, and both Dojo runtime images install bash.
	// Fall back to /bin/sh on hosts without it rather than failing Exec.
	shellPath := "/bin/bash"
	if _, statErr := os.Stat(shellPath); statErr != nil {
		shellPath = "/bin/sh"
	}
	// LocalBackend builds the child environment itself so that suffix
	// patterns ("*_TOKEN") work; HostSandbox does not support those. The
	// sandbox therefore starts empty and receives the filtered map verbatim.
	sb, err := sandbox.NewHostSandbox(sandbox.HostOptions{
		Root:           opts.Root,
		NoInheritEnv:   true,
		DefaultTimeout: opts.DefaultTimeout,
		MaxOutputBytes: opts.MaxOutputBytes,
	})
	if err != nil {
		return nil, fmt.Errorf("execution: create local sandbox: %w", err)
	}
	root := sb.Root()
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, fmt.Errorf("execution: resolve root %q: %w", root, err)
	}
	prober := opts.Prober
	if prober == nil {
		prober = NewProber(ProbeOptions{
			BackendID:     opts.ID,
			Kind:          KindLocal,
			Roots:         []string{root},
			Network:       !opts.NoNetwork,
			InstallPolicy: opts.InstallPolicy,
		})
	}
	return &LocalBackend{
		id:            opts.ID,
		sb:            sb,
		root:          filepath.Clean(root),
		realRoot:      filepath.Clean(realRoot),
		shellPath:     shellPath,
		inheritEnv:    !opts.NoInheritEnv,
		envAllowlist:  append([]string(nil), opts.EnvAllowlist...),
		envDeny:       append([]string(nil), deny...),
		maxReadBytes:  opts.MaxReadBytes,
		maxWriteBytes: opts.MaxWriteBytes,
		prober:        prober,
	}, nil
}

// ID returns the backend ID.
func (b *LocalBackend) ID() BackendID { return b.id }

// Kind returns KindLocal.
func (b *LocalBackend) Kind() Kind { return KindLocal }

// Manifest returns the cached capability manifest.
func (b *LocalBackend) Manifest(ctx context.Context) (Manifest, error) {
	return b.prober.Manifest(ctx)
}

// Exec runs a command through the host sandbox. Shell mode uses
// "/bin/bash -c" (falling back to /bin/sh, never a login shell); argv mode
// passes the executable and arguments without a shell.
func (b *LocalBackend) Exec(ctx context.Context, req ExecRequest) (ExecResult, error) {
	result := ExecResult{BackendID: b.id, RunID: req.RunID, ExitCode: -1}
	if err := req.Validate(); err != nil {
		return result, err
	}
	env, err := b.buildEnv(req.Env)
	if err != nil {
		return result, err
	}
	spec := sandbox.ExecSpec{
		Dir:            req.Dir,
		Env:            env,
		Stdin:          req.Stdin,
		Timeout:        req.Timeout,
		MaxOutputBytes: req.MaxOutputBytes,
	}
	switch req.Mode {
	case ExecShell:
		spec.Command = b.shellPath
		spec.Args = []string{"-c", req.Command}
	case ExecArgv:
		spec.Command = req.Argv[0]
		spec.Args = append([]string(nil), req.Argv[1:]...)
	}
	res, err := b.sb.Run(ctx, spec)
	result.ExitCode = res.ExitCode
	result.Stdout = res.Stdout
	result.Stderr = res.Stderr
	result.Duration = res.Duration
	result.Truncated = res.Truncated
	if err != nil {
		return result, translateSandboxError(err)
	}
	return result, nil
}

// ReadFile reads at most limit bytes from offset without loading the whole
// file. A non-positive limit uses the backend's MaxReadBytes. The returned bool
// reports whether more data exists after the returned chunk.
func (b *LocalBackend) ReadFile(ctx context.Context, path string, offset int64, limit int) ([]byte, bool, error) {
	if offset < 0 {
		return nil, false, fmt.Errorf("%w: offset must not be negative", ErrInvalidRequest)
	}
	if limit < 0 {
		return nil, false, fmt.Errorf("%w: limit must not be negative", ErrInvalidRequest)
	}
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	abs, err := b.resolve(path)
	if err != nil {
		return nil, false, err
	}
	f, err := os.Open(abs)
	if err != nil {
		return nil, false, fmt.Errorf("execution: read %q: %w", path, err)
	}
	defer f.Close()
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return nil, false, fmt.Errorf("execution: seek %q: %w", path, err)
	}
	effective := int64(limit)
	if effective == 0 {
		effective = b.maxReadBytes
	}
	if b.maxReadBytes > 0 && effective > b.maxReadBytes {
		effective = b.maxReadBytes
	}
	if effective <= 0 {
		data, err := io.ReadAll(f)
		if err != nil {
			return nil, false, fmt.Errorf("execution: read %q: %w", path, err)
		}
		return data, false, nil
	}
	// Read one extra byte to distinguish "exactly limit" from "more data".
	data, err := io.ReadAll(io.LimitReader(f, effective+1))
	if err != nil {
		return nil, false, fmt.Errorf("execution: read %q: %w", path, err)
	}
	if int64(len(data)) > effective {
		return data[:effective], true, nil
	}
	return data, false, nil
}

// WriteFile writes data to path. A positive baseMTime requires the current
// modification time in Unix milliseconds to match.
func (b *LocalBackend) WriteFile(ctx context.Context, path string, data []byte, baseMTime int64) error {
	if b.maxWriteBytes > 0 && int64(len(data)) > b.maxWriteBytes {
		return fmt.Errorf("%w: %d bytes exceeds limit %d", ErrTooLarge, len(data), b.maxWriteBytes)
	}
	if baseMTime > 0 {
		info, err := b.sb.Stat(ctx, path)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("%w: %q does not exist", ErrWriteConflict, path)
			}
			return translateSandboxError(err)
		}
		if current := info.ModTime.UnixMilli(); current != baseMTime {
			return fmt.Errorf("%w: %q has mtime %d, want %d", ErrWriteConflict, path, current, baseMTime)
		}
	}
	if err := b.sb.WriteFile(ctx, path, data, 0); err != nil {
		return translateSandboxError(err)
	}
	return nil
}

// Stat returns metadata for path.
func (b *LocalBackend) Stat(ctx context.Context, path string) (FileInfo, error) {
	info, err := b.sb.Stat(ctx, path)
	if err != nil {
		return FileInfo{}, translateSandboxError(err)
	}
	return FileInfo{
		Path:    path,
		Name:    info.Name,
		Size:    info.Size,
		Mode:    info.Mode,
		MTime:   info.ModTime.UnixMilli(),
		IsDir:   info.IsDir,
		Symlink: false,
	}, nil
}

// List returns directory entries for path. The directory itself must resolve
// inside the workspace root; entries that are symlinks are flagged but not
// followed.
func (b *LocalBackend) List(ctx context.Context, path string) ([]FileInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	abs, err := b.resolve(path)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(abs)
	if err != nil {
		return nil, err
	}
	out := make([]FileInfo, 0, len(entries))
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			// Match the legacy listing behavior: skip unreadable entries.
			continue
		}
		out = append(out, FileInfo{
			Path:    joinVirtualPath(path, entry.Name()),
			Name:    entry.Name(),
			Size:    info.Size(),
			Mode:    info.Mode(),
			MTime:   info.ModTime().UnixMilli(),
			IsDir:   entry.IsDir(),
			Symlink: entry.Type()&fs.ModeSymlink != 0,
		})
	}
	return out, nil
}

// Cancel is not supported: local runs are synchronous and are canceled through
// the context passed to Exec.
func (b *LocalBackend) Cancel(_ context.Context, _ string) error {
	return fmt.Errorf("%w: local execution is synchronous; cancel via context", ErrCancelUnsupported)
}

// resolve maps a virtual path to a host path and rejects escapes, including
// symlinks whose target lies outside the root.
func (b *LocalBackend) resolve(path string) (string, error) {
	if strings.IndexByte(path, 0) >= 0 {
		return "", fmt.Errorf("%w: path contains NUL", ErrInvalidRequest)
	}
	if path == "" {
		return b.root, nil
	}
	var abs string
	if filepath.IsAbs(path) {
		abs = filepath.Clean(path)
	} else {
		abs = filepath.Join(b.root, path)
	}
	if !withinDir(b.root, abs) && !withinDir(b.realRoot, abs) {
		return "", fmt.Errorf("%w: %q", ErrPathEscape, path)
	}
	real, err := evalExistingAncestor(abs)
	if err != nil {
		return "", fmt.Errorf("execution: resolve %q: %w", path, err)
	}
	if !withinDir(b.realRoot, real) {
		return "", fmt.Errorf("%w: %q", ErrPathEscape, path)
	}
	return abs, nil
}

func joinVirtualPath(dir, name string) string {
	if dir == "" || dir == "." {
		return name
	}
	return filepath.Join(dir, name)
}

func withinDir(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	if rel == ".." || filepath.IsAbs(rel) {
		return false
	}
	return !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// evalExistingAncestor resolves symlinks for the deepest existing ancestor of
// path and re-appends not-yet-existing components.
func evalExistingAncestor(path string) (string, error) {
	cur := path
	var missing []string
	for {
		resolved, err := filepath.EvalSymlinks(cur)
		if err == nil {
			for i := len(missing) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, missing[i])
			}
			return resolved, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", err
		}
		missing = append(missing, filepath.Base(cur))
		cur = parent
	}
}

// buildEnv mirrors the environment the existing Bash tool gave commands: the
// service environment is inherited, credential-like variables are removed, and
// the optional allowlist is applied last. Request-scoped variables are subject
// to the same deny rules so callers cannot re-introduce a filtered secret.
func (b *LocalBackend) buildEnv(explicit map[string]string) (map[string]string, error) {
	merged := make(map[string]string)
	if b.inheritEnv {
		for _, kv := range os.Environ() {
			k, v, ok := strings.Cut(kv, "=")
			if !ok {
				continue
			}
			merged[k] = v
		}
	}
	for k, v := range explicit {
		if k == "" || strings.ContainsAny(k, "=\x00") || strings.IndexByte(v, 0) >= 0 {
			return nil, fmt.Errorf("%w: invalid environment variable %q", ErrInvalidRequest, k)
		}
		merged[k] = v
	}
	out := make(map[string]string, len(merged))
	for k, v := range merged {
		if envMatchesAny(b.envDeny, k) {
			continue
		}
		if len(b.envAllowlist) > 0 && !envMatchesAny(b.envAllowlist, k) {
			continue
		}
		out[k] = v
	}
	return out, nil
}

// envMatchesAny matches an environment variable name against exact names,
// "PREFIX*" and "*SUFFIX" patterns. Unlike cortex sandbox.HostOptions, this
// supports suffixes such as "*_TOKEN".
func envMatchesAny(patterns []string, name string) bool {
	for _, pattern := range patterns {
		switch {
		case pattern == "":
			continue
		case strings.HasPrefix(pattern, "*") && strings.HasSuffix(pattern, "*") && len(pattern) > 2:
			if strings.Contains(name, pattern[1:len(pattern)-1]) {
				return true
			}
		case strings.HasPrefix(pattern, "*"):
			if strings.HasSuffix(name, pattern[1:]) {
				return true
			}
		case strings.HasSuffix(pattern, "*"):
			if strings.HasPrefix(name, pattern[:len(pattern)-1]) {
				return true
			}
		case pattern == name:
			return true
		}
	}
	return false
}

func translateSandboxError(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, sandbox.ErrPathEscape):
		return errors.Join(ErrPathEscape, err)
	case errors.Is(err, sandbox.ErrTimeout):
		return errors.Join(ErrTimeout, err)
	case errors.Is(err, sandbox.ErrCanceled):
		return errors.Join(ErrCanceled, err)
	case errors.Is(err, sandbox.ErrInvalidSpec):
		return errors.Join(ErrInvalidRequest, err)
	default:
		return err
	}
}
