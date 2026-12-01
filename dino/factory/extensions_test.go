package factory

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/extensions"
	"github.com/xichan96/cortex/agent/home"
	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/dino/session"
)

const extensionEventsProviderName = "mock-extension-events"

// registerExtensionEventsProvider installs a streaming mock that emits a proper
// "chunk" so the session produces assistant message events.
func registerExtensionEventsProvider(t *testing.T, response string) {
	t.Helper()
	RegisterLLMProvider(extensionEventsProviderName, func(*Config) (types.LLMProvider, error) {
		return &transcriptLiveProvider{response: response}, nil
	})
}

// extensionEventRecorder subscribes to registry events and records counts and
// envelope copies for assertions.
type extensionEventRecorder struct {
	mu        sync.Mutex
	counts    map[extensions.Event]int
	envelopes []extensions.EventEnvelope
	onEvent   map[extensions.Event]func()
}

func newExtensionEventRecorder(reg *extensions.Registry, events []extensions.Event) (*extensionEventRecorder, error) {
	rec := &extensionEventRecorder{
		counts:  make(map[extensions.Event]int, len(events)),
		onEvent: make(map[extensions.Event]func()),
	}
	for _, event := range events {
		event := event
		if _, err := reg.Events().On(event, func(_ context.Context, env *extensions.EventEnvelope) (extensions.EventResult, error) {
			rec.mu.Lock()
			rec.counts[event]++
			rec.envelopes = append(rec.envelopes, *env)
			hook := rec.onEvent[event]
			rec.mu.Unlock()
			if hook != nil {
				hook()
			}
			return extensions.EventResult{}, nil
		}); err != nil {
			return nil, err
		}
	}
	return rec, nil
}

func (r *extensionEventRecorder) setHook(event extensions.Event, fn func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.onEvent[event] = fn
}

func (r *extensionEventRecorder) count(event extensions.Event) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.counts[event]
}

func (r *extensionEventRecorder) snapshot() []extensions.EventEnvelope {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]extensions.EventEnvelope(nil), r.envelopes...)
}

func TestExtensionEventsDispatchSessionLifecycle(t *testing.T) {
	const (
		sessionID     = "ext-events-session"
		prompt        = "prompt-that-must-not-leak-8123"
		assistantText = "assistant-reply-that-must-not-leak"
	)
	registerExtensionEventsProvider(t, assistantText)

	reg := extensions.NewRegistry()
	rec, err := newExtensionEventRecorder(reg, []extensions.Event{
		extensions.EventSessionStart,
		extensions.EventTurnStart,
		extensions.EventTurnEnd,
		extensions.EventMessageStart,
		extensions.EventMessageUpdate,
		extensions.EventMessageEnd,
		extensions.EventSessionShutdown,
	})
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}

	turnEnded := make(chan struct{})
	var once sync.Once
	rec.setHook(extensions.EventTurnEnd, func() { once.Do(func() { close(turnEnded) }) })

	cfg := getTestConfig()
	cfg.Provider.Type = extensionEventsProviderName
	factory, err := NewDinoFactory(cfg, WithExtensionRegistry(reg))
	if err != nil {
		t.Fatalf("NewDinoFactory: %v", err)
	}
	defer factory.Shutdown(context.Background())

	ctx := context.Background()
	sess, err := factory.CreateSession(ctx, sessionID)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if got := rec.count(extensions.EventSessionStart); got != 1 {
		t.Fatalf("session_start count after CreateSession = %d, want 1", got)
	}

	sess.Input() <- prompt
	select {
	case <-turnEnded:
	case <-time.After(10 * time.Second):
		t.Fatal("turn_end extension event not received")
	}

	if got := rec.count(extensions.EventTurnStart); got != 1 {
		t.Errorf("turn_start count = %d, want 1", got)
	}
	if got := rec.count(extensions.EventTurnEnd); got != 1 {
		t.Errorf("turn_end count = %d, want 1", got)
	}
	if got := rec.count(extensions.EventMessageStart); got < 2 {
		t.Errorf("message_start count = %d, want at least 2 (user + assistant)", got)
	}
	if got := rec.count(extensions.EventMessageUpdate); got < 1 {
		t.Errorf("message_update count = %d, want at least 1", got)
	}
	if got := rec.count(extensions.EventMessageEnd); got < 2 {
		t.Errorf("message_end count = %d, want at least 2 (user + assistant)", got)
	}

	factory.CloseSession(sessionID)
	if got := rec.count(extensions.EventSessionShutdown); got != 1 {
		t.Fatalf("session_shutdown count after CloseSession = %d, want 1", got)
	}

	// Correlation ids and telemetry safety: every envelope carries the session
	// id, turn events carry a turn id, and no payload embeds prompt or output.
	for _, env := range rec.snapshot() {
		if env.SessionID != sessionID {
			t.Errorf("%s envelope session id = %q, want %q", env.Event, env.SessionID, sessionID)
		}
		switch env.Event {
		case extensions.EventTurnStart, extensions.EventTurnEnd:
			if env.TurnID == "" {
				t.Errorf("%s envelope has empty turn id", env.Event)
			}
		}
		payload, err := json.Marshal(env.Payload)
		if err != nil {
			t.Fatalf("marshal %s payload: %v", env.Event, err)
		}
		if strings.Contains(string(payload), prompt) {
			t.Errorf("%s payload leaked prompt text: %s", env.Event, payload)
		}
		if strings.Contains(string(payload), assistantText) {
			t.Errorf("%s payload leaked model output: %s", env.Event, payload)
		}
	}
}

func TestExtensionEventsHandlerErrorsAreIsolated(t *testing.T) {
	const sessionID = "ext-events-errors"
	registerExtensionEventsProvider(t, "ok")

	reg := extensions.NewRegistry()
	failing := func(context.Context, *extensions.EventEnvelope) (extensions.EventResult, error) {
		return extensions.EventResult{}, errors.New("boom")
	}
	for _, event := range []extensions.Event{extensions.EventSessionStart, extensions.EventTurnStart, extensions.EventMessageEnd} {
		if _, err := reg.Events().On(event, failing); err != nil {
			t.Fatalf("subscribe %s: %v", event, err)
		}
	}

	turnEnded := make(chan struct{})
	var once sync.Once
	if _, err := reg.Events().On(extensions.EventTurnEnd, func(context.Context, *extensions.EventEnvelope) (extensions.EventResult, error) {
		once.Do(func() { close(turnEnded) })
		return extensions.EventResult{}, nil
	}); err != nil {
		t.Fatalf("subscribe turn_end: %v", err)
	}

	cfg := getTestConfig()
	cfg.Provider.Type = extensionEventsProviderName
	factory, err := NewDinoFactory(cfg, WithExtensionRegistry(reg))
	if err != nil {
		t.Fatalf("NewDinoFactory: %v", err)
	}
	defer factory.Shutdown(context.Background())

	sess, err := factory.CreateSession(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("CreateSession must succeed despite failing session_start handler: %v", err)
	}
	sess.Input() <- "hello"
	select {
	case <-turnEnded:
	case <-time.After(10 * time.Second):
		t.Fatal("turn did not complete despite extension handler errors")
	}
	factory.CloseSession(sessionID)
}

func TestExtensionEventsCloseAllEmitsShutdown(t *testing.T) {
	registerExtensionEventsProvider(t, "ok")

	reg := extensions.NewRegistry()
	var mu sync.Mutex
	shutdowns := 0
	if _, err := reg.Events().On(extensions.EventSessionShutdown, func(context.Context, *extensions.EventEnvelope) (extensions.EventResult, error) {
		mu.Lock()
		defer mu.Unlock()
		shutdowns++
		return extensions.EventResult{}, nil
	}); err != nil {
		t.Fatalf("subscribe: %v", err)
	}

	cfg := getTestConfig()
	cfg.Provider.Type = extensionEventsProviderName
	factory, err := NewDinoFactory(cfg, WithExtensionRegistry(reg))
	if err != nil {
		t.Fatalf("NewDinoFactory: %v", err)
	}
	defer factory.Shutdown(context.Background())

	ctx := context.Background()
	for _, id := range []string{"ext-events-a", "ext-events-b"} {
		if _, err := factory.CreateSession(ctx, id); err != nil {
			t.Fatalf("CreateSession %s: %v", id, err)
		}
	}
	factory.CloseAll()

	mu.Lock()
	defer mu.Unlock()
	if shutdowns != 2 {
		t.Fatalf("session_shutdown count after CloseAll = %d, want 2", shutdowns)
	}
}

// Ensure the sink maps tool session events to tool_execution_* notifications.
// Driven directly (no provider round trip) to keep the mapping unit-focused.
func TestExtensionEventSinkMapsToolEvents(t *testing.T) {
	reg := extensions.NewRegistry()
	rec, err := newExtensionEventRecorder(reg, []extensions.Event{
		extensions.EventToolExecutionStart,
		extensions.EventToolExecutionUpdate,
		extensions.EventToolExecutionEnd,
	})
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}

	sink := newExtensionEventSink(reg, "ext-events-tools")
	sink.emitSessionStart()
	sink.OnEvent(&session.Event{Type: session.EventTypeToolCall, ToolName: "Read", ToolCallID: "call-1", ToolInput: map[string]any{"path": "/secret"}})
	sink.OnEvent(&session.Event{Type: session.EventTypeToolInputDelta, ToolName: "Read", ToolCallID: "call-1", Content: "secret-args"})
	sink.OnEvent(&session.Event{Type: session.EventTypeToolResult, ToolName: "Read", ToolCallID: "call-1", ToolOutput: "secret-output"})

	if got := rec.count(extensions.EventToolExecutionStart); got != 1 {
		t.Errorf("tool_execution_start = %d, want 1", got)
	}
	if got := rec.count(extensions.EventToolExecutionUpdate); got != 1 {
		t.Errorf("tool_execution_update = %d, want 1", got)
	}
	if got := rec.count(extensions.EventToolExecutionEnd); got != 1 {
		t.Errorf("tool_execution_end = %d, want 1", got)
	}

	for _, env := range rec.snapshot() {
		if env.ToolCallID != "call-1" {
			t.Errorf("%s tool call id = %q, want call-1", env.Event, env.ToolCallID)
		}
		payload, err := json.Marshal(env.Payload)
		if err != nil {
			t.Fatalf("marshal %s payload: %v", env.Event, err)
		}
		for _, leaked := range []string{"/secret", "secret-args", "secret-output"} {
			if strings.Contains(string(payload), leaked) {
				t.Errorf("%s payload leaked tool data %q: %s", env.Event, leaked, payload)
			}
		}
	}
}

type schemaExtensionTool struct {
	calls int
}

func (t *schemaExtensionTool) Name() string        { return "ext_hello" }
func (t *schemaExtensionTool) Description() string { return "says hello" }
func (t *schemaExtensionTool) Schema() map[string]any {
	return map[string]any{
		"type":       "object",
		"x-test-tag": true,
		"properties": map[string]any{"name": map[string]any{"type": "string"}},
	}
}
func (t *schemaExtensionTool) Execute(_ context.Context, input json.RawMessage) (any, error) {
	t.calls++
	return map[string]any{"echo": string(input)}, nil
}

type bareExtensionTool struct{}

func (t *bareExtensionTool) Name() string        { return "ext_bare" }
func (t *bareExtensionTool) Description() string { return "no schema" }
func (t *bareExtensionTool) Execute(_ context.Context, input json.RawMessage) (any, error) {
	return string(input), nil
}

func findTool(tools []types.Tool, name string) types.Tool {
	for _, tool := range tools {
		if tool.Name() == name {
			return tool
		}
	}
	return nil
}

func TestNewDinoFactory_ExtensionToolWiring(t *testing.T) {
	reg := extensions.NewRegistry()
	tool := &schemaExtensionTool{}
	if err := reg.RegisterTool(extensions.Registration{
		Name:    "ext_hello",
		Version: "1.2.3",
		Source:  extensions.SourceInfo{Kind: extensions.SourceBuiltin},
	}, tool); err != nil {
		t.Fatalf("RegisterTool: %v", err)
	}

	factory, err := NewDinoFactory(getTestConfig(), WithExtensionRegistry(reg))
	if err != nil {
		t.Fatalf("NewDinoFactory: %v", err)
	}
	defer factory.Shutdown(context.Background())

	adapted := findTool(factory.GetTools(), "ext_hello")
	if adapted == nil {
		t.Fatal("extension tool ext_hello was not registered")
	}
	if adapted.Description() != "says hello" {
		t.Errorf("description = %q", adapted.Description())
	}
	schema := adapted.Schema()
	if schema["x-test-tag"] != true {
		t.Errorf("schema = %+v, want schema from SchemaProvider", schema)
	}
	if adapted.Metadata().ToolType != "extension" {
		t.Errorf("tool type = %q, want extension", adapted.Metadata().ToolType)
	}

	out, err := adapted.Execute(context.Background(), map[string]any{"name": "cortex"})
	if err != nil {
		t.Fatalf("adapted Execute: %v", err)
	}
	if tool.calls != 1 {
		t.Fatalf("extension tool calls = %d, want 1", tool.calls)
	}
	echo, ok := out.(map[string]any)["echo"].(string)
	if !ok || echo == "" {
		t.Fatalf("output = %+v, want echo of raw args", out)
	}
}

func TestNewDinoFactory_ExtensionToolSchemaFallback(t *testing.T) {
	reg := extensions.NewRegistry()
	if err := reg.RegisterTool(extensions.Registration{Name: "ext_bare"}, &bareExtensionTool{}); err != nil {
		t.Fatalf("RegisterTool: %v", err)
	}

	factory, err := NewDinoFactory(getTestConfig(), WithExtensionRegistry(reg))
	if err != nil {
		t.Fatalf("NewDinoFactory: %v", err)
	}
	defer factory.Shutdown(context.Background())

	adapted := findTool(factory.GetTools(), "ext_bare")
	if adapted == nil {
		t.Fatal("extension tool ext_bare was not registered")
	}
	schema := adapted.Schema()
	if schema["type"] != "object" {
		t.Fatalf("fallback schema = %+v, want permissive object schema", schema)
	}
}

// trustFixture writes a workspace with project-provided executable resources
// (settings, skills, SYSTEM.md) plus an AGENTS.md context file, all under a
// temporary agent home and working directory.
type trustFixture struct {
	root string
	cwd  string
}

func newTrustFixture(t *testing.T) *trustFixture {
	t.Helper()
	return &trustFixture{root: t.TempDir(), cwd: t.TempDir()}
}

func (f *trustFixture) writeProjectResources(t *testing.T) {
	t.Helper()
	writeTestFile(t, filepath.Join(f.root, "SYSTEM.md"), "GLOBAL SYSTEM")
	writeTestFile(t, filepath.Join(f.cwd, "AGENTS.md"), "project context")
	writeTestFile(t, filepath.Join(f.cwd, ".cortex", "settings.json"), `{"default_model":"project-model"}`)
	writeTestFile(t, filepath.Join(f.cwd, ".cortex", "SYSTEM.md"), "PROJECT SYSTEM")
	writeTestFile(t, filepath.Join(f.cwd, ".cortex", "skills", "project-skill", "SKILL.md"),
		"---\nname: project-skill\ndescription: project skill\n---\n")
}

// writeTrustJSON writes <root>/trust.json with a decision for the fixture CWD.
// Keys are canonical paths, matching FileTrustStore lookup.
func (f *trustFixture) writeTrustJSON(t *testing.T, allowed bool) {
	t.Helper()
	data, err := json.Marshal(map[string]bool{home.CanonicalPath(f.cwd): allowed})
	if err != nil {
		t.Fatalf("marshal trust.json: %v", err)
	}
	writeTestFile(t, filepath.Join(f.root, "trust.json"), string(data))
}

func (f *trustFixture) config() HomeConfig {
	return HomeConfig{Enabled: true, Root: f.root, CWD: f.cwd, ProjectTrust: "ask"}
}

func requireProjectLoaded(t *testing.T, env *homeEnv) {
	t.Helper()
	if !env.trusted {
		t.Fatal("env.trusted = false, want trusted")
	}
	if env.systemPrompt != "PROJECT SYSTEM" {
		t.Errorf("system prompt = %q, want project override", env.systemPrompt)
	}
	if !containsString(env.skillRoots(), filepath.Join(env.paths.CWD, ".cortex", "skills")) {
		t.Errorf("skill roots = %v, want project skills dir", env.skillRoots())
	}
	if got := env.resolved.Sources["default_model"]; got != home.LayerProject {
		t.Errorf("default_model source = %v, want project layer", got)
	}
	if env.resolved.Settings.DefaultModel != "project-model" {
		t.Errorf("default_model = %q, want project-model", env.resolved.Settings.DefaultModel)
	}
}

func requireProjectSkipped(t *testing.T, env *homeEnv) {
	t.Helper()
	if env.trusted {
		t.Fatal("env.trusted = true, want untrusted")
	}
	if env.systemPrompt != "GLOBAL SYSTEM" {
		t.Errorf("system prompt = %q, want global SYSTEM.md", env.systemPrompt)
	}
	if containsString(env.skillRoots(), filepath.Join(env.paths.CWD, ".cortex", "skills")) {
		t.Errorf("skill roots = %v, must not include project skills", env.skillRoots())
	}
	if got := env.resolved.Sources["default_model"]; got == home.LayerProject {
		t.Errorf("default_model source = project, want project layer skipped")
	}
}

func requireProjectContext(t *testing.T, env *homeEnv) {
	t.Helper()
	var joined strings.Builder
	for _, cf := range env.context {
		joined.WriteString(cf.Content)
	}
	if !strings.Contains(joined.String(), "project context") {
		t.Errorf("context files = %q, want project AGENTS.md regardless of trust", joined.String())
	}
}

func TestLoadHomeEnv_TrustMissingJSONAskSkipsProjectResources(t *testing.T) {
	f := newTrustFixture(t)
	f.writeProjectResources(t)

	env, err := loadHomeEnv(f.config())
	if err != nil {
		t.Fatalf("loadHomeEnv: %v", err)
	}
	requireProjectSkipped(t, env)
	requireProjectContext(t, env)
}

func TestLoadHomeEnv_TrustJSONAllowedLoadsProjectResources(t *testing.T) {
	f := newTrustFixture(t)
	f.writeProjectResources(t)
	f.writeTrustJSON(t, true)

	env, err := loadHomeEnv(f.config())
	if err != nil {
		t.Fatalf("loadHomeEnv: %v", err)
	}
	requireProjectLoaded(t, env)
	requireProjectContext(t, env)
}

func TestLoadHomeEnv_TrustJSONDeniedSkipsProjectResources(t *testing.T) {
	f := newTrustFixture(t)
	f.writeProjectResources(t)
	f.writeTrustJSON(t, false)

	cfg := f.config()
	// A stored denial wins over the default policy.
	cfg.ProjectTrust = "always"

	env, err := loadHomeEnv(cfg)
	if err != nil {
		t.Fatalf("loadHomeEnv: %v", err)
	}
	requireProjectSkipped(t, env)
	requireProjectContext(t, env)
}

func TestLoadHomeEnv_TrustOverrideAllowed(t *testing.T) {
	f := newTrustFixture(t)
	f.writeProjectResources(t)
	f.writeTrustJSON(t, false)

	cfg := f.config()
	cfg.TrustOverride = home.TrustAllowed

	env, err := loadHomeEnv(cfg)
	if err != nil {
		t.Fatalf("loadHomeEnv: %v", err)
	}
	requireProjectLoaded(t, env)
}

func TestLoadHomeEnv_TrustHandlerAllowed(t *testing.T) {
	f := newTrustFixture(t)
	f.writeProjectResources(t)

	var seen home.TrustRequest
	cfg := f.config()
	cfg.ProjectTrust = "never" // handler must win over the default policy
	cfg.TrustHandler = func(ctx context.Context, req home.TrustRequest) (home.TrustDecision, bool, error) {
		seen = req
		return home.TrustAllowed, true, nil
	}

	env, err := loadHomeEnv(cfg)
	if err != nil {
		t.Fatalf("loadHomeEnv: %v", err)
	}
	requireProjectLoaded(t, env)
	if seen.Mode != home.TrustModeNonInteractive {
		t.Errorf("handler mode = %v, want non-interactive", seen.Mode)
	}
	if seen.CWD != f.cwd {
		t.Errorf("handler cwd = %q, want %q", seen.CWD, f.cwd)
	}
	if !containsString(seen.Reasons, filepath.Join(f.cwd, ".cortex", "SYSTEM.md")) {
		t.Errorf("handler reasons = %v, want existing project SYSTEM.md listed", seen.Reasons)
	}
}

func TestLoadHomeEnv_TrustHandlerDenied(t *testing.T) {
	f := newTrustFixture(t)
	f.writeProjectResources(t)
	f.writeTrustJSON(t, true) // handler must win over a stored allow

	cfg := f.config()
	cfg.TrustHandler = func(ctx context.Context, req home.TrustRequest) (home.TrustDecision, bool, error) {
		return home.TrustDenied, true, nil
	}

	env, err := loadHomeEnv(cfg)
	if err != nil {
		t.Fatalf("loadHomeEnv: %v", err)
	}
	requireProjectSkipped(t, env)
}

func TestLoadHomeEnv_ContextFilesIgnoreTrust(t *testing.T) {
	cases := []struct {
		name    string
		allowed bool
	}{
		{name: "denied", allowed: false},
		{name: "allowed", allowed: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newTrustFixture(t)
			f.writeProjectResources(t)
			f.writeTrustJSON(t, tc.allowed)

			env, err := loadHomeEnv(f.config())
			if err != nil {
				t.Fatalf("loadHomeEnv: %v", err)
			}
			requireProjectContext(t, env)
		})
	}
}
