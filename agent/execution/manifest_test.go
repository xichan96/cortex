package execution

import (
	"context"
	"fmt"
	"io/fs"
	"sync"
	"testing"
	"time"
)

func fakeLookPath(found map[string]string) func(string) (string, error) {
	return func(name string) (string, error) {
		if path, ok := found[name]; ok {
			return path, nil
		}
		return "", fs.ErrNotExist
	}
}

func TestProberWiresDefaultVersionProbe(t *testing.T) {
	p := NewProber(ProbeOptions{})
	if p.runVersion == nil {
		t.Fatalf("default version probe is not wired")
	}
	if p.versionConcurrency != DefaultVersionConcurrency {
		t.Fatalf("version concurrency = %d, want %d", p.versionConcurrency, DefaultVersionConcurrency)
	}
}

func TestProberVersionProbeIsBounded(t *testing.T) {
	const tools = 8
	commands := make([]ProbeCommand, tools)
	for i := range commands {
		commands[i] = ProbeCommand{Name: fmt.Sprintf("tool%d", i), VersionArgs: []string{"--version"}}
	}
	var mu sync.Mutex
	current, peak := 0, 0
	release := make(chan struct{})
	started := make(chan struct{}, tools)
	p := NewProber(ProbeOptions{
		Commands: commands,
		LookPath: func(string) (string, error) { return "/fake/tool", nil },
		RunVersion: func(context.Context, string, []string) (string, error) {
			mu.Lock()
			current++
			if current > peak {
				peak = current
			}
			mu.Unlock()
			started <- struct{}{}
			<-release
			mu.Lock()
			current--
			mu.Unlock()
			return "v1", nil
		},
		VersionConcurrency: 2,
	})
	done := make(chan struct{})
	go func() {
		_, _ = p.Refresh(context.Background())
		close(done)
	}()

	for i := 0; i < 2; i++ {
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			close(release)
			t.Fatalf("version probes did not start")
		}
	}
	select {
	case <-started:
		close(release)
		t.Fatalf("more than 2 version probes ran concurrently")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("version probing did not finish")
	}
	mu.Lock()
	gotPeak := peak
	mu.Unlock()
	if gotPeak != 2 {
		t.Fatalf("peak concurrency = %d, want 2", gotPeak)
	}
}

func TestProberProbesFixedCommands(t *testing.T) {
	var versionMu sync.Mutex
	var versionCalls []string
	p := NewProber(ProbeOptions{
		BackendID:     "local",
		Roots:         []string{"/workspace"},
		Network:       true,
		InstallPolicy: InstallPolicyAdmin,
		LookPath: fakeLookPath(map[string]string{
			"jq":  "/fake/bin/jq",
			"git": "/fake/bin/git",
		}),
		RunVersion: func(_ context.Context, path string, _ []string) (string, error) {
			versionMu.Lock()
			versionCalls = append(versionCalls, path)
			versionMu.Unlock()
			if path == "/fake/bin/jq" {
				return "jq-1.7.1", nil
			}
			return "git version 2.43.0", nil
		},
		Now:    func() time.Time { return time.Unix(1000, 0) },
		GOOS:   "linux",
		GOARCH: "amd64",
	})
	m, err := p.Manifest(context.Background())
	if err != nil {
		t.Fatalf("Manifest: %v", err)
	}
	if m.BackendID != "local" || m.Kind != KindLocal {
		t.Fatalf("unexpected identity: %+v", m)
	}
	if m.OS != "linux" || m.Arch != "amd64" {
		t.Fatalf("unexpected platform: %s/%s", m.OS, m.Arch)
	}
	if len(m.WorkspaceRoots) != 1 || m.WorkspaceRoots[0] != "/workspace" {
		t.Fatalf("unexpected roots: %v", m.WorkspaceRoots)
	}
	if !m.Network || m.InstallPolicy != InstallPolicyAdmin {
		t.Fatalf("unexpected policy: network=%v install=%q", m.Network, m.InstallPolicy)
	}
	if len(m.Capabilities) != len(DefaultProbeCommands) {
		t.Fatalf("got %d capabilities, want %d", len(m.Capabilities), len(DefaultProbeCommands))
	}
	for i, want := range DefaultProbeCommands {
		if m.Capabilities[i].Name != want.Name {
			t.Fatalf("capability %d = %q, want %q", i, m.Capabilities[i].Name, want.Name)
		}
	}
	jq, ok := m.CapabilityByName("jq")
	if !ok || !jq.Available || jq.Path != "/fake/bin/jq" || jq.Version != "jq-1.7.1" || jq.Source != "path" {
		t.Fatalf("unexpected jq capability: %+v", jq)
	}
	pdftotext, ok := m.CapabilityByName("pdftotext")
	if !ok || pdftotext.Available || pdftotext.Path != "" {
		t.Fatalf("unexpected pdftotext capability: %+v", pdftotext)
	}
	if len(versionCalls) != 2 {
		t.Fatalf("version calls = %v, want jq and git only", versionCalls)
	}
	if m.Revision == "" || m.GeneratedAt.IsZero() {
		t.Fatalf("manifest missing revision/generated_at: %+v", m)
	}
}

func TestProberCachesUntilTTL(t *testing.T) {
	now := time.Unix(2000, 0)
	lookups := 0
	p := NewProber(ProbeOptions{
		Commands: []ProbeCommand{{Name: "jq"}},
		LookPath: func(string) (string, error) {
			lookups++
			return "/fake/jq", nil
		},
		RunVersion: nil,
		TTL:        time.Minute,
		Now:        func() time.Time { return now },
	})
	for i := 0; i < 3; i++ {
		if _, err := p.Manifest(context.Background()); err != nil {
			t.Fatalf("Manifest: %v", err)
		}
	}
	if lookups != 1 {
		t.Fatalf("lookups = %d, want 1 (cached)", lookups)
	}
	now = now.Add(2 * time.Minute)
	if _, err := p.Manifest(context.Background()); err != nil {
		t.Fatalf("Manifest after TTL: %v", err)
	}
	if lookups != 2 {
		t.Fatalf("lookups after TTL = %d, want 2", lookups)
	}
	if _, err := p.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if lookups != 3 {
		t.Fatalf("lookups after Refresh = %d, want 3", lookups)
	}
}

func TestProberRevisionTracksCapabilities(t *testing.T) {
	path := "/fake/jq"
	p := NewProber(ProbeOptions{
		Commands: []ProbeCommand{{Name: "jq"}},
		LookPath: func(string) (string, error) { return path, nil },
		TTL:      time.Minute,
	})
	first, err := p.Manifest(context.Background())
	if err != nil {
		t.Fatalf("Manifest: %v", err)
	}
	second, err := p.Refresh(context.Background())
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if first.Revision != second.Revision {
		t.Fatalf("revision changed without capability change: %q vs %q", first.Revision, second.Revision)
	}
	path = "/other/jq"
	third, err := p.Refresh(context.Background())
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if third.Revision == first.Revision {
		t.Fatalf("revision did not change after capability change")
	}
}

func TestManifestCloneIsolation(t *testing.T) {
	p := NewProber(ProbeOptions{
		Commands: []ProbeCommand{{Name: "jq"}},
		LookPath: fakeLookPath(map[string]string{"jq": "/fake/jq"}),
		Roots:    []string{"/workspace"},
	})
	m, err := p.Manifest(context.Background())
	if err != nil {
		t.Fatalf("Manifest: %v", err)
	}
	m.WorkspaceRoots[0] = "/mutated"
	m.Capabilities[0].Name = "mutated"
	again, err := p.Manifest(context.Background())
	if err != nil {
		t.Fatalf("Manifest: %v", err)
	}
	if again.WorkspaceRoots[0] != "/workspace" || again.Capabilities[0].Name != "jq" {
		t.Fatalf("cache was mutated through returned manifest: %+v", again)
	}
}
