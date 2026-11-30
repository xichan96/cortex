// Package execution defines Dojo's backend-neutral execution plane.
//
// A Backend is one contract for process execution and workspace file access.
// LocalBackend implements it on top of the host process; future edge backends
// implement the same contract over the edge agent protocol, so tools keep one
// semantic and only the backend changes.
//
// The package is self-contained: it knows nothing about the agent runtime,
// config or tool set. The agent package wires it in behind
// agent.execution_backend=local; legacy mode keeps the original tools.
package execution

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"time"
)

// BackendID identifies an execution backend. The in-process backend is
// "local"; future edge backends are expected to use "edge:<device>".
type BackendID string

// LocalBackendID is the canonical ID of the in-process local backend.
const LocalBackendID BackendID = "local"

// Kind is the deployment shape of a backend. It is informational: it is not an
// isolation promise.
type Kind string

const (
	// KindLocal is a backend running in the Dojo agent process.
	KindLocal Kind = "local"
	// KindEdge is a backend reached over the edge agent protocol.
	KindEdge Kind = "edge"
)

// Install policy values reported in a Manifest.
const (
	// InstallPolicyNone means the backend cannot install capabilities at
	// runtime (for example an immutable local image).
	InstallPolicyNone = "none"
	// InstallPolicyAdmin means installation is performed by an administrator
	// action, not by the agent.
	InstallPolicyAdmin = "admin"
	// InstallPolicySelf means the backend may run its own package manager.
	InstallPolicySelf = "self"
)

// ExecMode distinguishes the two mutually exclusive ways to describe a
// command. Callers must set it explicitly; requests whose mode and populated
// fields disagree are rejected rather than guessed.
type ExecMode string

const (
	// ExecShell runs ExecRequest.Command through "sh -lc". Command is a shell
	// string and is never split into argv by the backend.
	ExecShell ExecMode = "shell"
	// ExecArgv runs ExecRequest.Argv directly, without a shell. Argv[0] is
	// the executable.
	ExecArgv ExecMode = "argv"
)

// Capability describes one environment tool a backend can offer.
type Capability struct {
	Name        string            `json:"name"`
	Available   bool              `json:"available"`
	Path        string            `json:"path,omitempty"`
	Version     string            `json:"version,omitempty"`
	Source      string            `json:"source,omitempty"` // path | declared
	Installable bool              `json:"installable,omitempty"`
	Detail      map[string]string `json:"detail,omitempty"`
}

// Manifest is a backend's declaration of identity, boundaries and abilities.
type Manifest struct {
	BackendID BackendID `json:"backend_id"`
	Kind      Kind      `json:"kind"`
	// Name is a human-readable backend/device name when the backend has one.
	Name           string       `json:"name,omitempty"`
	OS             string       `json:"os"`
	Arch           string       `json:"arch"`
	WorkspaceRoots []string     `json:"workspace_roots"`
	Capabilities   []Capability `json:"capabilities"`
	// Network reports whether commands on this backend are expected to reach
	// the network. It is a declaration, not an enforcement mechanism.
	Network bool `json:"network"`
	// InstallPolicy is one of InstallPolicyNone/Admin/Self.
	InstallPolicy string `json:"install_policy"`
	// Revision changes whenever identity, roots or capabilities change.
	Revision string `json:"revision"`
	// GeneratedAt is when this manifest snapshot was collected.
	GeneratedAt time.Time `json:"generated_at"`
}

// CapabilityByName returns the capability with the given name.
func (m Manifest) CapabilityByName(name string) (Capability, bool) {
	for _, c := range m.Capabilities {
		if c.Name == name {
			return c, true
		}
	}
	return Capability{}, false
}

// ExecRequest describes one command execution.
//
// Exactly one of Command (with ExecShell) and Argv (with ExecArgv) describes
// the command. Mode is required; there is no implicit fallback between the two
// forms because a shell string cannot be safely reconstructed from argv and
// vice versa.
type ExecRequest struct {
	Mode ExecMode `json:"mode"`

	// Command is a shell string, used only with ExecShell.
	Command string `json:"command,omitempty"`
	// Argv is an argv vector, used only with ExecArgv. Argv[0] is the
	// executable; no shell parsing or concatenation happens.
	Argv []string `json:"argv,omitempty"`

	// Dir is the working directory. Relative paths resolve against the
	// backend workspace root and must stay inside it. Empty means the root.
	Dir string `json:"dir,omitempty"`
	// Env holds extra environment variables. Backends may filter them
	// according to their allowlist.
	Env map[string]string `json:"env,omitempty"`
	// Stdin is fed to the process on standard input.
	Stdin []byte `json:"-"`
	// Timeout bounds the process lifetime. Zero uses the backend default;
	// negative values are rejected.
	Timeout time.Duration `json:"timeout,omitempty"`
	// MaxOutputBytes caps each captured stream independently. Zero uses the
	// backend default; negative means unlimited.
	MaxOutputBytes int `json:"max_output_bytes,omitempty"`
	// RunID is an opaque caller-chosen identifier that backends may use for
	// Cancel. It may be empty.
	RunID string `json:"run_id,omitempty"`
}

// Validate checks that the request unambiguously describes a command.
func (r ExecRequest) Validate() error {
	if r.Timeout < 0 {
		return fmt.Errorf("%w: timeout must not be negative", ErrInvalidRequest)
	}
	if strings.IndexByte(r.Dir, 0) >= 0 {
		return fmt.Errorf("%w: dir contains NUL", ErrInvalidRequest)
	}
	switch r.Mode {
	case ExecShell:
		if len(r.Argv) > 0 {
			return fmt.Errorf("%w: argv must be empty in shell mode", ErrInvalidRequest)
		}
		if r.Command == "" {
			return fmt.Errorf("%w: command is required in shell mode", ErrInvalidRequest)
		}
		if strings.IndexByte(r.Command, 0) >= 0 {
			return fmt.Errorf("%w: command contains NUL", ErrInvalidRequest)
		}
	case ExecArgv:
		if r.Command != "" {
			return fmt.Errorf("%w: command must be empty in argv mode", ErrInvalidRequest)
		}
		if len(r.Argv) == 0 || r.Argv[0] == "" {
			return fmt.Errorf("%w: argv[0] is required in argv mode", ErrInvalidRequest)
		}
		for i, arg := range r.Argv {
			if strings.IndexByte(arg, 0) >= 0 {
				return fmt.Errorf("%w: argv[%d] contains NUL", ErrInvalidRequest, i)
			}
		}
	default:
		return fmt.Errorf("%w: mode must be %q or %q", ErrInvalidRequest, ExecShell, ExecArgv)
	}
	return nil
}

// ExecResult is the outcome of Exec. A non-zero ExitCode is not an error: the
// process ran to completion. Errors are reserved for failures to run, timeouts
// and cancellation.
type ExecResult struct {
	BackendID BackendID     `json:"backend_id"`
	RunID     string        `json:"run_id,omitempty"`
	ExitCode  int           `json:"exit_code"`
	Stdout    []byte        `json:"-"`
	Stderr    []byte        `json:"-"`
	Duration  time.Duration `json:"duration"`
	Truncated bool          `json:"truncated"`
}

// FileInfo is a backend-neutral file record. Path is the virtual path as
// supplied by the caller, not a host path.
type FileInfo struct {
	Path string `json:"path"`
	Name string `json:"name"`
	Size int64  `json:"size"`
	// Mode is the file mode as reported by the backend.
	Mode fs.FileMode `json:"mode"`
	// MTime is the modification time in Unix milliseconds. Callers pass it
	// back as WriteFile's baseMTime for optimistic concurrency.
	MTime   int64 `json:"mtime"`
	IsDir   bool  `json:"is_dir"`
	Symlink bool  `json:"symlink,omitempty"`
}

// Backend is the execution plane contract. Implementations must be safe for
// concurrent use.
type Backend interface {
	// ID returns the stable backend identifier.
	ID() BackendID
	// Kind returns the deployment shape.
	Kind() Kind
	// Manifest returns the backend's capability declaration, cached according
	// to the backend's TTL.
	Manifest(ctx context.Context) (Manifest, error)
	// Exec runs one command described by req. See ExecRequest.Validate.
	Exec(ctx context.Context, req ExecRequest) (ExecResult, error)
	// ReadFile reads at most limit bytes starting at offset. limit <= 0 means
	// the backend default. The returned bool reports whether more data exists
	// after the returned chunk.
	ReadFile(ctx context.Context, path string, offset int64, limit int) ([]byte, bool, error)
	// WriteFile replaces the file at path. A positive baseMTime requires the
	// current modification time (Unix milliseconds) to match; zero means
	// unconditional. Parent directories are created as needed.
	WriteFile(ctx context.Context, path string, data []byte, baseMTime int64) error
	// Stat returns metadata for path.
	Stat(ctx context.Context, path string) (FileInfo, error)
	// List returns directory entries for path. Paths in the result are
	// virtual (relative to the workspace root).
	List(ctx context.Context, path string) ([]FileInfo, error)
	// Cancel asks the backend to stop the run identified by runID. Backends
	// that cannot cancel return ErrCancelUnsupported.
	Cancel(ctx context.Context, runID string) error
}

// Sentinel errors. Use errors.Is to test them.
var (
	// ErrInvalidRequest reports a malformed request.
	ErrInvalidRequest = errors.New("execution: invalid request")
	// ErrPathEscape reports a path outside the backend workspace root.
	ErrPathEscape = errors.New("execution: path escapes workspace root")
	// ErrWriteConflict reports a baseMTime mismatch or a missing file when a
	// version was expected.
	ErrWriteConflict = errors.New("execution: write conflict")
	// ErrTooLarge reports content exceeding a backend size limit.
	ErrTooLarge = errors.New("execution: content exceeds backend limit")
	// ErrTimeout reports that a command exceeded its timeout.
	ErrTimeout = errors.New("execution: execution timed out")
	// ErrCanceled reports that a command was canceled.
	ErrCanceled = errors.New("execution: execution canceled")
	// ErrCancelUnsupported reports that the backend cannot cancel a run.
	ErrCancelUnsupported = errors.New("execution: cancel is not supported by this backend")
	// ErrUnknownBackend reports a reference to an unregistered backend.
	ErrUnknownBackend = errors.New("execution: unknown backend")
	// ErrNoBackend reports that no backend could be selected.
	ErrNoBackend = errors.New("execution: no backend available")
)
