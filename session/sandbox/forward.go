package sandbox

// The backend-neutral core (Sandbox, HostSandbox, ExecSpec and the sentinel
// errors) lives in pkg/sandbox so that lower layers such as agent/execution can
// use it without depending on the session stack. This file keeps the historical
// session/sandbox API working by forwarding the core identifiers unchanged.
//
// Tool wrappers that are specific to the agent tool surface stay here in
// tools.go.

import pkgsandbox "github.com/xichan96/cortex/pkg/sandbox"

// Core types.
type (
	// Sandbox is a process and file capability boundary.
	Sandbox = pkgsandbox.Sandbox
	// DirLister is an optional Sandbox extension for directory enumeration.
	DirLister = pkgsandbox.DirLister
	// Backend identifies a sandbox execution backend.
	Backend = pkgsandbox.Backend
	// ExecSpec describes a single process execution.
	ExecSpec = pkgsandbox.ExecSpec
	// ExecResult is the outcome of Run.
	ExecResult = pkgsandbox.ExecResult
	// FileInfo is a backend-neutral subset of os.FileInfo.
	FileInfo = pkgsandbox.FileInfo
	// HostOptions configures a HostSandbox.
	HostOptions = pkgsandbox.HostOptions
	// HostSandbox runs commands and accesses files on the host machine.
	HostSandbox = pkgsandbox.HostSandbox
)

// Backend identifiers.
const (
	BackendHost     = pkgsandbox.BackendHost
	BackendDocker   = pkgsandbox.BackendDocker
	BackendSSH      = pkgsandbox.BackendSSH
	BackendLandlock = pkgsandbox.BackendLandlock
)

// Defaults.
const (
	DefaultMaxOutputBytes = pkgsandbox.DefaultMaxOutputBytes
	DefaultFileMode       = pkgsandbox.DefaultFileMode
	DefaultDirMode        = pkgsandbox.DefaultDirMode
)

// Sentinel errors. These are the same values as in pkg/sandbox, so errors.Is
// works across both import paths.
var (
	ErrPathEscape  = pkgsandbox.ErrPathEscape
	ErrTimeout     = pkgsandbox.ErrTimeout
	ErrCanceled    = pkgsandbox.ErrCanceled
	ErrInvalidSpec = pkgsandbox.ErrInvalidSpec
)

// NewHostSandbox validates opts and returns a host backend rooted at opts.Root.
func NewHostSandbox(opts HostOptions) (*HostSandbox, error) {
	return pkgsandbox.NewHostSandbox(opts)
}

// ParseBackend normalizes and validates a configured backend name.
func ParseBackend(name string) (Backend, error) {
	return pkgsandbox.ParseBackend(name)
}
