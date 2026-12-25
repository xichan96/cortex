package config

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/approval"
	"github.com/xichan96/cortex/agent/home"
	agentskills "github.com/xichan96/cortex/agent/skills"
	"github.com/xichan96/cortex/agent/types"
	cerrors "github.com/xichan96/cortex/pkg/errors"
)

func TestDefaultConfigValues(t *testing.T) {
	t.Parallel()

	cfg := DefaultConfig()
	if cfg == nil {
		t.Fatal("DefaultConfig returned nil")
	}
	if cfg.DefaultModel != "gpt-4o-mini" || cfg.DefaultProvider != "openai" {
		t.Errorf("defaults = %q/%q", cfg.DefaultModel, cfg.DefaultProvider)
	}
	if cfg.Temperature != 0.7 || cfg.MaxTokens != 4096 || cfg.TopP != 1.0 {
		t.Errorf("sampling defaults = %v/%d/%v", cfg.Temperature, cfg.MaxTokens, cfg.TopP)
	}
	if cfg.Timeout != 30*time.Second || cfg.ToolExecutionTimeout != 60*time.Second {
		t.Errorf("timeouts = %v/%v", cfg.Timeout, cfg.ToolExecutionTimeout)
	}
	if cfg.MaxIterations != 10 || cfg.MaxSessions != 100 {
		t.Errorf("limit defaults = %d/%d", cfg.MaxIterations, cfg.MaxSessions)
	}
	if cfg.Provider.Type != "openai" || cfg.Provider.BaseURL != "https://api.openai.com/v1" {
		t.Errorf("provider defaults = %+v", cfg.Provider)
	}
	if cfg.Provider.Models["default"] != "gpt-4o-mini" {
		t.Errorf("provider default model = %q", cfg.Provider.Models["default"])
	}
	if !cfg.Tools.ToolSearchEnabled || cfg.Tools.MCPDeferred || cfg.Tools.MaxDiscoveredTools != 32 {
		t.Errorf("tool discovery defaults = %+v", cfg.Tools)
	}
	if cfg.Tools.Profile != "coding" {
		t.Errorf("Tools.Profile = %q", cfg.Tools.Profile)
	}
	if !cfg.Skills.AutoLoad {
		t.Error("Skills.AutoLoad should default to true")
	}
	if cfg.Skills.CatalogMaxBytes != agentskills.DefaultCatalogMaxBytes ||
		cfg.Skills.MaxBodyBytes != agentskills.DefaultBodyMaxBytes {
		t.Errorf("skill caps = %d/%d", cfg.Skills.CatalogMaxBytes, cfg.Skills.MaxBodyBytes)
	}
	if !cfg.Memory.EnableCompress || cfg.Memory.MaxHistoryMessages != 100 || cfg.Memory.Type != "memory" {
		t.Errorf("memory defaults = %+v", cfg.Memory)
	}
	if !cfg.PromptCaching.Enabled {
		t.Error("PromptCaching.Enabled should default to true")
	}
	if cfg.MCP.Enabled || cfg.MCP.Servers == nil {
		t.Errorf("MCP defaults = %+v", cfg.MCP)
	}
	if cfg.Trace.Enabled || cfg.Home.Enabled || cfg.ToolPipeline.Enabled || cfg.Transcript.Enabled {
		t.Error("opt-in sections should be disabled by default")
	}
	if cfg.Home.ProjectTrust != "ask" {
		t.Errorf("Home.ProjectTrust = %q, want ask", cfg.Home.ProjectTrust)
	}
	if !cfg.LoopDetection.Enabled || cfg.LoopDetection.MaxRepeats != 5 {
		t.Errorf("loop detection defaults = %+v", cfg.LoopDetection)
	}
	if !cfg.Budget.Enabled || cfg.Budget.MaxTokens != 100000 || cfg.Budget.MaxToolCalls != 50 {
		t.Errorf("budget defaults = %+v", cfg.Budget)
	}
	if !cfg.Subagent.Enabled || !cfg.Subagent.NotifyCompletion {
		t.Errorf("subagent defaults = %+v", cfg.Subagent)
	}
	if cfg.WorkspaceRoot != "." {
		t.Errorf("WorkspaceRoot = %q", cfg.WorkspaceRoot)
	}
}

func TestDefaultConfigToolListsAreConsistent(t *testing.T) {
	t.Parallel()

	cfg := DefaultConfig()
	allowed := make(map[string]bool, len(cfg.Tools.Allowed))
	for _, name := range cfg.Tools.Allowed {
		allowed[name] = true
	}
	for _, name := range cfg.Tools.ApprovalRequired {
		if !allowed[name] {
			t.Errorf("approval-required tool %q is not in the allow-list", name)
		}
		if _, ok := cfg.ToolTimeouts[name]; !ok {
			t.Errorf("tool %q has no timeout", name)
		}
	}
	if len(cfg.Tools.Allowed) != len(allowed) {
		t.Errorf("Tools.Allowed contains duplicates: %v", cfg.Tools.Allowed)
	}
}

func TestCloneConfigNil(t *testing.T) {
	t.Parallel()

	if _, err := CloneConfig(nil); err == nil {
		t.Fatal("CloneConfig(nil) must error")
	}
}

func TestCloneConfigRoundTrip(t *testing.T) {
	t.Parallel()

	cfg := DefaultConfig()
	cfg.Tools.Allowed = append(cfg.Tools.Allowed, "Custom")
	cfg.ToolTimeouts["Custom"] = 5 * time.Second
	cfg.Provider.Models["fast"] = "gpt-4.1-nano"
	cfg.MCP.Servers["files"] = MCPServerConfig{Type: "stdio", Command: "ls", Enabled: true}
	cfg.Permission = map[string]interface{}{"Bash": "ask"}

	clone, err := CloneConfig(cfg)
	if err != nil {
		t.Fatalf("CloneConfig: %v", err)
	}
	if !reflect.DeepEqual(cfg, clone) {
		t.Fatalf("clone differs from source\nsource: %+v\nclone:  %+v", cfg, clone)
	}

	// The clone must not share maps/slices with the source.
	if clone == cfg {
		t.Fatal("CloneConfig returned the same pointer")
	}
	clone.Tools.Allowed[0] = "Mutated"
	clone.ToolTimeouts["Read"] = time.Second
	clone.Provider.Models["default"] = "other"
	clone.MCP.Servers["files"] = MCPServerConfig{Type: "remote"}
	clone.Permission["Bash"] = "allow"

	if cfg.Tools.Allowed[0] == "Mutated" {
		t.Error("Tools.Allowed slice is shared")
	}
	if cfg.ToolTimeouts["Read"] == time.Second {
		t.Error("ToolTimeouts map is shared")
	}
	if cfg.Provider.Models["default"] == "other" {
		t.Error("Provider.Models map is shared")
	}
	if cfg.MCP.Servers["files"].Type == "remote" {
		t.Error("MCP.Servers map is shared")
	}
	if cfg.Permission["Bash"] == "allow" {
		t.Error("Permission map is shared")
	}
}

func TestCloneConfigSkipsHostOnlyHooks(t *testing.T) {
	t.Parallel()

	cfg := DefaultConfig()
	cfg.Tools.Profile = "custom"
	cfg.Skills.Filter = func(*agentskills.Entry) bool { return true }
	cfg.Home.TrustHandler = func(context.Context, home.TrustRequest) (home.TrustDecision, bool, error) {
		return home.TrustUnknown, false, nil
	}
	cfg.ToolTimeoutCalculator = func(string, map[string]interface{}) time.Duration { return time.Second }

	clone, err := CloneConfig(cfg)
	if err != nil {
		t.Fatalf("CloneConfig with host hooks: %v", err)
	}
	if clone.Skills.Filter != nil {
		t.Error("Skills.Filter should not be cloned")
	}
	if clone.ToolTimeoutCalculator != nil {
		t.Error("ToolTimeoutCalculator should not be cloned")
	}
	if clone.Tools.Profile != "custom" {
		t.Error("regular fields should still be cloned")
	}
}

func TestCloneConfigMarshalError(t *testing.T) {
	t.Parallel()

	cfg := DefaultConfig()
	cfg.Permission = map[string]interface{}{"bad": func() {}}
	if _, err := CloneConfig(cfg); err == nil {
		t.Fatal("CloneConfig must surface JSON marshal errors")
	}
}

func TestSkillsConfigSkillPaths(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		cfg  SkillsConfig
		want []string
	}{
		{"empty", SkillsConfig{}, nil},
		{"paths order", SkillsConfig{Paths: []string{"/a", "/b"}}, []string{"/a", "/b"}},
		{"path appended last", SkillsConfig{Paths: []string{"/a"}, Path: "/legacy"}, []string{"/a", "/legacy"}},
		{"duplicates collapse", SkillsConfig{Paths: []string{"/a", "/b", "/a"}}, []string{"/a", "/b"}},
		{"path duplicate of paths entry", SkillsConfig{Paths: []string{"/a"}, Path: "/a"}, []string{"/a"}},
		{"empty entries dropped", SkillsConfig{Paths: []string{"", "/a", ""}, Path: ""}, []string{"/a"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.cfg.SkillPaths()
			if len(got) != len(tc.want) {
				t.Fatalf("SkillPaths() = %v, want %v", got, tc.want)
			}
			for i := range tc.want {
				if got[i] != tc.want[i] {
					t.Fatalf("SkillPaths()[%d] = %q, want %q", i, got[i], tc.want[i])
				}
			}
		})
	}
}

func TestSkillsConfigEffectiveCaps(t *testing.T) {
	t.Parallel()

	tests := []struct {
		in   int
		want int
	}{
		{-10, 0},
		{-1, 0},
		{0, 1234}, // filled in below with the package default
		{42, 42},
	}
	defaults := map[string]int{
		"catalog": agentskills.DefaultCatalogMaxBytes,
		"body":    agentskills.DefaultBodyMaxBytes,
	}
	for _, tc := range tests {
		want := tc.want
		if tc.in == 0 {
			want = defaults["catalog"]
		}
		if got := (SkillsConfig{CatalogMaxBytes: tc.in}).EffectiveCatalogMaxBytes(); got != want {
			t.Errorf("EffectiveCatalogMaxBytes(%d) = %d, want %d", tc.in, got, want)
		}
		wantBody := tc.want
		if tc.in == 0 {
			wantBody = defaults["body"]
		}
		if got := (SkillsConfig{MaxBodyBytes: tc.in}).EffectiveMaxBodyBytes(); got != wantBody {
			t.Errorf("EffectiveMaxBodyBytes(%d) = %d, want %d", tc.in, got, wantBody)
		}
	}
}

func TestPromptCacheOptions(t *testing.T) {
	t.Parallel()

	defaults := types.DefaultPromptCacheOptions()

	var nilCfg *Config
	if got := nilCfg.PromptCacheOptions(); !reflect.DeepEqual(got, defaults) {
		t.Fatalf("nil config options = %+v, want defaults %+v", got, defaults)
	}

	// A partial block only overrides the fields that are set.
	cfg := &Config{PromptCaching: PromptCachingConfig{Enabled: false}}
	got := cfg.PromptCacheOptions()
	if got.Enabled {
		t.Error("Enabled override not applied")
	}
	if got.SystemBreakpoint != defaults.SystemBreakpoint || got.ToolsBreakpoint != defaults.ToolsBreakpoint {
		t.Error("unset breakpoints should keep provider defaults")
	}
	if got.HistoryEveryN != defaults.HistoryEveryN || got.MinCacheTokens != defaults.MinCacheTokens {
		t.Error("unset numeric fields should keep provider defaults")
	}

	system, tools, every, minTokens := true, false, 2, 512
	cfg.PromptCaching = PromptCachingConfig{
		SystemBreakpoint: &system,
		ToolsBreakpoint:  &tools,
		HistoryEveryN:    &every,
		MinCacheTokens:   &minTokens,
	}
	got = cfg.PromptCacheOptions()
	if !got.SystemBreakpoint || got.ToolsBreakpoint || got.HistoryEveryN != 2 || got.MinCacheTokens != 512 {
		t.Fatalf("overrides not applied: %+v", got)
	}
}

// plainProvider implements types.LLMProvider but not PromptCacheConfigurer.
type plainProvider struct{}

func (plainProvider) Chat(context.Context, []types.Message) (types.Message, error) {
	return types.Message{}, nil
}
func (plainProvider) ChatStream(context.Context, []types.Message) (<-chan types.StreamMessage, error) {
	return nil, nil
}
func (plainProvider) ChatWithTools(context.Context, []types.Message, []types.Tool) (types.Message, error) {
	return types.Message{}, nil
}
func (plainProvider) ChatWithToolsStream(context.Context, []types.Message, []types.Tool) (<-chan types.StreamMessage, error) {
	return nil, nil
}
func (plainProvider) GetModelName() string { return "plain" }
func (plainProvider) GetModelMetadata() types.ModelMetadata {
	return types.ModelMetadata{Name: "plain"}
}

func TestConfigurePromptCache(t *testing.T) {
	t.Parallel()

	// A provider without prompt-cache support must be left alone.
	ConfigurePromptCache(plainProvider{}, types.PromptCacheOptions{Enabled: true})

	cfg := DefaultConfig()
	cfg.Provider.APIKey = "test-key"
	provider, err := NewOpenAIModelProvider(cfg)
	if err != nil {
		t.Fatalf("NewOpenAIModelProvider: %v", err)
	}
	configurer, ok := provider.(types.PromptCacheConfigurer)
	if !ok {
		t.Fatal("EngineProvider should implement PromptCacheConfigurer")
	}
	want := types.PromptCacheOptions{Enabled: true, SystemBreakpoint: true, HistoryEveryN: 3}
	ConfigurePromptCache(provider, want)
	if got := configurer.PromptCacheOptions(); got != want {
		t.Fatalf("PromptCacheOptions() = %+v, want %+v", got, want)
	}
}

func TestToolPipelineConfigHelpers(t *testing.T) {
	t.Parallel()

	tests := []struct {
		cfg  ToolPipelineConfig
		want bool
	}{
		{ToolPipelineConfig{}, false},
		{ToolPipelineConfig{Enabled: true, Authorizer: ToolPipelineAuthorizerAllowAll}, false},
		{ToolPipelineConfig{Enabled: true, Authorizer: ToolPipelineAuthorizerApproval}, true},
		{ToolPipelineConfig{Enabled: false, Authorizer: ToolPipelineAuthorizerApproval}, false},
	}
	for _, tc := range tests {
		if got := tc.cfg.UsesApprovalAuthorizer(); got != tc.want {
			t.Errorf("UsesApprovalAuthorizer(%+v) = %v, want %v", tc.cfg, got, tc.want)
		}
	}

	scopes := []struct {
		raw  string
		want approval.ApprovalScope
	}{
		{"", approval.ScopeOnce},
		{"once", approval.ScopeOnce},
		{"session", approval.ScopeSession},
		{"workspace", approval.ScopeWorkspace},
		{"always", approval.ScopeAlways},
		{"  always  ", approval.ScopeAlways},
		{"typo", approval.ScopeOnce},
	}
	for _, tc := range scopes {
		if got := (ToolPipelineConfig{ApprovalScope: tc.raw}).EffectiveApprovalScope(); got != tc.want {
			t.Errorf("EffectiveApprovalScope(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

// snapshotRegistry saves the global registry and restores it when the test
// finishes, so registry-mutating tests cannot leak state into later tests.
func snapshotRegistry(t *testing.T) {
	t.Helper()
	registryMu.RLock()
	saved := make(map[string]LLMProviderFactory, len(providerRegistry))
	for name, factory := range providerRegistry {
		saved[name] = factory
	}
	registryMu.RUnlock()
	t.Cleanup(func() {
		registryMu.Lock()
		providerRegistry = saved
		registryMu.Unlock()
	})
}

func TestProviderRegistry(t *testing.T) {
	snapshotRegistry(t)

	called := 0
	RegisterLLMProvider("cfgtest-factory", func(cfg *Config) (types.LLMProvider, error) {
		called++
		if cfg.DefaultModel != "factory-model" {
			t.Errorf("factory got model %q", cfg.DefaultModel)
		}
		return plainProvider{}, nil
	})

	names := GetRegisteredProviders()
	if !containsString(names, "cfgtest-factory") {
		t.Fatalf("GetRegisteredProviders() = %v, want to contain cfgtest-factory", names)
	}

	provider, err := CreateLLMProvider(&Config{DefaultModel: "factory-model", Provider: ProviderConfig{Type: "cfgtest-factory"}})
	if err != nil {
		t.Fatalf("CreateLLMProvider: %v", err)
	}
	if provider == nil || provider.GetModelName() != "plain" {
		t.Fatalf("provider = %v", provider)
	}
	if called != 1 {
		t.Fatalf("factory called %d times, want 1", called)
	}

	if _, err := CreateLLMProvider(&Config{Provider: ProviderConfig{Type: "cfgtest-missing"}}); !errors.Is(err, ErrProviderNotFound) {
		t.Fatalf("missing provider err = %v, want ErrProviderNotFound", err)
	}
}

func TestCreateLLMProviderPropagatesFactoryError(t *testing.T) {
	snapshotRegistry(t)

	sentinel := errors.New("factory failed")
	RegisterLLMProvider("cfgtest-error", func(*Config) (types.LLMProvider, error) {
		return nil, sentinel
	})
	if _, err := CreateLLMProvider(&Config{Provider: ProviderConfig{Type: "cfgtest-error"}}); !errors.Is(err, sentinel) {
		t.Fatalf("err = %v, want sentinel", err)
	}
}

func TestClearProviderRegistry(t *testing.T) {
	snapshotRegistry(t)

	custom := "cfgtest-clear"
	RegisterLLMProvider(custom, func(*Config) (types.LLMProvider, error) { return nil, nil })
	ClearProviderRegistry()
	if names := GetRegisteredProviders(); len(names) != 0 {
		t.Fatalf("registry after clear = %v, want empty", names)
	}
	if _, err := CreateLLMProvider(&Config{Provider: ProviderConfig{Type: custom}}); !errors.Is(err, ErrProviderNotFound) {
		t.Fatalf("err after clear = %v, want ErrProviderNotFound", err)
	}
}

func TestOpenAIProviderFactory(t *testing.T) {
	t.Parallel()

	if _, err := NewOpenAIModelProvider(nil); err == nil {
		t.Fatal("nil config must error")
	}

	cfg := DefaultConfig()
	cfg.Provider.APIKey = "   "
	if _, err := NewOpenAIModelProvider(cfg); !errors.Is(err, cerrors.EC_LLM_API_KEY_REQUIRED) {
		t.Fatalf("empty API key err = %v, want EC_LLM_API_KEY_REQUIRED", err)
	}

	cfg.Provider.APIKey = "test-key"
	cfg.Temperature = 0
	provider, err := NewOpenAIModelProvider(cfg)
	if err != nil {
		t.Fatalf("NewOpenAIModelProvider: %v", err)
	}
	if provider == nil || provider.GetModelName() != cfg.DefaultModel {
		t.Fatalf("provider model = %v, want %q", provider, cfg.DefaultModel)
	}

	cfg.Provider.RetryMaxRetries = intPtr(2)
	cfg.Provider.PreferMaxCompletionTokens = true
	cfg.Temperature = 0.5
	if _, err := NewOpenAIModelProvider(cfg); err != nil {
		t.Fatalf("NewOpenAIModelProvider with retry/prefer flags: %v", err)
	}
}

func TestAnthropicProviderFactory(t *testing.T) {
	t.Parallel()

	if _, err := NewAnthropicModelProvider(nil); err == nil {
		t.Fatal("nil config must error")
	}

	cfg := DefaultConfig()
	cfg.Provider.APIKey = ""
	if _, err := NewAnthropicModelProvider(cfg); !errors.Is(err, cerrors.EC_LLM_API_KEY_REQUIRED) {
		t.Fatalf("empty API key err = %v, want EC_LLM_API_KEY_REQUIRED", err)
	}

	cfg.Provider.APIKey = "test-key"
	cfg.DefaultModel = "claude-sonnet-5-5"
	cfg.Temperature = 0
	cfg.Provider.RetryMaxRetries = intPtr(0)
	provider, err := NewAnthropicModelProvider(cfg)
	if err != nil {
		t.Fatalf("NewAnthropicModelProvider: %v", err)
	}
	if provider == nil || provider.GetModelName() != cfg.DefaultModel {
		t.Fatalf("provider model = %v, want %q", provider, cfg.DefaultModel)
	}
}

func TestBuiltinProvidersAreRegistered(t *testing.T) {
	t.Parallel()

	names := GetRegisteredProviders()
	for _, want := range []string{OpenAIProviderType, AnthropicProviderType} {
		if !containsString(names, want) {
			t.Errorf("registered providers %v missing %q", names, want)
		}
	}
}

func containsString(list []string, want string) bool {
	for _, got := range list {
		if got == want {
			return true
		}
	}
	return false
}

func intPtr(v int) *int { return &v }

func TestProviderThinkingLevelOptsGatewayModelIn(t *testing.T) {
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"end_of_test\",\"message\":\"stop\"}}\n\n")
	}))
	defer srv.Close()

	cfg := DefaultConfig()
	cfg.DefaultModel = "custom-gateway-model"
	cfg.MaxTokens = 20000
	cfg.ThinkingLevel = "high"
	cfg.Provider.APIKey = "test-key"
	cfg.Provider.BaseURL = srv.URL

	provider, err := NewAnthropicModelProvider(cfg)
	if err != nil {
		t.Fatalf("NewAnthropicModelProvider: %v", err)
	}
	stream, err := provider.ChatWithToolsStream(context.Background(), []types.Message{{Role: "user", Content: "hi"}}, nil)
	if err != nil {
		t.Fatalf("ChatWithToolsStream: %v", err)
	}
	for range stream {
	}
	thinking, ok := gotBody["thinking"].(map[string]any)
	if !ok {
		t.Fatalf("thinking parameter missing for custom gateway model: %+v", gotBody)
	}
	if thinking["budget_tokens"] != float64(16384) {
		t.Fatalf("thinking budget = %v, want 16384", thinking["budget_tokens"])
	}
}

func TestProviderThinkingOffSendsDisabled(t *testing.T) {
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"end_of_test\",\"message\":\"stop\"}}\n\n")
	}))
	defer srv.Close()

	cfg := DefaultConfig()
	cfg.DefaultModel = "custom-gateway-model"
	cfg.MaxTokens = 20000
	cfg.ThinkingLevel = "off"
	cfg.Provider.APIKey = "test-key"
	cfg.Provider.BaseURL = srv.URL

	provider, err := NewAnthropicModelProvider(cfg)
	if err != nil {
		t.Fatalf("NewAnthropicModelProvider: %v", err)
	}
	stream, err := provider.ChatWithToolsStream(context.Background(), []types.Message{{Role: "user", Content: "hi"}}, nil)
	if err != nil {
		t.Fatalf("ChatWithToolsStream: %v", err)
	}
	for range stream {
	}
	thinking, ok := gotBody["thinking"].(map[string]any)
	if !ok {
		t.Fatalf("thinking parameter missing for reasoning off: %+v", gotBody)
	}
	if thinking["type"] != "disabled" {
		t.Fatalf("thinking = %+v, want type disabled", thinking)
	}
	if _, ok := thinking["budget_tokens"]; ok {
		t.Fatalf("disabled thinking must not carry budget_tokens: %+v", thinking)
	}
}
