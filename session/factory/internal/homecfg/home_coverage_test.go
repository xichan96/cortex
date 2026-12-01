package homecfg

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xichan96/cortex/agent/home"
	"github.com/xichan96/cortex/session/config"
	"github.com/xichan96/cortex/session/statedir"
)

var ErrTrustBoom = errors.New("trust boom")

func TestEnvAccessorsNilSafe(t *testing.T) {
	var env *Env
	if env.Trusted() {
		t.Error("nil Trusted = true")
	}
	if got := env.SystemPrompt(); got != "" {
		t.Errorf("nil SystemPrompt = %q", got)
	}
	if got := env.AppendSystemPrompt(); got != "" {
		t.Errorf("nil AppendSystemPrompt = %q", got)
	}
	if got := env.ContextFiles(); got != nil {
		t.Errorf("nil ContextFiles = %v", got)
	}
	if got := env.Resources(); got.MemoryUserDir != "" || got.Models != nil {
		t.Errorf("nil Resources = %+v", got)
	}
	if got := env.SessionsDir(); got != "" {
		t.Errorf("nil SessionsDir = %q", got)
	}
	if got := env.CWD(); got != "" {
		t.Errorf("nil CWD = %q", got)
	}
	if got := env.Root(); got != "" {
		t.Errorf("nil Root = %q", got)
	}
	if got := env.SkillRoots(); got != nil {
		t.Errorf("nil SkillRoots = %v", got)
	}
}

func TestEnvAccessorsPopulated(t *testing.T) {
	root, cwd := t.TempDir(), t.TempDir()
	writeTestFile(t, filepath.Join(root, "SYSTEM.md"), "USER SYSTEM")
	writeTestFile(t, filepath.Join(root, "APPEND_SYSTEM.md"), "USER APPEND")
	if err := os.MkdirAll(filepath.Join(root, "skills"), 0o755); err != nil {
		t.Fatal(err)
	}
	env := newApplySettingsEnv(t, root, cwd, "never")

	if !env.Trusted() {
		t.Log("project is untrusted by design; accessors still resolve")
	}
	if got := env.SystemPrompt(); got != "USER SYSTEM" {
		t.Errorf("SystemPrompt = %q", got)
	}
	if got := env.AppendSystemPrompt(); got != "USER APPEND" {
		t.Errorf("AppendSystemPrompt = %q", got)
	}
	if got := env.SessionsDir(); got != env.paths.SessionsDir || got == "" {
		t.Errorf("SessionsDir = %q, want %q", got, env.paths.SessionsDir)
	}
	if got := env.CWD(); got != cwd {
		t.Errorf("CWD = %q, want %q", got, cwd)
	}
	if got := env.Root(); got != root {
		t.Errorf("Root = %q, want %q", got, root)
	}
	if got := env.Resources(); got.MemoryUserDir == "" {
		t.Errorf("Resources = %+v, want memory dir", got)
	}
	// No AGENTS.md exists in this fixture, so the loaded context is empty.
	if got := env.ContextFiles(); len(got) != 0 {
		t.Errorf("ContextFiles = %v, want none", got)
	}
	// Missing conventional skill roots are filtered out.
	roots := env.SkillRoots()
	for _, r := range roots {
		if info, err := os.Stat(r); err != nil || !info.IsDir() {
			t.Errorf("SkillRoots returned a missing directory: %q", r)
		}
	}
	if !containsString(roots, filepath.Join(root, "skills")) {
		t.Errorf("SkillRoots = %v, want the user skills dir", roots)
	}
}

func TestRenderContext(t *testing.T) {
	files := []home.ContextFile{
		{Path: "a&b.md", Content: "  alpha  "},
		{Path: "skip.md", Content: "beta"},
		{Path: "blank.md", Content: "   "},
		{Path: "c.md", Content: "gamma"},
	}
	got := RenderContext(files, "already beta here")
	if strings.Contains(got, "beta") {
		t.Fatalf("rendered content already present in existing: %q", got)
	}
	if !strings.Contains(got, `<project_instructions path="a&amp;b.md">`) {
		t.Fatalf("path not HTML-escaped: %q", got)
	}
	if strings.Count(got, "<project_instructions") != 2 {
		t.Fatalf("rendered %q, want two blocks (blank and duplicate skipped)", got)
	}
	if !strings.Contains(got, "alpha") || !strings.Contains(got, "gamma") {
		t.Fatalf("rendered %q, want alpha and gamma", got)
	}
	if strings.Contains(got, "blank.md") {
		t.Fatalf("blank file rendered: %q", got)
	}
	if !strings.HasSuffix(got, "</project_instructions>") {
		t.Fatalf("rendered %q, want closing tag last", got)
	}
	if empty := RenderContext(nil, ""); empty != "" {
		t.Fatalf("RenderContext(nil) = %q, want empty", empty)
	}
}

func TestAppendUniqueStrings(t *testing.T) {
	got := AppendUniqueStrings(nil, "a", "", "a", "b")
	assertStrings(t, got, []string{"a", "b"})

	got = AppendUniqueStrings([]string{"b"}, "a", "b", "c")
	assertStrings(t, got, []string{"b", "a", "c"})

	got = AppendUniqueStrings([]string{"x"})
	assertStrings(t, got, []string{"x"})
}

func TestResolveProjectTrustHandlerErrorFailsClosed(t *testing.T) {
	root, cwd := t.TempDir(), t.TempDir()
	writeTestFile(t, filepath.Join(cwd, ".cortex", "settings.json"), `{"default_model":"project-model"}`)

	env, err := Load(config.HomeConfig{
		Enabled:      true,
		Root:         root,
		CWD:          cwd,
		ProjectTrust: "always",
		TrustHandler: func(ctx context.Context, req home.TrustRequest) (home.TrustDecision, bool, error) {
			return home.TrustUnknown, true, ErrTrustBoom
		},
	})
	if err != nil {
		t.Fatalf("Load must not fail on a trust handler error: %v", err)
	}
	if env.Trusted() {
		t.Fatal("handler error must fail closed to untrusted")
	}
	if env.resolved.Settings.DefaultModel == "project-model" {
		t.Fatal("project settings loaded despite trust failure")
	}
}

func TestReadOptionalFile(t *testing.T) {
	if got := readOptionalFile(""); got != "" {
		t.Fatalf("empty path = %q", got)
	}
	if got := readOptionalFile(filepath.Join(t.TempDir(), "absent.md")); got != "" {
		t.Fatalf("missing file = %q", got)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "file.md")
	writeTestFile(t, path, "  trimmed content \n")
	if got := readOptionalFile(path); got != "trimmed content" {
		t.Fatalf("file content = %q", got)
	}
	// Reading a directory is a non-NotExist error and yields "".
	if got := readOptionalFile(dir); got != "" {
		t.Fatalf("directory = %q, want empty", got)
	}
}

func TestDiscoverMarkdownResources(t *testing.T) {
	if res, diags := discoverMarkdownResources("", ResourceScopeUser); res != nil || diags != nil {
		t.Fatalf("empty dir = %v, %v", res, diags)
	}

	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "alpha.md"), "a")
	writeTestFile(t, filepath.Join(dir, "UPPER.MD"), "b")
	writeTestFile(t, filepath.Join(dir, "notes.txt"), "c")
	writeTestFile(t, filepath.Join(dir, ".hidden.md"), "d")
	if err := os.MkdirAll(filepath.Join(dir, "sub.md"), 0o755); err != nil {
		t.Fatal(err)
	}

	res, diags := discoverMarkdownResources(dir, ResourceScopeUser)
	if diags != nil {
		t.Fatalf("diagnostics = %v, want none", diags)
	}
	if len(res) != 2 {
		t.Fatalf("resources = %+v, want alpha and UPPER", res)
	}
	names := map[string]bool{res[0].Name: true, res[1].Name: true}
	if !names["alpha"] || !names["UPPER"] {
		t.Fatalf("names = %v, want alpha and UPPER", names)
	}
	for _, r := range res {
		if r.Scope != ResourceScopeUser || !strings.HasPrefix(r.Path, dir) {
			t.Errorf("resource = %+v", r)
		}
	}

	// A regular file is not a readable directory.
	file := filepath.Join(t.TempDir(), "blocker")
	writeTestFile(t, file, "x")
	res, diags = discoverMarkdownResources(file, ResourceScopeProject)
	if res != nil || len(diags) != 1 || diags[0].Severity != home.SeverityWarning {
		t.Fatalf("file dir = %v, %v; want one warning", res, diags)
	}
	if diags[0].Layer != home.LayerProject {
		t.Fatalf("diagnostic layer = %v, want project", diags[0].Layer)
	}
}

func TestDiscoverPluginsEdges(t *testing.T) {
	if res, diags := discoverPlugins("", ResourceScopeUser); res != nil || diags != nil {
		t.Fatalf("empty dir = %v, %v", res, diags)
	}

	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "plain.txt"), "x")
	if err := os.MkdirAll(filepath.Join(dir, ".hidden-plugin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "bare"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(dir, "broken", "plugin.json"), `{"name":`)
	writeTestFile(t, filepath.Join(dir, "good", "package.json"), `{"name":"pkg","version":"1.0.0"}`)
	// A directory named like a manifest is not accepted.
	if err := os.MkdirAll(filepath.Join(dir, "dir-manifest", "cortex-pack.json"), 0o755); err != nil {
		t.Fatal(err)
	}

	res, diags := discoverPlugins(dir, ResourceScopeUser)
	var names []string
	for _, r := range res {
		names = append(names, r.Name)
	}
	if len(res) != 4 {
		t.Fatalf("plugins = %v, want bare/broken/dir-manifest/good", names)
	}
	for _, name := range []string{"bare", "broken", "dir-manifest", "pkg"} {
		if _, ok := resourceByName(res, name); !ok {
			t.Errorf("plugins = %v, want %s", names, name)
		}
	}
	if !hasDiagnostic(diags, "has no manifest") {
		t.Errorf("diagnostics = %v, want missing-manifest warnings", diags)
	}
	if !hasDiagnostic(diags, "parse plugin manifest") {
		t.Errorf("diagnostics = %v, want a parse warning for broken/plugin.json", diags)
	}

	good, ok := resourceByName(res, "pkg")
	if !ok || good.Version != "1.0.0" {
		t.Fatalf("good plugin = %+v", good)
	}
	if good.Manifest != filepath.Join(dir, "good", "package.json") {
		t.Fatalf("manifest = %q", good.Manifest)
	}

	// A regular file is not a readable plugin directory.
	file := filepath.Join(t.TempDir(), "blocker")
	writeTestFile(t, file, "x")
	res, diags = discoverPlugins(file, ResourceScopeUser)
	if res != nil || len(diags) != 1 || !hasDiagnostic(diags, "read plugin directory") {
		t.Fatalf("file dir = %v, %v; want one read warning", res, diags)
	}

	// readPluginManifest reports read failures directly.
	manifest, diags := readPluginManifest(t.TempDir(), ResourceScopeProject)
	if manifest != nil || len(diags) != 1 || !hasDiagnostic(diags, "read plugin manifest") {
		t.Fatalf("directory manifest = %v, %v", manifest, diags)
	}
	if diags[0].Layer != home.LayerProject {
		t.Fatalf("layer = %v, want project", diags[0].Layer)
	}
}

func TestLoadHomeModelsErrors(t *testing.T) {
	if models, diags := loadHomeModels(""); models != nil || diags != nil {
		t.Fatalf("empty path = %v, %v", models, diags)
	}
	dir := t.TempDir()
	models, diags := loadHomeModels(dir)
	if models != nil || len(diags) != 1 || !hasDiagnostic(diags, "read models.json") {
		t.Fatalf("directory path = %v, %v", models, diags)
	}
}

func TestLoadHomeMCPFileEdges(t *testing.T) {
	if servers, diags := loadHomeMCPFile("   ", home.LayerUser); servers != nil || diags != nil {
		t.Fatalf("blank path = %v, %v", servers, diags)
	}
	if servers, diags := loadHomeMCPFile(filepath.Join(t.TempDir(), "absent.json"), home.LayerUser); servers != nil || diags != nil {
		t.Fatalf("missing file = %v, %v", servers, diags)
	}

	dir := t.TempDir()
	if servers, diags := loadHomeMCPFile(dir, home.LayerUser); servers != nil || len(diags) != 1 || !hasDiagnostic(diags, "read failed") {
		t.Fatalf("directory = %v, %v", servers, diags)
	}

	empty := filepath.Join(t.TempDir(), "empty.json")
	writeTestFile(t, empty, "  \n\t")
	if servers, diags := loadHomeMCPFile(empty, home.LayerUser); servers != nil || diags != nil {
		t.Fatalf("empty file = %v, %v", servers, diags)
	}

	bom := filepath.Join(t.TempDir(), "bom.json")
	writeTestFile(t, bom, "\xEF\xBB\xBF{\"mcpServers\":{\"srv\":{\"command\":\"npx\",\"enabled\":true}}}")
	servers, diags := loadHomeMCPFile(bom, home.LayerUser)
	if len(diags) != 0 {
		t.Fatalf("BOM file diagnostics = %v", diags)
	}
	srv, ok := servers["srv"]
	if !ok || srv.Command != "npx" || srv.Type != "stdio" || !srv.Enabled {
		t.Fatalf("server = %+v, want stdio npx enabled", srv)
	}
}

func TestDecodeHomeMCPServerErrors(t *testing.T) {
	if _, err := decodeHomeMCPServer([]byte(`"not-an-object"`)); err == nil {
		t.Fatal("string payload must fail")
	}
	if _, err := decodeHomeMCPServer([]byte(`{}`)); err == nil {
		t.Fatal("empty entry must fail")
	}
	if _, err := decodeHomeMCPServer([]byte(`{"command":"   "}`)); err == nil {
		t.Fatal("whitespace command without url must fail")
	}
	server, err := decodeHomeMCPServer([]byte(`{"url":"https://x","enabled":false,"headers":{"A":"B"}}`))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if server.Enabled || server.Headers["A"] != "B" || server.Type != "httpStreamable" {
		t.Fatalf("server = %+v", server)
	}
}

func TestNormalizeHomeMCPTransport(t *testing.T) {
	tests := []struct {
		raw, command, url string
		want              string
	}{
		{raw: "", command: "npx", url: "", want: "stdio"},
		{raw: "", command: "", url: "https://x", want: "httpStreamable"},
		{raw: "  REMOTE ", url: "https://x", want: "httpStreamable"},
		{raw: "http", want: "httpStreamable"},
		{raw: "https", want: "httpStreamable"},
		{raw: "httpstreamable", want: "httpStreamable"},
		{raw: "streamable", want: "httpStreamable"},
		{raw: "streamable-http", want: "httpStreamable"},
		{raw: "sse", want: "sse"},
		{raw: "stdio", want: "stdio"},
		{raw: "LOCAL", want: "stdio"},
		{raw: " custom ", want: "custom"},
	}
	for _, tc := range tests {
		if got := normalizeHomeMCPTransport(tc.raw, tc.command, tc.url); got != tc.want {
			t.Errorf("normalize(%q, %q, %q) = %q, want %q", tc.raw, tc.command, tc.url, got, tc.want)
		}
	}
}

func TestIsDefaultMemoryPersistDirectory(t *testing.T) {
	if !isDefaultMemoryPersistDirectory("") {
		t.Error("empty dir must be default")
	}
	if !isDefaultMemoryPersistDirectory("   ") {
		t.Error("whitespace dir must be default")
	}
	if !isDefaultMemoryPersistDirectory("./" + statedir.SessionsDir + "/") {
		t.Errorf("%q must be recognized as the default", statedir.SessionsDir)
	}
	if isDefaultMemoryPersistDirectory(filepath.Join(t.TempDir(), "custom.db")) {
		t.Error("custom dir reported as default")
	}
}

func TestProjectTrustReasonsZeroPaths(t *testing.T) {
	if reasons := projectTrustReasons(home.Paths{}); len(reasons) != 0 {
		t.Fatalf("reasons = %v, want none for zero paths", reasons)
	}
}

func TestApplySettingsNilInputs(t *testing.T) {
	if diags := ApplySettings(nil, nil); diags != nil {
		t.Fatalf("ApplySettings(nil, nil) = %v", diags)
	}
	cfg := &config.Config{}
	if diags := ApplySettings(cfg, nil); diags != nil {
		t.Fatalf("ApplySettings(cfg, nil) = %v", diags)
	}
}
