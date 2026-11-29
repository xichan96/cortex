# Per-session tool policy (v1.27)

Status: implemented in `dino/session_policy.go`.

This is a purely additive interface. With no provider installed — or with a
provider that returns `nil` for a session — behavior is identical to v1.26:
`Config.Tools` / `Config.Permission` apply exactly as before.

## Interface

```go
type SessionToolPolicy struct {
    Allowed          []string
    ApprovalRequired []string
    Denied           []string
}

type SessionToolPolicyProvider func(sessionID string) *SessionToolPolicy

func WithSessionToolPolicy(provider SessionToolPolicyProvider) FactoryOption
```

The provider is host code. It is called:

- once for every `CreateSession` (before the factory write lock is taken), and
- lazily by the pipeline approval authorizer, keyed by `pipeline.Call.SessionID`.

It may be called concurrently by several sessions, so implementations must be
safe for concurrent use. It is never invoked while the factory or the
authorizer holds an internal lock, so it may re-enter the factory.

## Semantics

A non-nil policy **replaces** the tool-name ruleset for that session. The
ruleset is built with the same order and wildcard semantics as
`Config.Tools`:

```go
permission.Merge(
    permission.FromAllowDenyAsk(policy.Denied, policy.ApprovalRequired, policy.Allowed),
    permission.DefaultRuleset(),
)
```

Evaluation is first-match:

1. `Denied` → `deny`
2. `ApprovalRequired` → `ask`
3. `Allowed` → `allow`
4. if `Allowed` is non-empty, a trailing `"*" → deny` makes it a whitelist
5. otherwise `DefaultRuleset`'s leading `"*" → allow` applies

Consequences:

- **Deny wins** over ask and allow, even when the same tool also appears in
  `Allowed`.
- **Ask wins** over allow for the same tool.
- **Allowed empty means unrestricted**, matching `Config.Tools.Allowed`: no
  whitelist wildcard is added, so unlisted tools are allowed. An empty
  `SessionToolPolicy{}` is therefore "no tool-name restriction", not "deny
  everything".
- A non-empty `Allowed` is a whitelist: every tool not otherwise listed is
  denied.

## Where the policy is applied

The same resolved policy drives all four tool-name gates:

1. **CreateSession visibility filter** — direct registry tools, long-term
   memory tools, and the `tool_search` tool. Denied tools are not added to the
   engine.
2. **Deferred tool pre-wrapping** — denied Deferred tools are neither
   pre-wrapped nor registered for `tool_search` discovery.
3. **`WithSessionTools` injection** — tools returned by the host provider are
   filtered and wrapped with the session policy, so an injected tool cannot
   escape a session deny.
4. **Pipeline approval authorizer** — when
   `ToolPipeline.Authorizer == "approval"`, `Authorize` resolves the evaluator
   by `Call.SessionID` instead of using the construction-time Config snapshot.
   The resolved evaluator is cached per session and dropped on
   `CloseSession` / `CloseAll` / `Shutdown`.

For ask decisions the existing approval flow is unchanged: the legacy
`ApprovalTool` wrapper when the pipeline is not the approval gate, or the
pipeline broker when it is.

## Relationship to `Config.Tools` / `Config.Permission`

- Provider absent or returns `nil`: `Config.Permission` (when non-empty) or
  `Config.Tools`, i.e. the v1.26 behavior.
- Provider returns a policy: that policy replaces the session ruleset. It is
  **not intersected** with `Config.Tools` or `Config.Permission`. A policy may
  therefore re-allow a tool the factory-wide `Denied` list blocks.
- The factory does not clamp a policy to the configured deny list. The host is
  responsible for constructing a correct policy; this is the explicit
  replacement-vs-merge trade-off.
- `Config.CommandPolicy` and the approval/skill-grant logic are unchanged and
  still layer on top of the tool-name ruleset.

## Dojo migration use case

Dojo currently builds separate "user", "task", and "admin" factories to vary
the tool set per conversation. After this change it can build **one** factory
and supply a provider:

```go
factory, err := dino.NewDinoFactory(cfg,
    dino.WithSessionToolPolicy(func(sessionID string) *dino.SessionToolPolicy {
        scope := lookupSessionScope(sessionID) // user / task / admin
        switch scope {
        case "admin":
            return &dino.SessionToolPolicy{} // unrestricted (Allow empty)
        case "task":
            return &dino.SessionToolPolicy{
                Allowed:          []string{"Read", "Grep", "Glob"},
                ApprovalRequired: []string{"Bash", "Write", "Edit"},
                Denied:           []string{"WebFetch"},
            }
        default: // user
            return &dino.SessionToolPolicy{
                Allowed: []string{"Read", "Grep", "Glob", "WebSearch"},
            }
        }
    }),
)
```

Keep the three scopes in a single table so the admin/user/task differences
live in data rather than in factory construction. Since the policy replaces
the session ruleset, the shared `Config.Tools` can stay at its safest/default
value.

## Known trade-offs

- **Replacement, not intersection.** A policy can broaden access relative to
  `Config.Tools.Denied`. This is intentional: it lets one factory serve several
  trust levels. Hosts must treat the provider as a security boundary.
- **Resolved once per session.** `CreateSession` resolves the policy at
  creation; the pipeline authorizer caches its first resolution. A provider
  that changes its answer mid-session will not affect an already-created
  session. Recreate the session to apply a new policy.
- **Tool names only in v1.27.** This round does not add per-session system
  prompts, skills, or MCP server selection. Per-session base prompts and skill
  visibility were added later in B2a; see
  [session-prompt-skill-filter.md](session-prompt-skill-filter.md).
- **Subagents.** `GetParentRuleset` (the restrict-only parent ceiling for
  subagents) and tools added directly by the factory (`delegate_to_agent`,
  `spawn_agent`, `wait_agent`) remain factory-wide. A per-session policy does
  not currently narrow them.
