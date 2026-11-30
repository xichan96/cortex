package execution

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultManifestTTL is how long a probed manifest is reused before the
	// backend probes again.
	DefaultManifestTTL = 5 * time.Minute
	// DefaultVersionTimeout bounds each capability version probe.
	DefaultVersionTimeout = 2 * time.Second
	// DefaultVersionConcurrency bounds how many version probes run at once so
	// the first manifest does not serialize 11 tools at 2s each.
	DefaultVersionConcurrency = 4
)

// ProbeCommand declares one environment tool to look for.
type ProbeCommand struct {
	// Name is the executable name searched on PATH.
	Name string
	// VersionArgs, when non-empty, are passed to the executable to collect a
	// version string. Nil skips version probing.
	VersionArgs []string
}

// DefaultProbeCommands is the fixed capability set probed on a local backend.
// It matches the environment CLIs used by built-in skills.
var DefaultProbeCommands = []ProbeCommand{
	{Name: "pdftotext", VersionArgs: []string{"-v"}},
	{Name: "jq", VersionArgs: []string{"--version"}},
	{Name: "rg", VersionArgs: []string{"--version"}},
	{Name: "file", VersionArgs: []string{"--version"}},
	{Name: "unzip", VersionArgs: []string{"-v"}},
	{Name: "tar", VersionArgs: []string{"--version"}},
	{Name: "docker", VersionArgs: []string{"--version"}},
	{Name: "kubectl", VersionArgs: []string{"version", "--client"}},
	{Name: "git", VersionArgs: []string{"--version"}},
	{Name: "python3", VersionArgs: []string{"--version"}},
	{Name: "node", VersionArgs: []string{"--version"}},
}

// ProbeOptions configures a Prober. Zero values are replaced with defaults.
type ProbeOptions struct {
	BackendID BackendID
	Kind      Kind
	// Roots are reported as Manifest.WorkspaceRoots.
	Roots []string
	// Network and InstallPolicy are reported as-is.
	Network       bool
	InstallPolicy string
	// Commands overrides DefaultProbeCommands.
	Commands []ProbeCommand
	// LookPath resolves an executable name. It defaults to exec.LookPath.
	LookPath func(name string) (string, error)
	// RunVersion returns a version string for an executable. Nil uses
	// defaultRunVersion (short timeout, no shell). Set a no-op function to
	// skip version collection while keeping capabilities.
	RunVersion func(ctx context.Context, path string, args []string) (string, error)
	// VersionConcurrency bounds simultaneous version probes. <= 0 uses
	// DefaultVersionConcurrency.
	VersionConcurrency int
	// TTL controls how long a probed manifest is reused. <= 0 uses
	// DefaultManifestTTL.
	TTL time.Duration
	// Now defaults to time.Now.
	Now func() time.Time
	// GOOS/GOARCH default to runtime.GOOS/runtime.GOARCH.
	GOOS, GOARCH string
}

// Prober collects and caches a backend Manifest. It is safe for concurrent
// use.
type Prober struct {
	backendID          BackendID
	kind               Kind
	roots              []string
	network            bool
	installPolicy      string
	commands           []ProbeCommand
	lookPath           func(string) (string, error)
	runVersion         func(context.Context, string, []string) (string, error)
	versionConcurrency int
	ttl                time.Duration
	now                func() time.Time
	goos, goarch       string

	mu       sync.Mutex
	cached   Manifest
	cachedAt time.Time
}

// NewProber returns a Prober with defaults applied.
func NewProber(opts ProbeOptions) *Prober {
	if opts.BackendID == "" {
		opts.BackendID = LocalBackendID
	}
	if opts.Kind == "" {
		opts.Kind = KindLocal
	}
	if opts.InstallPolicy == "" {
		opts.InstallPolicy = InstallPolicyNone
	}
	if len(opts.Commands) == 0 {
		opts.Commands = DefaultProbeCommands
	}
	if opts.LookPath == nil {
		opts.LookPath = exec.LookPath
	}
	if opts.RunVersion == nil {
		opts.RunVersion = defaultRunVersion
	}
	if opts.VersionConcurrency <= 0 {
		opts.VersionConcurrency = DefaultVersionConcurrency
	}
	if opts.TTL <= 0 {
		opts.TTL = DefaultManifestTTL
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.GOOS == "" {
		opts.GOOS = runtime.GOOS
	}
	if opts.GOARCH == "" {
		opts.GOARCH = runtime.GOARCH
	}
	return &Prober{
		backendID:          opts.BackendID,
		kind:               opts.Kind,
		roots:              append([]string(nil), opts.Roots...),
		network:            opts.Network,
		installPolicy:      opts.InstallPolicy,
		commands:           append([]ProbeCommand(nil), opts.Commands...),
		lookPath:           opts.LookPath,
		runVersion:         opts.RunVersion,
		versionConcurrency: opts.VersionConcurrency,
		ttl:                opts.TTL,
		now:                opts.Now,
		goos:               opts.GOOS,
		goarch:             opts.GOARCH,
	}
}

// Manifest returns the cached manifest when it is still fresh, otherwise it
// probes the backend again.
func (p *Prober) Manifest(ctx context.Context) (Manifest, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	if !p.cachedAt.IsZero() && now.Sub(p.cachedAt) < p.ttl {
		return cloneManifest(p.cached), nil
	}
	m, err := p.probe(ctx)
	if err != nil {
		return Manifest{}, err
	}
	p.cached = m
	p.cachedAt = now
	return cloneManifest(m), nil
}

// Refresh probes the backend and replaces the cache unconditionally.
func (p *Prober) Refresh(ctx context.Context) (Manifest, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	m, err := p.probe(ctx)
	if err != nil {
		return Manifest{}, err
	}
	p.cached = m
	p.cachedAt = p.now()
	return cloneManifest(m), nil
}

func (p *Prober) probe(ctx context.Context) (Manifest, error) {
	if err := ctx.Err(); err != nil {
		return Manifest{}, err
	}
	caps := make([]Capability, 0, len(p.commands))
	for _, cmd := range p.commands {
		if err := ctx.Err(); err != nil {
			return Manifest{}, err
		}
		cap := Capability{Name: cmd.Name}
		path, err := p.lookPath(cmd.Name)
		if err != nil || path == "" {
			cap.Available = false
			caps = append(caps, cap)
			continue
		}
		cap.Available = true
		cap.Path = path
		cap.Source = "path"
		caps = append(caps, cap)
	}
	p.fillVersions(ctx, caps)
	if err := ctx.Err(); err != nil {
		return Manifest{}, err
	}
	m := Manifest{
		BackendID:      p.backendID,
		Kind:           p.kind,
		OS:             p.goos,
		Arch:           p.goarch,
		WorkspaceRoots: append([]string(nil), p.roots...),
		Capabilities:   caps,
		Network:        p.network,
		InstallPolicy:  p.installPolicy,
		GeneratedAt:    p.now(),
	}
	m.Revision = manifestRevision(m)
	return m, nil
}

// fillVersions probes versions concurrently, bounded by
// ProbeOptions.VersionConcurrency, and writes results back in command order.
func (p *Prober) fillVersions(ctx context.Context, caps []Capability) {
	type versionJob struct {
		index int
		path  string
		args  []string
	}
	var jobs []versionJob
	for i := range caps {
		if !caps[i].Available || p.runVersion == nil {
			continue
		}
		args := p.commands[i].VersionArgs
		if len(args) == 0 {
			continue
		}
		jobs = append(jobs, versionJob{index: i, path: caps[i].Path, args: args})
	}
	if len(jobs) == 0 {
		return
	}
	concurrency := p.versionConcurrency
	if concurrency <= 0 {
		concurrency = DefaultVersionConcurrency
	}
	if concurrency > len(jobs) {
		concurrency = len(jobs)
	}
	versions := make([]string, len(caps))
	sem := make(chan struct{}, concurrency)
	var wg sync.WaitGroup
	for _, job := range jobs {
		sem <- struct{}{}
		wg.Add(1)
		go func(job versionJob) {
			defer wg.Done()
			defer func() { <-sem }()
			if version, err := p.runVersion(ctx, job.path, job.args); err == nil {
				versions[job.index] = version
			}
		}(job)
	}
	wg.Wait()
	for i, version := range versions {
		if version != "" {
			caps[i].Version = version
		}
	}
}

// manifestRevision hashes everything that identifies the backend's abilities.
// GeneratedAt is intentionally excluded: time alone must not change revision.
func manifestRevision(m Manifest) string {
	h := sha256.New()
	fmt.Fprintf(h, "id=%s\nkind=%s\nname=%s\nos=%s\narch=%s\nnetwork=%t\ninstall=%s\n",
		m.BackendID, m.Kind, m.Name, m.OS, m.Arch, m.Network, m.InstallPolicy)
	for _, root := range m.WorkspaceRoots {
		fmt.Fprintf(h, "root=%s\n", root)
	}
	for _, c := range m.Capabilities {
		fmt.Fprintf(h, "cap=%s\n", c.Name)
		if !c.Available {
			continue
		}
		fmt.Fprintf(h, "path=%s\nversion=%s\n", c.Path, c.Version)
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

func cloneManifest(m Manifest) Manifest {
	out := m
	out.WorkspaceRoots = append([]string(nil), m.WorkspaceRoots...)
	out.Capabilities = make([]Capability, len(m.Capabilities))
	for i, c := range m.Capabilities {
		out.Capabilities[i] = c
		if c.Detail != nil {
			out.Capabilities[i].Detail = make(map[string]string, len(c.Detail))
			for k, v := range c.Detail {
				out.Capabilities[i].Detail[k] = v
			}
		}
	}
	return out
}

func defaultRunVersion(ctx context.Context, path string, args []string) (string, error) {
	vctx, cancel := context.WithTimeout(ctx, DefaultVersionTimeout)
	defer cancel()
	cmd := exec.CommandContext(vctx, path, args...)
	out, err := cmd.CombinedOutput()
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			return line, nil
		}
	}
	return "", err
}
