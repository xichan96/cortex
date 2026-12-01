package home

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestLayerAndSeverityString(t *testing.T) {
	layers := []struct {
		in   Layer
		want string
	}{
		{LayerBuiltin, "builtin"},
		{LayerUser, "user"},
		{LayerProject, "project"},
		{LayerEnv, "env"},
		{LayerCLI, "cli"},
		{Layer(99), "layer(99)"},
	}
	for _, tt := range layers {
		if got := tt.in.String(); got != tt.want {
			t.Errorf("Layer(%d).String() = %q, want %q", int(tt.in), got, tt.want)
		}
	}

	severities := []struct {
		in   Severity
		want string
	}{
		{SeverityInfo, "info"},
		{SeverityWarning, "warning"},
		{SeverityError, "error"},
		{Severity(42), "severity(42)"},
	}
	for _, tt := range severities {
		if got := tt.in.String(); got != tt.want {
			t.Errorf("Severity(%d).String() = %q, want %q", int(tt.in), got, tt.want)
		}
	}
}

func TestDiagnosticErrorString(t *testing.T) {
	tests := []struct {
		name string
		d    Diagnostic
		want string
	}{
		{
			name: "file and key",
			d:    Diagnostic{File: "/f", Key: "k", Layer: LayerUser, Severity: SeverityError, Reason: "bad"},
			want: "error: /f: k: bad",
		},
		{
			name: "no file falls back to layer",
			d:    Diagnostic{Layer: LayerUser, Severity: SeverityWarning, Reason: "nope"},
			want: "warning: user: nope",
		},
		{
			name: "file without key",
			d:    Diagnostic{File: "/f", Layer: LayerProject, Severity: SeverityInfo, Reason: "hi"},
			want: "info: /f: hi",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.d.Error(); got != tt.want {
				t.Errorf("Diagnostic.Error() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestExpandPathBranches(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	if got, err := ExpandPath(""); err != nil || got != "" {
		t.Errorf("ExpandPath(empty) = %q, %v; want empty, nil", got, err)
	}
	if got, err := ExpandPath("   "); err != nil || got != "" {
		t.Errorf("ExpandPath(whitespace) = %q, %v; want empty, nil", got, err)
	}

	got, err := ExpandPath("a/../b")
	if err != nil {
		t.Fatalf("ExpandPath(relative): %v", err)
	}
	want, err := filepath.Abs("b")
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("ExpandPath(relative) = %q, want %q", got, want)
	}

	if got, err := ExpandPath("~"); err != nil || got != filepath.Clean(home) {
		t.Errorf("ExpandPath(~~) = %q, %v; want %q", got, err, home)
	}
	if got, err := ExpandPath("~/sub/dir"); err != nil || got != filepath.Join(home, "sub", "dir") {
		t.Errorf("ExpandPath(~/sub/dir) = %q, %v", got, err)
	}
	if got, err := ExpandPath(`~\sub`); err != nil || got != filepath.Join(home, "sub") {
		t.Errorf("ExpandPath(~\\sub) = %q, %v", got, err)
	}
}

func TestExpandPathHomeError(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("HOME resolution differs on Windows")
	}
	t.Setenv("HOME", "")
	if _, err := ExpandPath("~"); err == nil {
		t.Fatal("ExpandPath(~) should fail when HOME is unset")
	}
}

func TestResolveErrorBranches(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("HOME resolution differs on Windows")
	}
	t.Setenv("HOME", "")
	t.Setenv(EnvCortexHome, "")

	if _, err := Resolve(Options{CWD: t.TempDir()}); err == nil {
		t.Fatal("Resolve should fail when no home can be resolved")
	}

	explicitHome := t.TempDir()
	if _, err := Resolve(Options{Home: explicitHome, CWD: "~"}); err == nil {
		t.Fatal("Resolve should fail when the cwd cannot be expanded")
	}
	if _, err := Resolve(Options{Home: explicitHome, CWD: t.TempDir(), SessionDir: "~/sessions"}); err == nil {
		t.Fatal("Resolve should fail when the session dir cannot be expanded")
	}
}

func TestResolveUsesProcessCWDWhenEmpty(t *testing.T) {
	t.Setenv(EnvCortexHome, "")
	p, err := Resolve(Options{Home: t.TempDir()})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if p.CWD != filepath.Clean(wd) {
		t.Errorf("CWD = %q, want process cwd %q", p.CWD, wd)
	}
}

func TestSessionDirForCWDFallsBackToProcessCWD(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join("sessions", SessionDirName(wd))
	if got := SessionDirForCWD(""); got != want {
		t.Errorf("SessionDirForCWD(empty) = %q, want %q", got, want)
	}
	if got := SessionDirForCWD("   "); got != want {
		t.Errorf("SessionDirForCWD(whitespace) = %q, want %q", got, want)
	}
}

func TestSessionPathSanitizesEmptyAndSeparators(t *testing.T) {
	tests := []struct {
		id   string
		want string
	}{
		{"", "ts_session.jsonl"},
		{"   ", "ts_session.jsonl"},
		{`a/b\c:d`, "ts_a-b-c-d.jsonl"},
	}
	for _, tt := range tests {
		got := filepath.Base(SessionPath("/w", "ts", tt.id))
		if got != tt.want {
			t.Errorf("SessionPath id %q base = %q, want %q", tt.id, got, tt.want)
		}
	}
}

func TestFindSettingsFileBranches(t *testing.T) {
	if got, diag := FindSettingsFile("   "); got != "" || diag != nil {
		t.Errorf("FindSettingsFile(blank) = %q, %+v; want empty, nil", got, diag)
	}

	emptyDir := t.TempDir()
	if got, diag := FindSettingsFile(emptyDir); got != filepath.Join(emptyDir, "settings.json") || diag != nil {
		t.Errorf("FindSettingsFile(empty dir) = %q, %+v", got, diag)
	}

	yamlDir := t.TempDir()
	yamlPath := filepath.Join(yamlDir, "settings.yaml")
	writeTestFile(t, yamlPath, "default_model: x\n")
	if got, diag := FindSettingsFile(yamlDir); got != yamlPath || diag != nil {
		t.Errorf("FindSettingsFile(yaml) = %q, %+v", got, diag)
	}

	ymlDir := t.TempDir()
	ymlPath := filepath.Join(ymlDir, "settings.yml")
	writeTestFile(t, ymlPath, "default_model: x\n")
	if got, diag := FindSettingsFile(ymlDir); got != ymlPath || diag != nil {
		t.Errorf("FindSettingsFile(yml) = %q, %+v", got, diag)
	}

	bothDir := t.TempDir()
	jsonPath := filepath.Join(bothDir, "settings.json")
	writeTestFile(t, jsonPath, `{"default_model":"x"}`)
	writeTestFile(t, filepath.Join(bothDir, "settings.yaml"), "default_model: x\n")
	got, diag := FindSettingsFile(bothDir)
	if got != jsonPath || diag == nil || diag.Severity != SeverityWarning {
		t.Errorf("FindSettingsFile(both) = %q, %+v; want json plus warning", got, diag)
	}

	// A directory named settings.json is not a regular file; the YAML wins.
	dirNamedJSON := t.TempDir()
	if err := os.Mkdir(filepath.Join(dirNamedJSON, "settings.json"), 0o750); err != nil {
		t.Fatal(err)
	}
	ymlFallback := filepath.Join(dirNamedJSON, "settings.yml")
	writeTestFile(t, ymlFallback, "default_model: x\n")
	if got, diag := FindSettingsFile(dirNamedJSON); got != ymlFallback || diag != nil {
		t.Errorf("FindSettingsFile(dir named json) = %q, %+v", got, diag)
	}
}

func TestLoadPathsReportsFileDiagnostics(t *testing.T) {
	root := t.TempDir()
	cwd := t.TempDir()
	writeTestFile(t, filepath.Join(root, "settings.json"), `{"default_model":"user"}`)
	writeTestFile(t, filepath.Join(root, "settings.yaml"), "default_model: user\n")
	writeTestFile(t, filepath.Join(cwd, ".cortex", "settings.json"), `{"default_model":"project"}`)
	writeTestFile(t, filepath.Join(cwd, ".cortex", "settings.yml"), "default_model: project\n")

	p, err := Resolve(Options{Home: root, CWD: cwd})
	if err != nil {
		t.Fatal(err)
	}
	res, err := LoadPaths(p, LoadOptions{})
	if err != nil {
		t.Fatalf("LoadPaths: %v", err)
	}
	var userWarn, projectWarn bool
	for _, d := range res.Diagnostics {
		if d.Severity != SeverityWarning {
			continue
		}
		switch d.Layer {
		case LayerUser:
			userWarn = true
		case LayerProject:
			projectWarn = true
		}
	}
	if !userWarn || !projectWarn {
		t.Fatalf("diagnostics = %+v, want warnings for both layers", res.Diagnostics)
	}
}

func TestLoadLayersAcceptsDirectoryPath(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "settings.yaml"), "default_model: from-dir\n")
	res, err := LoadLayers(dir, "", LoadOptions{})
	if err != nil {
		t.Fatalf("LoadLayers(dir): %v", err)
	}
	if res.Settings.DefaultModel != "from-dir" {
		t.Errorf("DefaultModel = %q, want from-dir", res.Settings.DefaultModel)
	}

	emptyDir := t.TempDir()
	res, err = LoadLayers(emptyDir, "", LoadOptions{})
	if err != nil {
		t.Fatalf("LoadLayers(empty dir): %v", err)
	}
	if res.Settings.DefaultModel != "" {
		t.Errorf("DefaultModel = %q, want empty", res.Settings.DefaultModel)
	}
}

func TestReadSettingsFileDiagnostics(t *testing.T) {
	tests := []struct {
		name     string
		ext      string
		content  string
		wantDiag bool
	}{
		{"empty json", ".json", "", false},
		{"bom only", ".json", "\xef\xbb\xbf", false},
		{"invalid json", ".json", "{", true},
		{"json array", ".json", "[]", true},
		{"json null", ".json", "null", true},
		{"invalid yaml", ".yaml", "a: [1,", true},
		{"yaml scalar", ".yaml", "just text\n", true},
		{"yaml sequence", ".yaml", "- a\n- b\n", true},
		{"yaml null", ".yaml", "null\n", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "settings"+tt.ext)
			if err := os.WriteFile(path, []byte(tt.content), 0o600); err != nil {
				t.Fatal(err)
			}
			raw, diags, err := readSettingsFile(path, LayerUser)
			if err != nil {
				t.Fatalf("readSettingsFile returned error: %v", err)
			}
			if got := len(diags) > 0; got != tt.wantDiag {
				t.Fatalf("diags = %+v, wantDiag=%v", diags, tt.wantDiag)
			}
			for _, d := range diags {
				if d.Severity != SeverityError {
					t.Errorf("diagnostic severity = %v, want error", d.Severity)
				}
			}
			if !tt.wantDiag && raw == nil {
				t.Error("raw map is nil for a valid empty file")
			}
		})
	}
}

func TestReadSettingsFilePermissionError(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("permission bits are not enforced")
	}
	path := filepath.Join(t.TempDir(), "settings.json")
	writeTestFile(t, path, `{"default_model":"x"}`)
	if err := os.Chmod(path, 0o000); err != nil { //nolint:gosec // controlled test fixture path/permissions
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o600) }) //nolint:gosec // controlled test fixture path/permissions

	raw, diags, err := readSettingsFile(path, LayerUser)
	if err != nil {
		t.Fatalf("readSettingsFile must not return an error: %v", err)
	}
	if raw != nil || len(diags) != 1 || diags[0].Severity != SeverityError {
		t.Fatalf("raw=%v diags=%+v, want one error diagnostic", raw, diags)
	}
}

func TestDecodeInvalidTypesProduceDiagnostics(t *testing.T) {
	tests := []struct {
		name    string
		content string
		minErrs int
	}{
		{
			name: "nested wrong types",
			content: `{
				"default_provider": 5,
				"default_model": {"a": 1},
				"default_thinking": true,
				"tools": {"default": "x", "exclude": 5},
				"compaction": {"enabled": "yes", "min_messages": "x", "keep_recent_tokens": {}, "cache_anchor_tokens": [], "model": 1},
				"resources": {"skills": "x", "prompts": 1, "agents": {}, "plugins": false},
				"packages": "nope"
			}`,
			minErrs: 10,
		},
		{
			name:    "sections are not objects",
			content: `{"tools": 5, "compaction": [], "resources": "x"}`,
			minErrs: 3,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "settings.json")
			writeTestFile(t, path, tt.content)
			res, err := LoadLayers(path, "", LoadOptions{})
			if err != nil {
				t.Fatalf("LoadLayers: %v", err)
			}
			if got := diagnosticsWithSeverity(res.Diagnostics, SeverityError); got < tt.minErrs {
				t.Fatalf("error diagnostics = %d, want >= %d: %+v", got, tt.minErrs, res.Diagnostics)
			}
		})
	}
}

func TestMarshalJSONExtraBranches(t *testing.T) {
	s := Settings{
		DefaultModel: "known",
		Tools:        ToolSettings{Default: []string{"read"}},
		Extra: map[string]json.RawMessage{
			// Collides with the known top-level field: the known value wins.
			"default_model": json.RawMessage(`"extra"`),
			// Section is not an object: leave it untouched.
			"default_model.sub": json.RawMessage(`1`),
			// Collides with a known nested field: the known value wins.
			"tools.default": json.RawMessage(`["evil"]`),
			// Genuinely unknown top-level key survives.
			"plugins_extra": json.RawMessage(`{"a":1}`),
		},
	}
	data, err := json.Marshal(s)
	if err != nil {
		t.Fatalf("MarshalJSON: %v", err)
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(data, &obj); err != nil {
		t.Fatal(err)
	}
	var model string
	if err := json.Unmarshal(obj["default_model"], &model); err != nil {
		t.Fatal(err)
	}
	if model != "known" {
		t.Errorf("default_model = %q, want known", model)
	}
	var tools map[string]json.RawMessage
	if err := json.Unmarshal(obj["tools"], &tools); err != nil {
		t.Fatal(err)
	}
	var defaults []string
	if err := json.Unmarshal(tools["default"], &defaults); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(defaults, []string{"read"}) {
		t.Errorf("tools.default = %v, want known value", defaults)
	}
	if _, ok := obj["plugins_extra"]; !ok {
		t.Errorf("plugins_extra lost on marshal: %s", data)
	}
}

func TestMergeToolDefaultsTable(t *testing.T) {
	tests := []struct {
		name      string
		user      []string
		project   []string
		overrides bool
		want      []string
	}{
		{"inherit user", []string{"a"}, nil, false, []string{"a"}},
		{"project overrides with empty", []string{"a"}, nil, true, []string{}},
		{"empty user takes project", nil, []string{"b"}, true, []string{"b"}},
		{"modifier adjusts inherited", []string{"a"}, []string{"+b", "-a"}, true, []string{"a", "+b", "-a"}},
		{"plain replaces", []string{"a"}, []string{"b"}, true, []string{"b"}},
		{"both empty", nil, nil, true, []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := mergeToolDefaults(tt.user, tt.project, tt.overrides); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("mergeToolDefaults(%v, %v, %v) = %v, want %v",
					tt.user, tt.project, tt.overrides, got, tt.want)
			}
		})
	}
}

func TestAllToolModifiers(t *testing.T) {
	tests := []struct {
		entries []string
		want    bool
	}{
		{nil, false},
		{[]string{}, false},
		{[]string{"+a", "-b"}, true},
		{[]string{"plain"}, false},
		{[]string{" "}, false},
	}
	for _, tt := range tests {
		if got := allToolModifiers(tt.entries); got != tt.want {
			t.Errorf("allToolModifiers(%v) = %v, want %v", tt.entries, got, tt.want)
		}
	}
}

func TestResolveDefaultToolsDedupesAppend(t *testing.T) {
	if got := ResolveDefaultTools([]string{"+a"}, []string{"a"}); !reflect.DeepEqual(got, []string{"a"}) {
		t.Errorf("ResolveDefaultTools(+a, [a]) = %v, want [a]", got)
	}
}

func TestPackageIdentityVersion(t *testing.T) {
	if got := (PackageRef{Version: "v1"}).Identity(); got != "version:v1" {
		t.Errorf("Identity = %q, want version:v1", got)
	}
}

func TestTrustStringMethods(t *testing.T) {
	decisions := []struct {
		in   TrustDecision
		want string
	}{
		{TrustAllowed, "allowed"},
		{TrustDenied, "denied"},
		{TrustUnknown, "unknown"},
		{TrustDecision(9), "unknown"},
	}
	for _, tt := range decisions {
		if got := tt.in.String(); got != tt.want {
			t.Errorf("TrustDecision(%d).String() = %q, want %q", int(tt.in), got, tt.want)
		}
	}

	modes := []struct {
		in   TrustMode
		want string
	}{
		{TrustModeInteractive, "interactive"},
		{TrustModeNonInteractive, "non_interactive"},
		{TrustMode(7), "interactive"},
	}
	for _, tt := range modes {
		if got := tt.in.String(); got != tt.want {
			t.Errorf("TrustMode(%d).String() = %q, want %q", int(tt.in), got, tt.want)
		}
	}
}

func TestResolveTrustErrorBranches(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ResolveTrust(canceled, TrustRequest{CWD: "/repo"}, nil, TrustOptions{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled ctx error = %v, want context.Canceled", err)
	}

	_, err := ResolveTrust(context.Background(), TrustRequest{CWD: "/repo"}, nil, TrustOptions{
		Handler: func(context.Context, TrustRequest) (TrustDecision, bool, error) {
			return TrustUnknown, false, errors.New("handler blew up")
		},
	})
	if err == nil || !strings.Contains(err.Error(), "project trust handler") {
		t.Fatalf("handler error = %v, want wrapped project trust handler error", err)
	}

	path := filepath.Join(t.TempDir(), "trust.json")
	if err := os.WriteFile(path, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = ResolveTrust(context.Background(), TrustRequest{CWD: t.TempDir()}, NewFileTrustStore(path), TrustOptions{})
	if err == nil || !strings.Contains(err.Error(), "trust store lookup") {
		t.Fatalf("store error = %v, want wrapped trust store lookup error", err)
	}
}

func TestCanonicalPathBranches(t *testing.T) {
	if got := CanonicalPath("  "); got != "" {
		t.Errorf("CanonicalPath(blank) = %q, want empty", got)
	}

	root := t.TempDir()
	deep := filepath.Join(root, "missing-one", "missing-two", "child")
	want, err := filepath.Abs(deep)
	if err != nil {
		t.Fatal(err)
	}
	if got := CanonicalPath(deep); got != filepath.Clean(want) {
		t.Errorf("CanonicalPath(deep missing) = %q, want %q", got, filepath.Clean(want))
	}
}

func TestFileTrustStoreReadBranches(t *testing.T) {
	path := filepath.Join(t.TempDir(), "trust.json")
	store := NewFileTrustStore(path)

	if d, found, err := store.Lookup(context.Background(), ""); err != nil || found || d != TrustUnknown {
		t.Fatalf("Lookup(empty) = %v, %v, %v", d, found, err)
	}
	if err := store.Save(context.Background(), "", TrustAllowed); err == nil {
		t.Fatal("Save(empty path) should fail")
	}
	if err := store.Save(context.Background(), t.TempDir(), TrustDecision(42)); err == nil {
		t.Fatal("Save(invalid decision) should fail")
	}

	if err := os.WriteFile(path, []byte("  \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	entries, err := store.read()
	if err != nil || len(entries) != 0 {
		t.Fatalf("read(blank) = %v, %v; want empty", entries, err)
	}

	bom := append([]byte{0xEF, 0xBB, 0xBF}, []byte(`{"a":null,"b":true}`)...)
	if err := os.WriteFile(path, bom, 0o600); err != nil {
		t.Fatal(err)
	}
	entries, err = store.read()
	if err != nil || len(entries) != 1 || !entries["b"] {
		t.Fatalf("read(bom/null) = %v, %v; want only b=true", entries, err)
	}

	if err := os.WriteFile(path, []byte(`{"a":"yes"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.read(); err == nil {
		t.Fatal("read(non-bool value) should fail")
	}
}

func TestFileTrustStoreWriteErrors(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	writeTestFile(t, blocker, "x")
	store := NewFileTrustStore(filepath.Join(blocker, "trust.json"))
	if err := store.write(map[string]bool{"a": true}); err == nil {
		t.Fatal("write should fail when the parent directory cannot be created")
	}

	target := filepath.Join(t.TempDir(), "store-is-a-directory")
	if err := os.Mkdir(target, 0o750); err != nil {
		t.Fatal(err)
	}
	store = NewFileTrustStore(target)
	if err := store.write(map[string]bool{"a": true}); err == nil {
		t.Fatal("write should fail when the destination is a directory")
	}
}

func TestFileTrustStoreLockTimeout(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "trust.json")
	if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".lock", []byte("1\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	store := NewFileTrustStore(path)
	store.LockTimeout = 20 * time.Millisecond
	start := time.Now()
	_, _, err := store.Lookup(context.Background(), dir)
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("Lookup with held lock error = %v, want timeout", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("lock timeout took %v, want fast failure", elapsed)
	}
}

func TestFileTrustStoreStaleLockRecovered(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "trust.json")
	if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	lockPath := path + ".lock"
	if err := os.WriteFile(lockPath, []byte("1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(lockPath, old, old); err != nil {
		t.Fatal(err)
	}

	store := NewFileTrustStore(path)
	store.StaleLockAfter = time.Millisecond
	repo := filepath.Join(dir, "repo")
	if err := os.Mkdir(repo, 0o750); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.Lookup(context.Background(), repo); err != nil {
		t.Fatalf("Lookup should recover a stale lock: %v", err)
	}
	if _, err := os.Stat(lockPath); !os.IsNotExist(err) {
		t.Fatalf("stale lock was not removed: %v", err)
	}
}

func TestFileTrustStoreLockPermissionError(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("permission bits are not enforced")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "trust.json")
	if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil { //nolint:gosec // controlled test fixture path/permissions
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) }) //nolint:gosec // controlled test fixture path/permissions

	store := NewFileTrustStore(path)
	_, _, err := store.Lookup(context.Background(), filepath.Join(dir, "repo"))
	if err == nil || !strings.Contains(err.Error(), "acquire trust store lock") {
		t.Fatalf("Lookup error = %v, want lock acquisition failure", err)
	}
}

func TestFileTrustStoreSaveHonorsCanceledContext(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "trust.json")
	if err := os.WriteFile(path+".lock", []byte("1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	store := NewFileTrustStore(path)
	if err := store.Save(ctx, filepath.Join(dir, "repo"), TrustAllowed); !errors.Is(err, context.Canceled) {
		t.Fatalf("Save error = %v, want context.Canceled", err)
	}
}

func TestFileTrustStoreLookupStatError(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("permission bits are not enforced")
	}
	dir := t.TempDir()
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(sub, "trust.json")
	if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sub, 0o000); err != nil { //nolint:gosec // controlled test fixture path/permissions
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(sub, 0o700) }) //nolint:gosec // controlled test fixture path/permissions

	store := NewFileTrustStore(path)
	_, _, err := store.Lookup(context.Background(), filepath.Join(dir, "repo"))
	if err == nil || !strings.Contains(err.Error(), "stat trust store") {
		t.Fatalf("Lookup error = %v, want stat failure", err)
	}
}
