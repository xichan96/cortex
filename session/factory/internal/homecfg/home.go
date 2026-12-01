// Package homecfg resolves the agent-home layout used by session's session
// factory: ~/.cortex plus <cwd>/.cortex trust decision, system prompts, context
// files, skill roots, resource discovery, and the opt-in settings/MCP overlay.
//
// The factory keeps an *Env for the lifetime of its sessions. Env is
// intentionally read-only after construction: sessions share the same context
// files and skill roots.
package homecfg

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/xichan96/cortex/agent/home"
	"github.com/xichan96/cortex/pkg/logger"
	"github.com/xichan96/cortex/session/config"
	"github.com/xichan96/cortex/session/statedir"
)

// Resource scopes mirror home.ContextFile.Scope.
const (
	ResourceScopeUser    = "user"
	ResourceScopeProject = "project"
)

// Resource is one discovered agent-home resource.
//
// Prompts and Agents point at individual *.md files. Plugins point at their
// installation directory; Version and Manifest are only populated for plugins.
type Resource struct {
	Name  string
	Path  string
	Scope string
	// Version comes from the plugin manifest and is empty when absent.
	Version string
	// Manifest is the plugin manifest path. It is empty when the plugin
	// directory has no cortex-pack.json / plugin.json / package.json.
	Manifest string
}

// HomeResources is the resource snapshot discovered from the agent home and,
// when the project is trusted, <cwd>/.cortex.
//
// It is additive to Env: nothing consumes it yet, so resource discovery
// cannot change session behavior. Secrets are never read: AuthPath and
// MCPAuthPath are recorded as locations only.
type HomeResources struct {
	// Prompts and Agents are priority-ordered: project entries come first,
	// then user entries whose name is not overridden. Duplicate names produce a
	// warning diagnostic.
	Prompts []Resource
	Agents  []Resource
	// Plugins follows the same priority order. Directories without a manifest
	// are still recorded (Name falls back to the directory name) with a warning.
	Plugins []Resource

	MemoryUserDir string
	// MemoryProjectDir is empty unless the project is trusted.
	MemoryProjectDir string

	// Models is the parsed ~/.cortex/models.json. A missing file yields nil; a
	// malformed file yields nil plus a warning diagnostic.
	Models map[string]any

	AuthPath    string
	MCPAuthPath string

	Diagnostics []home.Diagnostic
}

// Env is the resolved agent-home state. Fields are private so callers use the
// narrow accessors instead of depending on the layout internals.
type Env struct {
	paths    home.Paths
	resolved *home.Resolved
	context  []home.ContextFile

	systemPrompt       string
	appendSystemPrompt string
	trusted            bool

	resources HomeResources
}

// Load resolves the ~/.cortex + <cwd>/.cortex layout and loads the project
// layers. A nil result means cfg.Enabled is false.
//
// Project-provided executable resources (settings, skills, SYSTEM.md) are only
// loaded when the trust decision is TrustAllowed. The decision follows the
// agent/home order — CLI override > TrustHandler > trust.json > ProjectTrust —
// evaluated in non-interactive mode, so "ask" and "never" both deny unless an
// override or handler says otherwise. Trust resolution failures are
// fail-closed: they deny project resources but never fail factory construction.
// Context files are content, not executable resources, and load regardless of
// trust (design §2.3).
func Load(cfg config.HomeConfig) (*Env, error) {
	if !cfg.Enabled {
		return nil, nil
	}

	paths, err := home.Resolve(home.Options{
		Home:       cfg.Root,
		CWD:        cfg.CWD,
		SessionDir: cfg.SessionDir,
	})
	if err != nil {
		return nil, fmt.Errorf("resolve agent home: %w", err)
	}

	trusted := resolveProjectTrust(cfg, paths)
	resolved, err := home.LoadPaths(paths, home.LoadOptions{ProjectUntrusted: !trusted})
	if err != nil {
		return nil, fmt.Errorf("load agent settings: %w", err)
	}
	for _, d := range resolved.Diagnostics {
		logger.Warn("[session] agent home setting", slog.String("diagnostic", d.Error()))
	}

	contextFiles, diags, err := home.LoadContextFiles(context.Background(), paths)
	if err != nil {
		return nil, fmt.Errorf("load agent context: %w", err)
	}
	for _, d := range diags {
		logger.Warn("[session] agent home context", slog.String("diagnostic", d.Error()))
	}

	systemPrompt, appendPrompt := loadHomeSystemPrompts(paths, trusted)
	resources := loadHomeResources(paths, trusted)
	for _, d := range resources.Diagnostics {
		if d.Severity >= home.SeverityWarning {
			logger.Warn("[session] agent home resource", slog.String("diagnostic", d.Error()))
		}
	}
	return &Env{
		paths:              paths,
		resolved:           resolved,
		context:            contextFiles,
		systemPrompt:       systemPrompt,
		appendSystemPrompt: appendPrompt,
		trusted:            trusted,
		resources:          resources,
	}, nil
}

// Trusted reports whether project-provided executable resources were allowed.
func (e *Env) Trusted() bool {
	return e != nil && e.trusted
}

// SystemPrompt is the USER-level SYSTEM.md content overridden by the trusted
// project file, or "".
func (e *Env) SystemPrompt() string {
	if e == nil {
		return ""
	}
	return e.systemPrompt
}

// AppendSystemPrompt is the USER-level APPEND_SYSTEM.md content overridden by
// the trusted project file, or "".
func (e *Env) AppendSystemPrompt() string {
	if e == nil {
		return ""
	}
	return e.appendSystemPrompt
}

// ContextFiles returns the loaded AGENTS.md-style context files.
func (e *Env) ContextFiles() []home.ContextFile {
	if e == nil {
		return nil
	}
	return e.context
}

// Resources returns the discovered resource snapshot.
func (e *Env) Resources() HomeResources {
	if e == nil {
		return HomeResources{}
	}
	return e.resources
}

// SessionsDir is the home-provided session directory, or "".
func (e *Env) SessionsDir() string {
	if e == nil {
		return ""
	}
	return e.paths.SessionsDir
}

// CWD is the resolved workspace directory, or "".
func (e *Env) CWD() string {
	if e == nil {
		return ""
	}
	return e.paths.CWD
}

// Root is the resolved agent home root, or "".
func (e *Env) Root() string {
	if e == nil {
		return ""
	}
	return e.paths.Root
}

// SkillRoots returns the home-provided skill roots in priority order. The
// caller appends them after explicitly configured roots, so config still wins
// on name collisions (LoadSkillsFromDirs is first-wins).
func (e *Env) SkillRoots() []string {
	if e == nil {
		return nil
	}
	roots := []string{
		e.paths.SkillsDir,
		filepath.Join(e.paths.CWD, ".agents", "skills"),
	}
	if userHome, err := os.UserHomeDir(); err == nil {
		roots = append(roots, filepath.Join(userHome, ".agents", "skills"))
	}
	if e.trusted {
		roots = append(roots, e.paths.ProjectSkillsDir)
	}

	// Only existing directories: the skill loader warns for every missing root,
	// and most users will not have every conventional location populated.
	existing := make([]string, 0, len(roots))
	for _, root := range roots {
		if info, err := os.Stat(root); err == nil && info.IsDir() {
			existing = append(existing, root)
		}
	}
	return existing
}

// RenderContext renders context files as <project_instructions> blocks,
// skipping any content already present verbatim in existing.
func RenderContext(files []home.ContextFile, existing string) string {
	var b strings.Builder
	for _, cf := range files {
		content := strings.TrimSpace(cf.Content)
		if content == "" || strings.Contains(existing, content) {
			continue
		}
		b.WriteString("\n\n<project_instructions path=\"")
		b.WriteString(html.EscapeString(cf.Path))
		b.WriteString("\">\n")
		b.WriteString(content)
		b.WriteString("\n</project_instructions>")
	}
	return b.String()
}

// AppendUniqueStrings appends the non-empty values not already present.
func AppendUniqueStrings(dst []string, values ...string) []string {
	seen := make(map[string]struct{}, len(dst)+len(values))
	for _, v := range dst {
		seen[v] = struct{}{}
	}
	for _, v := range values {
		if v == "" {
			continue
		}
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		dst = append(dst, v)
	}
	return dst
}

// resolveProjectTrust evaluates the trust decision chain for the resolved
// workspace. Any error or unresolved (TrustUnknown) decision fails closed to
// untrusted: project resources are skipped and a warning is logged, but the
// factory is still constructed with user-level resources.
func resolveProjectTrust(cfg config.HomeConfig, paths home.Paths) bool {
	decision, err := home.ResolveTrust(context.Background(), home.TrustRequest{
		CWD:     paths.CWD,
		Reasons: projectTrustReasons(paths),
		Mode:    home.TrustModeNonInteractive,
	}, home.NewFileTrustStore(paths.TrustPath), home.TrustOptions{
		CLIOverride:   cfg.TrustOverride,
		Handler:       cfg.TrustHandler,
		DefaultPolicy: home.ParseTrustPolicy(cfg.ProjectTrust),
	})
	if err != nil {
		logger.Warn("[session] project trust resolution failed; loading user resources only",
			slog.String("cwd", paths.CWD), slog.String("error", err.Error()))
		return false
	}
	switch decision {
	case home.TrustAllowed:
		return true
	case home.TrustDenied:
		return false
	default:
		logger.Warn("[session] project trust unresolved; loading user resources only",
			slog.String("cwd", paths.CWD))
		return false
	}
}

// projectTrustReasons lists the project-provided executable resources that
// actually exist for this workspace. The list is informational (handlers and
// prompts show it) and does not influence the default decision.
func projectTrustReasons(paths home.Paths) []string {
	candidates := []string{
		paths.ProjectSettingsPath,
		paths.ProjectMCPPath,
		paths.ProjectSkillsDir,
		paths.ProjectPromptsDir,
		paths.ProjectAgentsDir,
		paths.ProjectPluginsDir,
		paths.ProjectSystemPromptPath,
		paths.ProjectAppendSystemPromptPath,
	}
	reasons := make([]string, 0, len(candidates))
	for _, p := range candidates {
		if p == "" {
			continue
		}
		if _, err := os.Stat(p); err == nil {
			reasons = append(reasons, p)
		}
	}
	return reasons
}

// loadHomeSystemPrompts reads SYSTEM.md / APPEND_SYSTEM.md. A trusted project
// file replaces the user-level file of the same name; files are never merged.
func loadHomeSystemPrompts(paths home.Paths, trusted bool) (systemPrompt, appendPrompt string) {
	systemPrompt = readOptionalFile(paths.SystemPromptPath)
	appendPrompt = readOptionalFile(paths.AppendSystemPromptPath)

	if trusted {
		if p := readOptionalFile(paths.ProjectSystemPromptPath); p != "" {
			systemPrompt = p
		}
		if p := readOptionalFile(paths.ProjectAppendSystemPromptPath); p != "" {
			appendPrompt = p
		}
	}
	return systemPrompt, appendPrompt
}

func readOptionalFile(path string) string {
	if path == "" {
		return ""
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			logger.Warn("[session] read agent home file",
				slog.String("path", path), slog.String("error", err.Error()))
		}
		return ""
	}
	return strings.TrimSpace(string(data))
}

// loadHomeResources discovers prompts, agents, plugins, models, memory roots,
// and auth locations for the resolved layout. It never fails: missing
// directories are skipped silently and unreadable/broken files become warning
// diagnostics on the returned snapshot.
//
// Project resources are only discovered when trusted. Discovery only looks at
// the current cwd's .cortex directory — there is no upward search.
func loadHomeResources(paths home.Paths, trusted bool) HomeResources {
	var res HomeResources
	res.MemoryUserDir = paths.MemoryDir
	res.AuthPath = paths.AuthPath
	res.MCPAuthPath = paths.MCPAuthPath

	userPrompts, diags := discoverMarkdownResources(paths.PromptsDir, ResourceScopeUser)
	res.Diagnostics = append(res.Diagnostics, diags...)
	userAgents, diags := discoverMarkdownResources(paths.AgentsDir, ResourceScopeUser)
	res.Diagnostics = append(res.Diagnostics, diags...)
	userPlugins, diags := discoverPlugins(paths.PluginsDir, ResourceScopeUser)
	res.Diagnostics = append(res.Diagnostics, diags...)

	var projectPrompts, projectAgents, projectPlugins []Resource
	if trusted {
		res.MemoryProjectDir = paths.ProjectMemoryDir

		projectPrompts, diags = discoverMarkdownResources(paths.ProjectPromptsDir, ResourceScopeProject)
		res.Diagnostics = append(res.Diagnostics, diags...)
		projectAgents, diags = discoverMarkdownResources(paths.ProjectAgentsDir, ResourceScopeProject)
		res.Diagnostics = append(res.Diagnostics, diags...)
		projectPlugins, diags = discoverPlugins(paths.ProjectPluginsDir, ResourceScopeProject)
		res.Diagnostics = append(res.Diagnostics, diags...)
	}

	res.Prompts, diags = mergeResources(userPrompts, projectPrompts)
	res.Diagnostics = append(res.Diagnostics, diags...)
	res.Agents, diags = mergeResources(userAgents, projectAgents)
	res.Diagnostics = append(res.Diagnostics, diags...)
	res.Plugins, diags = mergeResources(userPlugins, projectPlugins)
	res.Diagnostics = append(res.Diagnostics, diags...)

	res.Models, diags = loadHomeModels(paths.ModelsPath)
	res.Diagnostics = append(res.Diagnostics, diags...)
	return res
}

// discoverMarkdownResources lists *.md files in dir. Names are the file base
// name without the extension. A missing directory is not an error (most homes
// do not populate every resource kind); an unreadable one is a warning.
func discoverMarkdownResources(dir, scope string) ([]Resource, []home.Diagnostic) {
	if dir == "" {
		return nil, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, []home.Diagnostic{{
			File:     dir,
			Layer:    resourceScopeLayer(scope),
			Severity: home.SeverityWarning,
			Reason:   "read resource directory: " + err.Error(),
		}}
	}

	resources := make([]Resource, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || strings.HasPrefix(name, ".") || !strings.EqualFold(filepath.Ext(name), ".md") {
			continue
		}
		resources = append(resources, Resource{
			Name:  strings.TrimSuffix(name, filepath.Ext(name)),
			Path:  filepath.Join(dir, name),
			Scope: scope,
		})
	}
	return resources, nil
}

// pluginManifestFiles are the accepted manifests, in precedence order.
var pluginManifestFiles = []string{"cortex-pack.json", "plugin.json", "package.json"}

// pluginManifest is the subset of a plugin manifest session currently understands.
type pluginManifest struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// discoverPlugins treats every non-hidden subdirectory of dir as a plugin.
// The first manifest in pluginManifestFiles supplies name/version; a directory
// without any manifest is still recorded, with a warning.
func discoverPlugins(dir, scope string) ([]Resource, []home.Diagnostic) {
	if dir == "" {
		return nil, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, []home.Diagnostic{{
			File:     dir,
			Layer:    resourceScopeLayer(scope),
			Severity: home.SeverityWarning,
			Reason:   "read plugin directory: " + err.Error(),
		}}
	}

	layer := resourceScopeLayer(scope)
	resources := make([]Resource, 0, len(entries))
	var diags []home.Diagnostic
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() || strings.HasPrefix(name, ".") {
			continue
		}
		pluginDir := filepath.Join(dir, name)
		res := Resource{Name: name, Path: pluginDir, Scope: scope}

		manifestPath := findPluginManifest(pluginDir)
		if manifestPath == "" {
			diags = append(diags, home.Diagnostic{
				File:     pluginDir,
				Key:      name,
				Layer:    layer,
				Severity: home.SeverityWarning,
				Reason:   "plugin directory has no manifest (cortex-pack.json, plugin.json, or package.json)",
			})
			resources = append(resources, res)
			continue
		}

		res.Manifest = manifestPath
		manifest, manifestDiags := readPluginManifest(manifestPath, scope)
		diags = append(diags, manifestDiags...)
		if manifest != nil {
			if manifest.Name != "" {
				res.Name = manifest.Name
			}
			res.Version = manifest.Version
		}
		resources = append(resources, res)
	}
	return resources, diags
}

func findPluginManifest(pluginDir string) string {
	for _, name := range pluginManifestFiles {
		path := filepath.Join(pluginDir, name)
		if info, err := os.Stat(path); err == nil && !info.IsDir() {
			return path
		}
	}
	return ""
}

// readPluginManifest parses one manifest. A broken manifest is a warning, not
// a fatal error: the plugin is still recorded with its directory name.
func readPluginManifest(path, scope string) (*pluginManifest, []home.Diagnostic) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, []home.Diagnostic{{
			File:     path,
			Layer:    resourceScopeLayer(scope),
			Severity: home.SeverityWarning,
			Reason:   "read plugin manifest: " + err.Error(),
		}}
	}
	var manifest pluginManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return nil, []home.Diagnostic{{
			File:     path,
			Layer:    resourceScopeLayer(scope),
			Severity: home.SeverityWarning,
			Reason:   "parse plugin manifest: " + err.Error(),
		}}
	}
	return &manifest, nil
}

// mergeResources applies project-over-user precedence by Name. The result is
// project entries first (source order, already filesystem-sorted), then the
// user entries that were not overridden. A shadowed user entry produces an
// informational warning naming both paths.
func mergeResources(user, project []Resource) ([]Resource, []home.Diagnostic) {
	if len(project) == 0 {
		return user, nil
	}
	userByName := make(map[string]Resource, len(user))
	for _, r := range user {
		userByName[r.Name] = r
	}

	var diags []home.Diagnostic
	overridden := make(map[string]struct{}, len(project))
	for _, p := range project {
		userRes, ok := userByName[p.Name]
		if !ok {
			continue
		}
		overridden[p.Name] = struct{}{}
		diags = append(diags, home.Diagnostic{
			File:     userRes.Path,
			Key:      p.Name,
			Layer:    home.LayerProject,
			Severity: home.SeverityWarning,
			Reason:   "overridden by project resource " + p.Path,
		})
	}

	merged := make([]Resource, 0, len(project)+len(user))
	merged = append(merged, project...)
	for _, r := range user {
		if _, ok := overridden[r.Name]; ok {
			continue
		}
		merged = append(merged, r)
	}
	return merged, diags
}

// loadHomeModels parses <agent-dir>/models.json. It records locations only for
// auth files and never reads them.
func loadHomeModels(path string) (map[string]any, []home.Diagnostic) {
	if path == "" {
		return nil, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, []home.Diagnostic{{
			File:     path,
			Layer:    home.LayerUser,
			Severity: home.SeverityWarning,
			Reason:   "read models.json: " + err.Error(),
		}}
	}
	var models map[string]any
	if err := json.Unmarshal(data, &models); err != nil {
		return nil, []home.Diagnostic{{
			File:     path,
			Layer:    home.LayerUser,
			Severity: home.SeverityWarning,
			Reason:   "parse models.json: " + err.Error(),
		}}
	}
	return models, nil
}

func resourceScopeLayer(scope string) home.Layer {
	if scope == ResourceScopeUser {
		return home.LayerUser
	}
	return home.LayerProject
}

// defaultMemoryPersistDirectory mirrors the DefaultConfig value. It is spelled
// out here so the home-settings overlay can tell "host chose this directory"
// apart from "nobody configured one".
const defaultMemoryPersistDirectory = statedir.SessionsDir

// ApplySettings folds the merged agent-home settings into cfg. It is the
// opt-in bridge between Load and the factory's normal resolution: without
// HomeConfig.ApplySettings the config is left untouched, and every value
// explicitly set by the host wins over the home layer.
//
// Nothing here is fatal. A malformed file or a bad entry becomes a warning
// diagnostic and construction continues with the remaining values.
func ApplySettings(cfg *config.Config, env *Env) []home.Diagnostic {
	if cfg == nil || env == nil || !cfg.Home.ApplySettings {
		return nil
	}

	if env.resolved != nil {
		settings := env.resolved.Settings
		if cfg.DefaultModel == "" {
			cfg.DefaultModel = settings.DefaultModel
		}
		if cfg.DefaultProvider == "" {
			cfg.DefaultProvider = settings.DefaultProvider
		}
		// Only an empty host selection inherits settings.tools.default. The
		// modifier semantics ("+name"/"-name") are resolved here because the
		// fallback selection is empty: a list of modifiers alone yields just the
		// added tools.
		if len(cfg.Tools.Allowed) == 0 {
			if tools := home.ResolveDefaultTools(settings.Tools.Default, nil); len(tools) > 0 {
				cfg.Tools.Allowed = tools
			}
		}
	}

	// A host-selected session directory (Home.SessionDir) replaces the built-in
	// default persist directory, but never a path the host set explicitly on
	// Memory.PersistDirectory.
	if dir := strings.TrimSpace(cfg.Home.SessionDir); dir != "" && isDefaultMemoryPersistDirectory(cfg.Memory.PersistDirectory) {
		cfg.Memory.PersistDirectory = dir
	}

	return applyHomeMCPServers(cfg, env)
}

// isDefaultMemoryPersistDirectory reports whether dir is unset or still the
// DefaultConfig value, i.e. a path the host did not choose.
func isDefaultMemoryPersistDirectory(dir string) bool {
	d := strings.TrimSpace(dir)
	if d == "" {
		return true
	}
	return filepath.Clean(d) == filepath.Clean(defaultMemoryPersistDirectory)
}

// homeMCPFile is the on-disk mcp.json shape. Unknown per-server fields are
// ignored; only the fields session.Config understands are mapped.
type homeMCPFile struct {
	MCPServers map[string]json.RawMessage `json:"mcpServers"`
}

type homeMCPServerEntry struct {
	Command string            `json:"command"`
	Args    []string          `json:"args"`
	Env     map[string]string `json:"env"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
	Type    string            `json:"type"`
	// Enabled defaults to true; an explicit false keeps the server out of the
	// factory's connection loop while preserving the declaration.
	Enabled *bool `json:"enabled"`
}

// applyHomeMCPServers merges ~/.cortex/mcp.json and, when the project is
// trusted, <cwd>/.cortex/mcp.json into cfg.MCP. Project entries replace user
// entries of the same name; a server already declared by the host is left
// untouched (host explicit values win). Any discovered server enables cfg.MCP.
func applyHomeMCPServers(cfg *config.Config, env *Env) []home.Diagnostic {
	var diags []home.Diagnostic

	servers := map[string]config.MCPServerConfig{}
	userServers, userDiags := loadHomeMCPFile(env.paths.MCPPath, home.LayerUser)
	diags = append(diags, userDiags...)
	for name, server := range userServers {
		servers[name] = server
	}
	if env.trusted {
		projectServers, projectDiags := loadHomeMCPFile(env.paths.ProjectMCPPath, home.LayerProject)
		diags = append(diags, projectDiags...)
		for name, server := range projectServers {
			servers[name] = server
		}
	}
	if len(servers) == 0 {
		return diags
	}

	if cfg.MCP.Servers == nil {
		cfg.MCP.Servers = make(map[string]config.MCPServerConfig, len(servers))
	}
	for name, server := range servers {
		if _, exists := cfg.MCP.Servers[name]; exists {
			continue
		}
		cfg.MCP.Servers[name] = server
	}
	cfg.MCP.Enabled = true
	return diags
}

// loadHomeMCPFile reads one mcp.json. A missing or empty file is not an error;
// malformed JSON or invalid entries yield warning diagnostics.
func loadHomeMCPFile(path string, layer home.Layer) (map[string]config.MCPServerConfig, []home.Diagnostic) {
	if strings.TrimSpace(path) == "" {
		return nil, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, []home.Diagnostic{{
			File: path, Layer: layer, Severity: home.SeverityWarning,
			Reason: fmt.Sprintf("read failed: %v", err),
		}}
	}
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, nil
	}

	var file homeMCPFile
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, []home.Diagnostic{{
			File: path, Layer: layer, Severity: home.SeverityWarning,
			Reason: fmt.Sprintf("invalid JSON: %v", err),
		}}
	}

	names := make([]string, 0, len(file.MCPServers))
	for name := range file.MCPServers {
		names = append(names, name)
	}
	sort.Strings(names)

	servers := make(map[string]config.MCPServerConfig, len(file.MCPServers))
	var diags []home.Diagnostic
	for _, name := range names {
		server, err := decodeHomeMCPServer(file.MCPServers[name])
		if err != nil {
			diags = append(diags, home.Diagnostic{
				File: path, Key: "mcpServers." + name, Layer: layer,
				Severity: home.SeverityWarning, Reason: err.Error(),
			})
			continue
		}
		servers[name] = server
	}
	return servers, diags
}

func decodeHomeMCPServer(raw json.RawMessage) (config.MCPServerConfig, error) {
	var entry homeMCPServerEntry
	if err := json.Unmarshal(raw, &entry); err != nil {
		return config.MCPServerConfig{}, fmt.Errorf("expected an object with command/url: %w", err)
	}
	command := strings.TrimSpace(entry.Command)
	url := strings.TrimSpace(entry.URL)
	if command == "" && url == "" {
		return config.MCPServerConfig{}, errors.New("server has neither command nor url")
	}

	server := config.MCPServerConfig{
		Type:    normalizeHomeMCPTransport(entry.Type, command, url),
		URL:     url,
		Command: command,
		Args:    entry.Args,
		Env:     entry.Env,
		Headers: entry.Headers,
		Enabled: true,
	}
	if entry.Enabled != nil {
		server.Enabled = *entry.Enabled
	}
	return server, nil
}

// normalizeHomeMCPTransport maps the mcp.json "type" spelling onto the
// transport names session's MCP client accepts. When type is omitted it is
// inferred: a URL means streamable HTTP, a bare command means stdio.
func normalizeHomeMCPTransport(raw, command, url string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		if url == "" && command != "" {
			return "stdio"
		}
		return "httpStreamable"
	case "remote", "http", "https", "httpstreamable", "streamable", "streamable-http":
		return "httpStreamable"
	case "sse":
		return "sse"
	case "stdio", "local":
		return "stdio"
	default:
		return strings.TrimSpace(raw)
	}
}
