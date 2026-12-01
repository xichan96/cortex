package factory

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xichan96/cortex/agent/home"
	agentskills "github.com/xichan96/cortex/agent/skills"
)

func resourceByName(resources []Resource, name string) (Resource, bool) {
	for _, r := range resources {
		if r.Name == name {
			return r, true
		}
	}
	return Resource{}, false
}

func hasDiagnostic(diags []home.Diagnostic, substr string) bool {
	for _, d := range diags {
		if strings.Contains(d.Error(), substr) {
			return true
		}
	}
	return false
}

func TestHomeResources_PromptsAndAgentsProjectOverride(t *testing.T) {
	root, cwd := t.TempDir(), t.TempDir()
	writeTestFile(t, filepath.Join(root, "prompts", "review.md"), "user review")
	writeTestFile(t, filepath.Join(root, "prompts", "plan.md"), "user plan")
	writeTestFile(t, filepath.Join(root, "agents", "helper.md"), "user helper")
	writeTestFile(t, filepath.Join(cwd, ".cortex", "prompts", "review.md"), "project review")
	writeTestFile(t, filepath.Join(cwd, ".cortex", "agents", "helper.md"), "project helper")

	env := newApplySettingsEnv(t, root, cwd, "always")
	res := env.Resources

	review, ok := resourceByName(res.Prompts, "review")
	if !ok {
		t.Fatalf("prompts = %v, want review", res.Prompts)
	}
	if review.Scope != ResourceScopeProject || review.Path != filepath.Join(cwd, ".cortex", "prompts", "review.md") {
		t.Errorf("review = %+v, want trusted project prompt", review)
	}
	plan, ok := resourceByName(res.Prompts, "plan")
	if !ok {
		t.Fatalf("prompts = %v, want plan", res.Prompts)
	}
	if plan.Scope != ResourceScopeUser || plan.Path != filepath.Join(root, "prompts", "plan.md") {
		t.Errorf("plan = %+v, want user prompt", plan)
	}
	if len(res.Prompts) != 2 {
		t.Errorf("prompts = %v, want exactly user+project merge without duplicates", res.Prompts)
	}
	if res.Prompts[0].Name != "review" || res.Prompts[0].Scope != ResourceScopeProject {
		t.Errorf("prompts[0] = %+v, want project entry first", res.Prompts[0])
	}

	helper, ok := resourceByName(res.Agents, "helper")
	if !ok {
		t.Fatalf("agents = %v, want helper", res.Agents)
	}
	if helper.Scope != ResourceScopeProject || helper.Path != filepath.Join(cwd, ".cortex", "agents", "helper.md") {
		t.Errorf("helper = %+v, want project agent", helper)
	}
	if len(res.Agents) != 1 {
		t.Errorf("agents = %v, want only the project override", res.Agents)
	}

	if !hasDiagnostic(res.Diagnostics, "overridden by project resource") {
		t.Errorf("diagnostics = %v, want override warning", res.Diagnostics)
	}
}

func TestHomeResources_PluginManifests(t *testing.T) {
	root, cwd := t.TempDir(), t.TempDir()
	writeTestFile(t, filepath.Join(root, "plugins", "acme", "cortex-pack.json"),
		`{"name":"acme-tools","version":"1.2.0"}`)
	writeTestFile(t, filepath.Join(root, "plugins", "plug", "plugin.json"),
		`{"name":"plug-b","version":"0.1.0"}`)
	writeTestFile(t, filepath.Join(root, "plugins", "pkg", "package.json"),
		`{"name":"pkg-c","version":"2.0.0"}`)
	writeTestFile(t, filepath.Join(root, "plugins", "multi", "plugin.json"),
		`{"name":"wrong-name","version":"0.0.1"}`)
	writeTestFile(t, filepath.Join(root, "plugins", "multi", "cortex-pack.json"),
		`{"name":"multi-pack","version":"3.0.0"}`)
	if err := os.MkdirAll(filepath.Join(root, "plugins", "bare"), 0o755); err != nil {
		t.Fatal(err)
	}
	// A project plugin whose manifest name collides with a user plugin wins.
	writeTestFile(t, filepath.Join(cwd, ".cortex", "plugins", "project-acme", "plugin.json"),
		`{"name":"acme-tools","version":"9.9.9"}`)

	env := newApplySettingsEnv(t, root, cwd, "always")
	res := env.Resources

	acme, ok := resourceByName(res.Plugins, "acme-tools")
	if !ok {
		t.Fatalf("plugins = %v, want acme-tools", res.Plugins)
	}
	if acme.Scope != ResourceScopeProject || acme.Version != "9.9.9" {
		t.Errorf("acme = %+v, want project override version 9.9.9", acme)
	}
	if acme.Path != filepath.Join(cwd, ".cortex", "plugins", "project-acme") {
		t.Errorf("acme path = %q, want project plugin dir", acme.Path)
	}
	if acme.Manifest != filepath.Join(cwd, ".cortex", "plugins", "project-acme", "plugin.json") {
		t.Errorf("acme manifest = %q, want plugin.json", acme.Manifest)
	}

	for name, wantVersion := range map[string]string{"plug-b": "0.1.0", "pkg-c": "2.0.0", "multi-pack": "3.0.0"} {
		plugin, ok := resourceByName(res.Plugins, name)
		if !ok {
			t.Fatalf("plugins = %v, want %s", res.Plugins, name)
		}
		if plugin.Version != wantVersion {
			t.Errorf("%s version = %q, want %q", name, plugin.Version, wantVersion)
		}
		if plugin.Scope != ResourceScopeUser {
			t.Errorf("%s scope = %q, want user", name, plugin.Scope)
		}
	}

	bare, ok := resourceByName(res.Plugins, "bare")
	if !ok {
		t.Fatalf("plugins = %v, want bare directory recorded despite missing manifest", res.Plugins)
	}
	if bare.Version != "" || bare.Manifest != "" {
		t.Errorf("bare = %+v, want no manifest metadata", bare)
	}
	if !hasDiagnostic(res.Diagnostics, "has no manifest") {
		t.Errorf("diagnostics = %v, want missing-manifest warning", res.Diagnostics)
	}
}

func TestHomeResources_Models(t *testing.T) {
	t.Run("valid", func(t *testing.T) {
		root, cwd := t.TempDir(), t.TempDir()
		writeTestFile(t, filepath.Join(root, "models.json"),
			`{"anthropic":{"models":{"claude-test":{"context_window":200000}}}}`)

		env := newApplySettingsEnv(t, root, cwd, "always")
		providers, ok := env.Resources.Models["anthropic"].(map[string]any)
		if !ok {
			t.Fatalf("models = %v, want parsed anthropic entry", env.Resources.Models)
		}
		models, ok := providers["models"].(map[string]any)
		if !ok {
			t.Fatalf("anthropic = %v, want models map", providers)
		}
		if _, ok := models["claude-test"]; !ok {
			t.Errorf("models = %v, want claude-test", models)
		}
		if hasDiagnostic(env.Resources.Diagnostics, "models.json") {
			t.Errorf("diagnostics = %v, want none for a valid file", env.Resources.Diagnostics)
		}
	})

	t.Run("invalid", func(t *testing.T) {
		root, cwd := t.TempDir(), t.TempDir()
		writeTestFile(t, filepath.Join(root, "models.json"), `{"anthropic":`)

		env, err := loadHomeEnv(HomeConfig{Enabled: true, Root: root, CWD: cwd, ProjectTrust: "always"})
		if err != nil {
			t.Fatalf("loadHomeEnv must not fail on a broken models.json: %v", err)
		}
		if env.Resources.Models != nil {
			t.Errorf("models = %v, want nil for broken JSON", env.Resources.Models)
		}
		if !hasDiagnostic(env.Resources.Diagnostics, "parse models.json") {
			t.Errorf("diagnostics = %v, want parse warning", env.Resources.Diagnostics)
		}
	})

	t.Run("missing", func(t *testing.T) {
		root, cwd := t.TempDir(), t.TempDir()
		env := newApplySettingsEnv(t, root, cwd, "always")
		if env.Resources.Models != nil {
			t.Errorf("models = %v, want nil when models.json is absent", env.Resources.Models)
		}
		if hasDiagnostic(env.Resources.Diagnostics, "models.json") {
			t.Errorf("diagnostics = %v, want none for a missing file", env.Resources.Diagnostics)
		}
	})
}

func TestHomeResources_UntrustedSkipsProject(t *testing.T) {
	root, cwd := t.TempDir(), t.TempDir()
	writeTestFile(t, filepath.Join(root, "prompts", "review.md"), "user review")
	writeTestFile(t, filepath.Join(root, "agents", "user-agent.md"), "user agent")
	writeTestFile(t, filepath.Join(root, "plugins", "user-plugin", "plugin.json"),
		`{"name":"user-plugin","version":"1.0.0"}`)
	writeTestFile(t, filepath.Join(cwd, ".cortex", "prompts", "review.md"), "project review")
	writeTestFile(t, filepath.Join(cwd, ".cortex", "agents", "project-agent.md"), "project agent")
	writeTestFile(t, filepath.Join(cwd, ".cortex", "plugins", "project-plugin", "plugin.json"),
		`{"name":"project-plugin","version":"1.0.0"}`)

	env := newApplySettingsEnv(t, root, cwd, "never")
	res := env.Resources

	review, ok := resourceByName(res.Prompts, "review")
	if !ok {
		t.Fatalf("prompts = %v, want user review", res.Prompts)
	}
	if review.Scope != ResourceScopeUser {
		t.Errorf("review = %+v, want user scope when project is untrusted", review)
	}
	if len(res.Prompts) != 1 || len(res.Agents) != 1 || len(res.Plugins) != 1 {
		t.Errorf("resources = %d prompts/%d agents/%d plugins, want only the user layer",
			len(res.Prompts), len(res.Agents), len(res.Plugins))
	}
	if _, ok := resourceByName(res.Agents, "project-agent"); ok {
		t.Errorf("agents = %v, must not include project agents", res.Agents)
	}
	if _, ok := resourceByName(res.Plugins, "project-plugin"); ok {
		t.Errorf("plugins = %v, must not include project plugins", res.Plugins)
	}
	if res.MemoryProjectDir != "" {
		t.Errorf("memory project dir = %q, want empty when untrusted", res.MemoryProjectDir)
	}
	if hasDiagnostic(res.Diagnostics, "overridden by project resource") {
		t.Errorf("diagnostics = %v, no project override is possible when untrusted", res.Diagnostics)
	}
}

func TestHomeResources_MemoryAndAuthPaths(t *testing.T) {
	root, cwd := t.TempDir(), t.TempDir()
	// Auth files are recorded as locations only; their contents must never be read.
	writeTestFile(t, filepath.Join(root, "auth.json"), `{"api_key":"super-secret"}`)

	env := newApplySettingsEnv(t, root, cwd, "always")
	res := env.Resources

	if res.MemoryUserDir != filepath.Join(root, "memory") {
		t.Errorf("memory user dir = %q, want %q", res.MemoryUserDir, filepath.Join(root, "memory"))
	}
	if res.MemoryProjectDir != filepath.Join(cwd, ".cortex", "memory") {
		t.Errorf("memory project dir = %q, want %q", res.MemoryProjectDir, filepath.Join(cwd, ".cortex", "memory"))
	}
	if res.AuthPath != filepath.Join(root, "auth.json") {
		t.Errorf("auth path = %q, want %q", res.AuthPath, filepath.Join(root, "auth.json"))
	}
	if res.MCPAuthPath != filepath.Join(root, "mcp-auth.json") {
		t.Errorf("mcp auth path = %q, want %q", res.MCPAuthPath, filepath.Join(root, "mcp-auth.json"))
	}
	for _, d := range res.Diagnostics {
		if strings.Contains(d.Error(), "super-secret") {
			t.Fatalf("diagnostic leaked auth content: %s", d.Error())
		}
	}
}

// newApplySettingsEnv builds a home env for root/cwd with project trust always
// granted (or denied), matching what NewDinoFactory would resolve.
func newApplySettingsEnv(t *testing.T, root, cwd, trust string) *homeEnv {
	t.Helper()
	env, err := loadHomeEnv(HomeConfig{Enabled: true, Root: root, CWD: cwd, ProjectTrust: trust})
	if err != nil {
		t.Fatalf("loadHomeEnv: %v", err)
	}
	return env
}

func newApplySettingsConfig(root, cwd string) *Config {
	return &Config{
		Home: HomeConfig{
			Enabled:       true,
			ApplySettings: true,
			Root:          root,
			CWD:           cwd,
			ProjectTrust:  "always",
		},
	}
}

func assertStrings(t *testing.T, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

func TestApplyHomeSettings_DefaultsOnlyFillEmptyFields(t *testing.T) {
	root, cwd := t.TempDir(), t.TempDir()
	writeTestFile(t, filepath.Join(root, "settings.json"),
		`{"default_provider":"anthropic","default_model":"claude-test"}`)
	env := newApplySettingsEnv(t, root, cwd, "always")

	cfg := newApplySettingsConfig(root, cwd)
	if diags := applyHomeSettings(cfg, env); len(diags) != 0 {
		t.Fatalf("unexpected diagnostics: %v", diags)
	}
	if cfg.DefaultProvider != "anthropic" || cfg.DefaultModel != "claude-test" {
		t.Fatalf("defaults = %q/%q, want settings values", cfg.DefaultProvider, cfg.DefaultModel)
	}

	explicit := newApplySettingsConfig(root, cwd)
	explicit.DefaultProvider = "openai"
	explicit.DefaultModel = "host-model"
	applyHomeSettings(explicit, env)
	if explicit.DefaultProvider != "openai" || explicit.DefaultModel != "host-model" {
		t.Fatalf("host values overwritten: %q/%q", explicit.DefaultProvider, explicit.DefaultModel)
	}
}

func TestApplyHomeSettings_ToolsModifierSemantics(t *testing.T) {
	root, cwd := t.TempDir(), t.TempDir()
	writeTestFile(t, filepath.Join(root, "settings.json"),
		`{"tools":{"default":["Read","+Grep","-Bash"]}}`)
	env := newApplySettingsEnv(t, root, cwd, "always")

	cfg := newApplySettingsConfig(root, cwd)
	applyHomeSettings(cfg, env)
	assertStrings(t, cfg.Tools.Allowed, []string{"Read", "Grep"})

	explicit := newApplySettingsConfig(root, cwd)
	explicit.Tools.Allowed = []string{"Bash"}
	applyHomeSettings(explicit, env)
	assertStrings(t, explicit.Tools.Allowed, []string{"Bash"})
}

func TestApplyHomeSettings_SessionDir(t *testing.T) {
	root, cwd, sessionDir := t.TempDir(), t.TempDir(), t.TempDir()
	env := newApplySettingsEnv(t, root, cwd, "always")

	cfg := newApplySettingsConfig(root, cwd)
	cfg.Home.SessionDir = sessionDir
	cfg.Memory.PersistDirectory = defaultMemoryPersistDirectory
	applyHomeSettings(cfg, env)
	if cfg.Memory.PersistDirectory != sessionDir {
		t.Fatalf("persist dir = %q, want session dir %q", cfg.Memory.PersistDirectory, sessionDir)
	}

	hostPath := filepath.Join(t.TempDir(), "host.db")
	explicit := newApplySettingsConfig(root, cwd)
	explicit.Home.SessionDir = sessionDir
	explicit.Memory.PersistDirectory = hostPath
	applyHomeSettings(explicit, env)
	if explicit.Memory.PersistDirectory != hostPath {
		t.Fatalf("host persist dir overwritten: %q", explicit.Memory.PersistDirectory)
	}

	empty := newApplySettingsConfig(root, cwd)
	empty.Home.SessionDir = sessionDir
	applyHomeSettings(empty, env)
	if empty.Memory.PersistDirectory != sessionDir {
		t.Fatalf("empty persist dir = %q, want session dir", empty.Memory.PersistDirectory)
	}
}

func TestApplyHomeSettings_MCPMergeAndTrust(t *testing.T) {
	root, cwd := t.TempDir(), t.TempDir()
	writeTestFile(t, filepath.Join(root, "mcp.json"), `{"mcpServers":{
		"shared":{"url":"https://user.example/mcp","headers":{"X-Scope":"user"}},
		"user-only":{"command":"npx","args":["-y","srv"],"env":{"K":"V"}},
		"disabled":{"url":"https://user.example/disabled","enabled":false}
	}}`)
	writeTestFile(t, filepath.Join(cwd, ".cortex", "mcp.json"), `{"mcpServers":{
		"shared":{"url":"https://project.example/mcp","type":"sse"},
		"project-only":{"url":"https://project.example/only"}
	}}`)

	trusted := newApplySettingsEnv(t, root, cwd, "always")
	cfg := newApplySettingsConfig(root, cwd)
	if diags := applyHomeSettings(cfg, trusted); len(diags) != 0 {
		t.Fatalf("unexpected diagnostics: %v", diags)
	}
	if !cfg.MCP.Enabled {
		t.Fatal("MCP.Enabled = false, want true when servers are discovered")
	}
	if got := cfg.MCP.Servers["shared"]; got.URL != "https://project.example/mcp" || got.Type != "sse" {
		t.Fatalf("project must override user shared server, got %+v", got)
	}
	if got := cfg.MCP.Servers["user-only"]; got.Command != "npx" || got.Type != "stdio" || len(got.Args) != 2 || got.Env["K"] != "V" {
		t.Fatalf("user-only server = %+v", got)
	}
	if _, ok := cfg.MCP.Servers["project-only"]; !ok {
		t.Fatal("trusted project server missing")
	}
	if cfg.MCP.Servers["disabled"].Enabled {
		t.Fatal("inline enabled:false must be preserved")
	}

	untrusted := newApplySettingsEnv(t, root, cwd, "never")
	untrustedCfg := newApplySettingsConfig(root, cwd)
	applyHomeSettings(untrustedCfg, untrusted)
	if got := untrustedCfg.MCP.Servers["shared"]; got.URL != "https://user.example/mcp" {
		t.Fatalf("untrusted shared server = %+v, want user entry", got)
	}
	if _, ok := untrustedCfg.MCP.Servers["project-only"]; ok {
		t.Fatal("untrusted project MCP server must not load")
	}
	if untrustedCfg.MCP.Servers["disabled"].Enabled {
		t.Fatal("explicit enabled:false must survive decoding")
	}

	// Host-declared servers win over the home layer.
	hostCfg := newApplySettingsConfig(root, cwd)
	hostCfg.MCP.Servers = map[string]MCPServerConfig{
		"shared": {URL: "https://host.example/mcp", Enabled: true},
	}
	applyHomeSettings(hostCfg, trusted)
	if got := hostCfg.MCP.Servers["shared"].URL; got != "https://host.example/mcp" {
		t.Fatalf("host server overwritten by home layer: %q", got)
	}
}

func TestApplyHomeSettings_DisabledLeavesConfigUntouched(t *testing.T) {
	root, cwd := t.TempDir(), t.TempDir()
	writeTestFile(t, filepath.Join(root, "settings.json"),
		`{"default_provider":"anthropic","default_model":"claude-test","tools":{"default":["Grep"]}}`)
	writeTestFile(t, filepath.Join(root, "mcp.json"), `{"mcpServers":{"srv":{"url":"https://example/mcp"}}}`)
	env := newApplySettingsEnv(t, root, cwd, "always")

	cfg := &Config{Home: HomeConfig{Enabled: true, Root: root, CWD: cwd}}
	cfg.Home.SessionDir = "/tmp/sessions"
	if diags := applyHomeSettings(cfg, env); len(diags) != 0 {
		t.Fatalf("unexpected diagnostics: %v", diags)
	}
	if cfg.DefaultProvider != "" || cfg.DefaultModel != "" || cfg.Tools.Allowed != nil ||
		cfg.Memory.PersistDirectory != "" || cfg.MCP.Enabled || len(cfg.MCP.Servers) != 0 {
		t.Fatalf("config mutated with ApplySettings=false: %+v", cfg)
	}
}

func TestApplyHomeSettings_BadMCPJSONOnlyDiagnoses(t *testing.T) {
	root, cwd := t.TempDir(), t.TempDir()
	writeTestFile(t, filepath.Join(root, "settings.json"), `{"default_model":"claude-test"}`)
	writeTestFile(t, filepath.Join(root, "mcp.json"), `{"mcpServers":{`)
	env := newApplySettingsEnv(t, root, cwd, "always")

	cfg := newApplySettingsConfig(root, cwd)
	diags := applyHomeSettings(cfg, env)
	if len(diags) != 1 {
		t.Fatalf("diagnostics = %v, want one warning", diags)
	}
	if diags[0].Severity != home.SeverityWarning {
		t.Fatalf("severity = %v, want warning", diags[0].Severity)
	}
	// A broken MCP file must not block the settings that did parse.
	if cfg.DefaultModel != "claude-test" {
		t.Fatalf("default model = %q, want settings value despite bad mcp.json", cfg.DefaultModel)
	}
	if cfg.MCP.Enabled || len(cfg.MCP.Servers) != 0 {
		t.Fatalf("bad mcp.json leaked servers: %+v", cfg.MCP)
	}
}

func TestApplyHomeSettings_BadMCPEntryIsSkipped(t *testing.T) {
	root, cwd := t.TempDir(), t.TempDir()
	writeTestFile(t, filepath.Join(root, "mcp.json"), `{"mcpServers":{
		"good":{"url":"https://example/mcp"},
		"bad":"not-an-object",
		"empty":{}
	}}`)
	env := newApplySettingsEnv(t, root, cwd, "always")

	cfg := newApplySettingsConfig(root, cwd)
	diags := applyHomeSettings(cfg, env)
	if len(diags) != 2 {
		t.Fatalf("diagnostics = %v, want one per bad entry", diags)
	}
	if _, ok := cfg.MCP.Servers["good"]; !ok {
		t.Fatal("valid server must still load")
	}
	if len(cfg.MCP.Servers) != 1 {
		t.Fatalf("servers = %v, want only the valid one", cfg.MCP.Servers)
	}
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func writeTestSkill(t *testing.T, dir, name, description string) {
	t.Helper()
	writeTestFile(t, filepath.Join(dir, "SKILL.md"), "---\nname: "+name+"\ndescription: "+description+"\n---\n\n# "+name+"\n")
}

func TestLoadHomeEnv_SystemPromptsContextAndTrust(t *testing.T) {
	root := t.TempDir()
	cwd := t.TempDir()

	writeTestFile(t, filepath.Join(root, "AGENTS.md"), "global context")
	writeTestFile(t, filepath.Join(root, "SYSTEM.md"), "GLOBAL SYSTEM")
	writeTestFile(t, filepath.Join(root, "APPEND_SYSTEM.md"), "GLOBAL APPEND")
	writeTestFile(t, filepath.Join(root, "skills", "global-skill", "SKILL.md"), "---\nname: global-skill\ndescription: global skill\n---\n")

	writeTestFile(t, filepath.Join(cwd, "AGENTS.md"), "project context")
	writeTestFile(t, filepath.Join(cwd, ".cortex", "SYSTEM.md"), "PROJECT SYSTEM")
	writeTestFile(t, filepath.Join(cwd, ".cortex", "APPEND_SYSTEM.md"), "PROJECT APPEND")
	writeTestFile(t, filepath.Join(cwd, ".cortex", "skills", "project-skill", "SKILL.md"), "---\nname: project-skill\ndescription: project skill\n---\n")

	env, err := loadHomeEnv(HomeConfig{Enabled: true, Root: root, CWD: cwd, ProjectTrust: "always"})
	if err != nil {
		t.Fatalf("loadHomeEnv: %v", err)
	}
	if env.systemPrompt != "PROJECT SYSTEM" {
		t.Errorf("system prompt = %q, want project override", env.systemPrompt)
	}
	if env.appendSystemPrompt != "PROJECT APPEND" {
		t.Errorf("append prompt = %q, want project override", env.appendSystemPrompt)
	}

	var joined strings.Builder
	for _, cf := range env.context {
		joined.WriteString(cf.Content)
		joined.WriteString("\n")
	}
	if !strings.Contains(joined.String(), "global context") || !strings.Contains(joined.String(), "project context") {
		t.Errorf("context files = %q, want both global and project instructions", joined.String())
	}

	roots := env.skillRoots()
	if !containsString(roots, filepath.Join(root, "skills")) {
		t.Errorf("skill roots = %v, want user skills dir", roots)
	}
	if !containsString(roots, filepath.Join(cwd, ".cortex", "skills")) {
		t.Errorf("skill roots = %v, want trusted project skills dir", roots)
	}

	untrusted, err := loadHomeEnv(HomeConfig{Enabled: true, Root: root, CWD: cwd, ProjectTrust: "never"})
	if err != nil {
		t.Fatalf("loadHomeEnv untrusted: %v", err)
	}
	if untrusted.systemPrompt != "GLOBAL SYSTEM" {
		t.Errorf("untrusted system prompt = %q, want global", untrusted.systemPrompt)
	}
	if containsString(untrusted.skillRoots(), filepath.Join(cwd, ".cortex", "skills")) {
		t.Errorf("untrusted skill roots = %v, must not include project skills", untrusted.skillRoots())
	}
	var untrustedContext strings.Builder
	for _, cf := range untrusted.context {
		untrustedContext.WriteString(cf.Content)
	}
	if !strings.Contains(untrustedContext.String(), "project context") {
		t.Error("context files must load regardless of project trust")
	}
}

func TestComposeSystemPrompt_OrderingAndDedupe(t *testing.T) {
	f := &dinoFactory{
		config: &Config{SystemPrompt: "BASE"},
		home: &homeEnv{
			systemPrompt:       "SYS",
			appendSystemPrompt: "APP",
			context: []home.ContextFile{
				{Path: "/ctx/AGENTS.md", Scope: "project", Content: "CTX"},
				{Path: "/ctx/dup.md", Scope: "user", Content: "SYS"},
			},
		},
		cortexSkills: []*agentskills.Skill{{Name: "s", Description: "d"}},
	}

	got := f.composeSystemPrompt("EXTRA")
	positions := []struct {
		name string
		text string
	}{
		{"sys", "SYS"},
		{"app", "APP"},
		{"ctx", "CTX"},
		{"extra", "EXTRA"},
		{"skills", "## Available Skills"},
	}
	last := -1
	for _, p := range positions {
		idx := strings.Index(got, p.text)
		if idx < 0 {
			t.Fatalf("composed prompt missing %q:\n%s", p.name, got)
		}
		if idx <= last {
			t.Errorf("%s appears out of order (index %d, previous %d):\n%s", p.name, idx, last, got)
		}
		last = idx
	}
	if strings.Count(got, "SYS") != 1 {
		t.Errorf("context file already present in the base should be skipped, got %d SYS occurrences", strings.Count(got, "SYS"))
	}
	if strings.Contains(got, "BASE") {
		t.Error("SYSTEM.md should replace the configured base prompt")
	}
}

func TestNewDinoFactory_HomeSkillsLoaded(t *testing.T) {
	root := t.TempDir()
	cwd := t.TempDir()
	writeTestSkill(t, filepath.Join(root, "skills", "global-skill"), "global-skill", "global skill")
	writeTestSkill(t, filepath.Join(cwd, ".cortex", "skills", "project-skill"), "project-skill", "project skill")

	cfg := getTestConfig()
	cfg.Home = HomeConfig{Enabled: true, Root: root, CWD: cwd, ProjectTrust: "always"}
	cfg.Skills.AutoLoad = true

	factory, err := NewDinoFactory(cfg)
	if err != nil {
		t.Fatalf("NewDinoFactory: %v", err)
	}
	defer factory.Shutdown(context.Background())

	names := make(map[string]bool)
	for _, s := range factory.GetSkills() {
		names[s.Name] = true
	}
	if !names["global-skill"] || !names["project-skill"] {
		t.Fatalf("loaded skills = %v, want global-skill and project-skill", names)
	}
}

func containsString(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}
