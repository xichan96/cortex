package dino

import (
	"github.com/xichan96/cortex/dino/permission"
)

// SessionToolPolicy is a per-session replacement for the tool-name lists in
// Config.Tools (Allowed / ApprovalRequired / Denied). It is intentionally
// limited to tool names: prompt, skills, and MCP selection stay factory-wide in
// this round.
//
// The three lists are interpreted exactly like Config.Tools:
//
//	Denied           -> permission.ActionDeny
//	ApprovalRequired -> permission.ActionAsk
//	Allowed          -> permission.ActionAllow
//
// Deny wins over ask, and ask wins over allow. When Allowed is non-empty every
// tool not listed (directly or through Denied/ApprovalRequired) is denied, so
// the policy can act as a whitelist. When Allowed is empty no whitelist
// wildcard is added; evaluation then reaches permission.DefaultRuleset's first
// rule, a "*" allow, so an empty policy is unrestricted. This mirrors
// Config.Tools' existing "empty Allowed = unrestricted" semantics.
//
// A policy is a replacement, not an intersection: it replaces Config.Tools and
// Config.Permission for that session. The host is responsible for building a
// correct policy; in particular the factory does not clamp a policy to the
// configured Denied list. A nil *SessionToolPolicy means "use Config".
type SessionToolPolicy struct {
	Allowed          []string
	ApprovalRequired []string
	Denied           []string
}

// SessionToolPolicyProvider resolves the policy for one session. Returning nil
// keeps the factory-wide Config.Tools / Config.Permission behavior for that
// session.
//
// The provider is called for every session creation and, lazily, by the
// pipeline approval authorizer. It may be called concurrently by several
// sessions, so implementations must be safe for concurrent use. It is never
// invoked while the factory or authorizer holds an internal lock: it may call
// back into the factory.
type SessionToolPolicyProvider func(sessionID string) *SessionToolPolicy

// WithSessionToolPolicy installs a per-session tool policy provider. Passing
// nil (or not using the option) keeps the existing Config.Tools /
// Config.Permission behavior unchanged.
//
// The resolved policy drives every tool-name gate for that session:
//
//   - the CreateSession visibility filter (direct, long-term-memory, injected,
//     and tool_search tools);
//   - Deferred tool pre-wrapping (denied Deferred tools are not registered for
//     discovery);
//   - session tools injected through WithSessionTools;
//   - the pipeline approval authorizer, which resolves the evaluator by
//     pipeline.Call.SessionID instead of using the construction-time snapshot.
func WithSessionToolPolicy(provider SessionToolPolicyProvider) FactoryOption {
	return func(f *dinoFactory) {
		f.sessionToolPolicy = provider
		// The approval authorizer is built during construction, before options
		// run; keep its resolver in sync. A nil provider restores the
		// construction-time Config snapshot.
		if f.approvalAuthorizer != nil {
			f.approvalAuthorizer.setSessionToolPolicy(provider)
		}
	}
}

// ruleset builds the tool-name ruleset for this policy using the same rule
// order and wildcard semantics as permission.FromAllowDenyAsk +
// permission.DefaultRuleset in dinoFactory.permissionRuleset.
func (p *SessionToolPolicy) ruleset() permission.Ruleset {
	if p == nil {
		return nil
	}
	return permission.Merge(
		permission.FromAllowDenyAsk(p.Denied, p.ApprovalRequired, p.Allowed),
		permission.DefaultRuleset(),
	)
}

// resolveSessionToolPolicy invokes the host provider outside any factory lock.
// It must be called before f.mu is acquired so host code can re-enter the
// factory without deadlocking.
func (f *dinoFactory) resolveSessionToolPolicy(sessionID string) *SessionToolPolicy {
	if f == nil || f.sessionToolPolicy == nil {
		return nil
	}
	return f.sessionToolPolicy(sessionID)
}

// newSessionEvaluator returns the evaluator for a resolved policy. A nil policy
// falls back to the factory-wide ruleset, so the nil path allocates exactly the
// same evaluator as before this feature.
func (f *dinoFactory) newSessionEvaluator(policy *SessionToolPolicy) *permission.Evaluator {
	if policy != nil {
		return permission.NewEvaluator(policy.ruleset())
	}
	return permission.NewEvaluator(f.permissionRuleset())
}
