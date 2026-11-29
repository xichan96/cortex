package dino

import (
	"context"
	"strings"
	"testing"

	"github.com/xichan96/cortex/agent/home"
	agentskills "github.com/xichan96/cortex/agent/skills"
	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/dino/session"
)

// newSessionFeatureFactory builds a factory for the B2a options and tears it
// down together with any sessions it created.
func newSessionFeatureFactory(t *testing.T, cfg *Config, opts ...FactoryOption) *dinoFactory {
	t.Helper()
	raw, err := NewDinoFactory(cfg, opts...)
	if err != nil {
		t.Fatalf("NewDinoFactory: %v", err)
	}
	df := raw.(*dinoFactory)
	t.Cleanup(func() {
		df.CloseAll()
		_ = df.Shutdown(context.Background())
	})
	return df
}

func executeSkillToolWithContext(t *testing.T, tool types.Tool, ctx context.Context, input map[string]interface{}) (string, error) {
	t.Helper()
	out, err := tool.Execute(ctx, input)
	if err != nil {
		return "", err
	}
	s, ok := out.(string)
	if !ok {
		t.Fatalf("skill tool returned %T, want string", out)
	}
	return s, nil
}

// TestSessionSystemPromptTwoSessions pins the replacement/fallback contract:
// a session with ok=true replaces the base prompt, an uncovered session keeps
// the factory base, an empty override still replaces it, and ExtraSystemPrompt
// keeps appending in every case.
func TestSessionSystemPromptTwoSessions(t *testing.T) {
	cfg := getTestConfig()
	cfg.SystemPrompt = "FACTORY-BASE"

	provider := func(sessionID string) (string, bool) {
		switch sessionID {
		case "sess-user":
			return "USER-BASE", true
		case "sess-task":
			return "TASK-BASE", true
		case "sess-empty":
			// ok=true with an empty string is a real replacement, not a fallback.
			return "", true
		default:
			return "", false
		}
	}
	df := newSessionFeatureFactory(t, cfg, WithSessionSystemPrompt(provider))

	cases := []struct {
		sid     string
		extra   string
		want    []string
		notWant []string
	}{
		{
			sid:     "sess-user",
			extra:   "SESSION-EXTRA",
			want:    []string{"USER-BASE", "SESSION-EXTRA"},
			notWant: []string{"FACTORY-BASE", "TASK-BASE"},
		},
		{
			sid:     "sess-task",
			want:    []string{"TASK-BASE"},
			notWant: []string{"FACTORY-BASE", "USER-BASE"},
		},
		{
			// No entry: the factory-wide base is the fallback.
			sid:     "sess-plain",
			extra:   "PLAIN-EXTRA",
			want:    []string{"FACTORY-BASE", "PLAIN-EXTRA"},
			notWant: []string{"USER-BASE", "TASK-BASE"},
		},
		{
			sid:     "sess-empty",
			want:    nil,
			notWant: []string{"FACTORY-BASE", "USER-BASE"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.sid, func(t *testing.T) {
			var opts []session.Option
			if tc.extra != "" {
				opts = append(opts, session.WithExtraSystemPrompt(tc.extra))
			}
			sess, err := df.CreateSession(context.Background(), tc.sid, opts...)
			if err != nil {
				t.Fatalf("CreateSession: %v", err)
			}
			got := sess.GetAgent().SystemMessage()
			for _, want := range tc.want {
				if !strings.Contains(got, want) {
					t.Errorf("system prompt missing %q:\n%s", want, got)
				}
			}
			for _, notWant := range tc.notWant {
				if strings.Contains(got, notWant) {
					t.Errorf("system prompt must not contain %q:\n%s", notWant, got)
				}
			}
		})
	}
}

// TestSessionSystemPromptProviderRunsOutsideFactoryLock mirrors the tool-policy
// guarantee: the host provider may re-enter the factory, so CreateSession must
// resolve it before taking f.mu.
func TestSessionSystemPromptProviderRunsOutsideFactoryLock(t *testing.T) {
	var df *dinoFactory
	provider := func(string) (string, bool) {
		if df == nil {
			t.Fatal("factory not assigned before provider call")
		}
		if !df.mu.TryLock() {
			t.Error("SessionSystemPromptProvider was called while the factory lock was held")
			return "", false
		}
		df.mu.Unlock()
		return "", false
	}
	df = newSessionFeatureFactory(t, getTestConfig(), WithSessionSystemPrompt(provider))
	if _, err := df.CreateSession(context.Background(), "sess-lock"); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
}

// TestComposeSystemPromptWithBaseOverride pins the composition order with an
// override: APPEND_SYSTEM.md, context files and the session extra still apply,
// while both the config base and the home SYSTEM.md base are replaced.
func TestComposeSystemPromptWithBaseOverride(t *testing.T) {
	f := &dinoFactory{
		config: &Config{SystemPrompt: "CONFIG-BASE"},
		home: &homeEnv{
			systemPrompt:       "HOME-BASE",
			appendSystemPrompt: "APPEND-PART",
			context: []home.ContextFile{
				{Path: "/ctx/AGENTS.md", Scope: "project", Content: "CONTEXT-PART"},
			},
		},
	}

	override := f.composeSystemPromptWithBase("EXTRA-PART", "SESSION-BASE", true)
	for _, want := range []string{"SESSION-BASE", "APPEND-PART", "CONTEXT-PART", "EXTRA-PART"} {
		if !strings.Contains(override, want) {
			t.Errorf("override composition missing %q:\n%s", want, override)
		}
	}
	for _, notWant := range []string{"CONFIG-BASE", "HOME-BASE"} {
		if strings.Contains(override, notWant) {
			t.Errorf("override must replace %q:\n%s", notWant, override)
		}
	}

	// hasBase=false is the original path: the home SYSTEM.md still wins over
	// Config.SystemPrompt.
	fallback := f.composeSystemPromptWithBase("EXTRA-PART", "IGNORED-BASE", false)
	if !strings.Contains(fallback, "HOME-BASE") || strings.Contains(fallback, "IGNORED-BASE") {
		t.Errorf("fallback composition should keep HOME-BASE and ignore the override:\n%s", fallback)
	}
}

// TestSessionSkillFilterPerSession pins the filtering contract: two sessions
// see different catalogs, the skill tool treats a hidden skill exactly like an
// unknown one, the layer never re-adds an entry removed by Config.Skills.Filter,
// and a missing session id keeps the unfiltered behavior.
func TestSessionSkillFilterPerSession(t *testing.T) {
	root := t.TempDir()
	writeLazySkill(t, root, "alpha", "alpha", "Alpha skill.", "", "ALPHA-BODY")
	writeLazySkill(t, root, "beta", "beta", "Beta skill.", "", "BETA-BODY")
	writeLazySkill(t, root, "globalhidden", "globalhidden", "Factory-hidden skill.", "", "GH-BODY")

	cfg := getTestConfig()
	cfg.Skills = SkillsConfig{
		Paths:    []string{root},
		AutoLoad: true,
		// The factory-level filter removes the entry before it reaches any
		// session; the session filter must not be able to bring it back.
		Filter: func(entry *agentskills.Entry) bool { return entry.Name != "globalhidden" },
	}
	filter := func(sessionID string, entry *agentskills.Entry) bool {
		switch sessionID {
		case "sess-alpha":
			return entry.Name == "alpha" || entry.Name == "gamma"
		case "sess-beta":
			return entry.Name == "beta"
		default:
			return true
		}
	}
	df := newSessionFeatureFactory(t, cfg, WithSessionSkillFilter(filter))
	ctx := context.Background()

	alphaSess, err := df.CreateSession(ctx, "sess-alpha")
	if err != nil {
		t.Fatalf("CreateSession(alpha): %v", err)
	}
	betaSess, err := df.CreateSession(ctx, "sess-beta")
	if err != nil {
		t.Fatalf("CreateSession(beta): %v", err)
	}
	allSess, err := df.CreateSession(ctx, "sess-all")
	if err != nil {
		t.Fatalf("CreateSession(all): %v", err)
	}

	assertPrompt := func(name, got string, want, notWant []string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(got, "<name>"+w+"</name>") {
				t.Errorf("%s catalog missing %q:\n%s", name, w, got)
			}
		}
		for _, w := range notWant {
			if strings.Contains(got, "<name>"+w+"</name>") {
				t.Errorf("%s catalog must not contain %q:\n%s", name, w, got)
			}
		}
	}
	assertPrompt("sess-alpha", alphaSess.GetAgent().SystemMessage(), []string{"alpha"}, []string{"beta", "globalhidden"})
	assertPrompt("sess-beta", betaSess.GetAgent().SystemMessage(), []string{"beta"}, []string{"alpha", "globalhidden"})
	assertPrompt("sess-all", allSess.GetAgent().SystemMessage(), []string{"alpha", "beta"}, []string{"globalhidden"})

	tool := findSkillTool(t, df, "skill")
	alphaCtx := types.WithSessionID(ctx, "sess-alpha")
	betaCtx := types.WithSessionID(ctx, "sess-beta")

	// Hidden by the session filter: the error is the same as for an unknown
	// name, so the model cannot distinguish "hidden" from "does not exist".
	if _, err := executeSkillToolWithContext(t, tool, alphaCtx, map[string]interface{}{"skill_name": "beta"}); err == nil {
		t.Fatal("sess-alpha must not load beta")
	} else if !strings.Contains(err.Error(), "skill not found: beta") {
		t.Errorf("hidden skill error = %q, want the unknown-skill error", err)
	}
	if _, err := executeSkillToolWithContext(t, tool, betaCtx, map[string]interface{}{"skill_name": "alpha"}); err == nil {
		t.Fatal("sess-beta must not load alpha")
	}
	if out, err := executeSkillToolWithContext(t, tool, alphaCtx, map[string]interface{}{"skill_name": "alpha"}); err != nil {
		t.Fatalf("sess-alpha load alpha: %v", err)
	} else if !strings.Contains(out, "ALPHA-BODY") {
		t.Errorf("alpha body missing:\n%s", out)
	}
	if out, err := executeSkillToolWithContext(t, tool, betaCtx, map[string]interface{}{"skill_name": "beta"}); err != nil {
		t.Fatalf("sess-beta load beta: %v", err)
	} else if !strings.Contains(out, "BETA-BODY") {
		t.Errorf("beta body missing:\n%s", out)
	}

	// No session id in the context: documented as "no filtering" (v1.27
	// behavior for host-side and non-session callers).
	for _, name := range []string{"alpha", "beta"} {
		if _, err := executeSkillToolWithContext(t, tool, ctx, map[string]interface{}{"skill_name": name}); err != nil {
			t.Errorf("context without session id should not filter %s: %v", name, err)
		}
	}
	if _, err := executeSkillToolWithContext(t, tool, types.WithSessionID(ctx, ""), map[string]interface{}{"skill_name": "beta"}); err != nil {
		t.Errorf("empty session id should not filter: %v", err)
	}
	// The factory filter still wins even though sess-all's filter says yes.
	if _, err := executeSkillToolWithContext(t, tool, types.WithSessionID(ctx, "sess-all"), map[string]interface{}{"skill_name": "globalhidden"}); err == nil {
		t.Fatal("session filter must not re-add a factory-filtered skill")
	}

	// ReloadSkills replaces the index; the same filter applies to the new
	// entries on the next render and lookup without any explicit invalidation.
	writeLazySkill(t, root, "gamma", "gamma", "Gamma skill.", "", "GAMMA-BODY")
	if err := df.ReloadSkills(ctx); err != nil {
		t.Fatalf("ReloadSkills: %v", err)
	}
	assertPrompt("sess-alpha after reload", alphaSess.GetAgent().SystemMessage(), []string{"alpha", "gamma"}, []string{"beta", "globalhidden"})
	assertPrompt("sess-beta after reload", betaSess.GetAgent().SystemMessage(), []string{"beta"}, []string{"alpha", "gamma"})
	if out, err := executeSkillToolWithContext(t, tool, alphaCtx, map[string]interface{}{"skill_name": "gamma"}); err != nil {
		t.Fatalf("sess-alpha load gamma after reload: %v", err)
	} else if !strings.Contains(out, "GAMMA-BODY") {
		t.Errorf("gamma body missing:\n%s", out)
	}
	if _, err := executeSkillToolWithContext(t, tool, betaCtx, map[string]interface{}{"skill_name": "gamma"}); err == nil {
		t.Fatal("sess-beta must still hide gamma after reload")
	}
	if _, err := executeSkillToolWithContext(t, tool, alphaCtx, map[string]interface{}{"skill_name": "globalhidden"}); err == nil {
		t.Fatal("factory-filtered skill must stay hidden after reload")
	}

	// SkillIndex/GetSkills stay factory-wide (documented host-facing view).
	if _, ok := df.SkillIndex().Get("beta"); !ok {
		t.Error("SkillIndex must stay factory-wide and include beta")
	}
}

// TestSessionPromptSkillNilProviderMatchesBaseline is the regression guard: no
// options and explicitly nil options must all keep the v1.27 behavior.
func TestSessionPromptSkillNilProviderMatchesBaseline(t *testing.T) {
	root := t.TempDir()
	writeLazySkill(t, root, "alpha", "alpha", "Alpha skill.", "", "ALPHA-BODY")
	writeLazySkill(t, root, "beta", "beta", "Beta skill.", "", "BETA-BODY")

	cases := map[string][]FactoryOption{
		"no options":                 nil,
		"nil system prompt provider": {WithSessionSystemPrompt(nil)},
		"nil skill filter":           {WithSessionSkillFilter(nil)},
		"both nil":                   {WithSessionSystemPrompt(nil), WithSessionSkillFilter(nil)},
	}
	for name, opts := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := getTestConfig()
			cfg.SystemPrompt = "BASE-PROMPT"
			cfg.Skills = SkillsConfig{Paths: []string{root}, AutoLoad: true}
			df := newSessionFeatureFactory(t, cfg, opts...)

			for _, sid := range []string{"s1", "s2"} {
				sess, err := df.CreateSession(context.Background(), sid)
				if err != nil {
					t.Fatalf("CreateSession(%s): %v", sid, err)
				}
				got := sess.GetAgent().SystemMessage()
				for _, want := range []string{"BASE-PROMPT", "<name>alpha</name>", "<name>beta</name>"} {
					if !strings.Contains(got, want) {
						t.Errorf("session %s prompt missing %q:\n%s", sid, want, got)
					}
				}
			}

			tool := findSkillTool(t, df, "skill")
			for _, name := range []string{"alpha", "beta"} {
				if _, err := executeSkillToolWithContext(t, tool, context.Background(), map[string]interface{}{"skill_name": name}); err != nil {
					t.Errorf("nil provider must leave %s loadable: %v", name, err)
				}
			}
		})
	}
}
