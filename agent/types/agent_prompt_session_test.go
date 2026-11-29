package types

import "testing"

// TestEffectiveSystemMessageForSession pins the engine-side precedence: the
// session-aware provider wins, the legacy provider ignores the session id, and
// an empty suffix leaves the static message untouched.
func TestEffectiveSystemMessageForSession(t *testing.T) {
	cfg := &AgentConfig{SystemMessage: "BASE"}
	legacy := func() string { return "LEGACY" }
	withSession := func(sessionID string) string { return "SESSION:" + sessionID }

	t.Run("legacy provider ignores the session id", func(t *testing.T) {
		c := *cfg
		c.SystemPromptProvider = legacy
		if got := c.EffectiveSystemMessageForSession("s1"); got != "BASE\n\nLEGACY" {
			t.Fatalf("got %q", got)
		}
	})

	t.Run("session provider takes precedence", func(t *testing.T) {
		c := *cfg
		c.SystemPromptProvider = legacy
		c.SystemPromptProviderWithSession = withSession
		if got := c.EffectiveSystemMessageForSession("s1"); got != "BASE\n\nSESSION:s1" {
			t.Fatalf("got %q", got)
		}
	})

	t.Run("EffectiveSystemMessage passes an empty session id", func(t *testing.T) {
		c := *cfg
		c.SystemPromptProviderWithSession = withSession
		if got := c.EffectiveSystemMessage(); got != "BASE\n\nSESSION:" {
			t.Fatalf("got %q", got)
		}
	})

	t.Run("empty suffix leaves the base", func(t *testing.T) {
		c := *cfg
		c.SystemPromptProviderWithSession = func(string) string { return "" }
		if got := c.EffectiveSystemMessageForSession("s1"); got != "BASE" {
			t.Fatalf("got %q", got)
		}
	})

	t.Run("nil config", func(t *testing.T) {
		var c *AgentConfig
		if got := c.EffectiveSystemMessageForSession("s1"); got != "" {
			t.Fatalf("got %q", got)
		}
	})
}
