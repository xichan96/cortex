# Per-session system prompt and skill filter (B2a)

Status: implemented in `dino/session_prompt_skills.go` (factory options),
`agent/types/agent.go` (session-aware provider), and
`dino/tools/lazy_skill.go` (tool visibility).

This is a purely additive interface. With no provider installed — or one that
returns "no override" / `nil` — behavior is identical to v1.27:
`Config.SystemPrompt` and the factory-wide skill index apply exactly as before.

## Interface

```go
type SessionSystemPromptProvider func(sessionID string) (prompt string, ok bool)

func WithSessionSystemPrompt(provider SessionSystemPromptProvider) FactoryOption

type SessionSkillFilter func(sessionID string, entry *agentskills.Entry) bool

func WithSessionSkillFilter(filter SessionSkillFilter) FactoryOption
```

Both are `FactoryOption`s and must be installed before sessions are created.
The callbacks are host code: they may be called concurrently for different
sessions and may re-enter the factory. The system-prompt provider is never
invoked while the factory lock is held.

## `WithSessionSystemPrompt`

The provider **replaces the base segment** of the composed system prompt; it is
not an append.

- `ok == true` replaces the base that would otherwise be selected
  (`Config.SystemPrompt`, or the home `SYSTEM.md` prompt when agent-home is
  enabled). An empty string with `ok == true` is a real replacement, not a
  request to fall back.
- `ok == false`, or no provider installed, keeps the normal base selection
  unchanged.
- Everything else `composeSystemPrompt` appends still applies, in order:
  base → `APPEND_SYSTEM.md` → context files (deduped against the base) →
  `session.WithExtraSystemPrompt` → injected cortex skills.
- The skill catalog is appended later, per request, by the session-aware
  provider below. This option does not affect it.

Timing: the provider is resolved **once per `CreateSession`**, before the
factory lock is taken and before the duplicate-session check. A later role
change for an existing session requires closing and recreating it. Calling
`CreateSession` again for an existing id invokes the provider but returns the
existing session unchanged.

Engine plumbing:

```go
// agent/types/agent.go
SystemPromptProviderWithSession func(sessionID string) string
func (c *AgentConfig) EffectiveSystemMessageForSession(sessionID string) string
```

The engine calls `EffectiveSystemMessageForSession(ae.SessionID())` for both
`SystemMessage()` and message preparation. The legacy `SystemPromptProvider`
remains supported and is used when the session-aware variant is nil. Callers
without a session (compaction/token estimation via `EffectiveSystemMessage()`)
pass `""`.

## `WithSessionSkillFilter`

The session filter is layered **on top of** `Config.Skills.Filter`:

| Layer | Where | Scope |
|---|---|---|
| `Skills.Filter` | discovery / index construction | one factory |
| `WithSessionSkillFilter` | every catalog render and skill-tool lookup | one session |

The session layer can only **narrow**: it is applied to entries that already
passed `Skills.Filter` and survived discovery. It cannot re-add an entry, and
it cannot see skills excluded by `Skills.Filter`.

Applied to:

1. **Model-visible catalog.** `CreateSession` installs
   `AgentConfig.SystemPromptProviderWithSession = skillIndexPromptForSession`.
   Every LLM request renders `Index.Advertisable()` filtered for that session,
   so the same factory serves different `available_skills` blocks per session.
2. **`skill` tool lookup/load.** `LazySkillTool` reads the session id from the
   tool context (`types.SessionIDFromContext`) and checks the filter after
   resolving the name. A hidden skill returns the identical
   `skill not found: <name>` error as an unknown one, and its body is never
   read, observed, or granted.

Not applied to (host-facing, deliberately factory-wide):

- `DinoFactory.SkillIndex()` — the raw metadata index.
- `DinoFactory.GetSkills()` — metadata listing.
- `DinoFactory.SkillAllowedTools` / `GrantSkillAllowedTools` — explicit host
  operations, e.g. `/skill:name` expansion.

Hosts that need per-session visibility in their UI must apply their own filter
to these entries (Dojo already filters by role).

`disable-model-invocation` continues to work as before: such skills are absent
from the advertised catalog but explicitly loadable if the session filter
allows them.

### Session id semantics

An empty session id means **no filtering**; the filter is not invoked. This is
the v1.27 behavior and keeps paths without a session id compatible:

- Engine-driven tool calls always carry the id: `CreateSession` passes
  `engine.Options.SessionID`, and the engine stamps every tool context with
  `types.WithSessionID`.
- Subagents receive the parent's context (`delegate_to_agent` and
  `spawn_agent` both derive their context from it), so the skill tool filter
  follows the parent session. Their system prompt does not include the skill
  catalog (pre-existing behavior).
- Direct host calls to `tool.Execute(context.Background(), ...)` have no id and
  are therefore unfiltered. Hosts that expand skills themselves should check
  visibility before calling the tool.

## Cache and invalidation

There is **no per-session catalog or lookup cache**.

- The catalog is rendered from `Index.Advertisable()` on every LLM request; the
  session filter is evaluated on that fresh slice.
- The skill tool evaluates the filter on every `Execute`.
- `ReloadSkills` rebuilds the index in place (keeping `Skills.Filter`). The next
  catalog render and tool call automatically see the new entries and apply the
  session filter again — there is no separate invalidation step.
- `CloseSession` / `CloseAll` have no per-session filter state to drop. A host
  filter that keeps its own per-session map is responsible for its own cleanup;
  the factory does not call back with a "session closed" event.
- Reusing a session id after close re-resolves the system-prompt provider and
  uses the current filter for the new session.

The reload-time catalog-budget warning is computed from the factory-wide
catalog, not from any single session's filtered view.

## Dojo single-factory usage

Dojo currently builds separate factories per role. With both options one
factory can serve user / task / admin sessions:

```go
factory, err := dino.NewDinoFactory(cfg,
    dino.WithSessionSystemPrompt(func(sessionID string) (string, bool) {
        switch roleOf(sessionID) {
        case "admin":
            return adminSystemPrompt, true
        case "task":
            return taskSystemPrompt, true
        default:
            return "", false // user sessions keep cfg.SystemPrompt
        }
    }),
    dino.WithSessionSkillFilter(func(sessionID string, entry *agentskills.Entry) bool {
        return skillAllowedForRole(roleOf(sessionID), entry.Name)
    }),
)
```

Keep role data in one table. Put absolute exclusions (never loadable by anyone)
in `cfg.Skills.Filter` so they never enter the index; use the session filter
for role-dependent visibility.

## Known trade-offs

- **Prompt override is resolved once per session.** Changing a session's role
  requires recreating the session. The skill catalog, by contrast, is refreshed
  on every request.
- **Visibility is not an access-control boundary.** Hidden skill bodies still
  exist on disk and remain readable through `SkillIndex().LoadBody` or plain
  filesystem tools. Combine with `WithSessionToolPolicy` / command policy when a
  skill must be truly unreachable.
- **Host-facing listings are unfiltered.** `GetSkills`, `SkillIndex`, and the
  explicit grant helpers expose the factory-wide view; a UI must filter itself
  if it wants to mirror the model's view.
- **Empty session id bypasses the filter.** Token estimation/compaction uses
  the factory-wide catalog, and host calls without a session context are
  unfiltered by design.
- **Factory-level and session-level filters are layered, not merged.** The
  session filter cannot inspect or re-admit a `Skills.Filter`-excluded entry; it
  also cannot know about it, which is the intended safety direction.
- **Provider lifecycle.** The factory does not notify host callbacks on
  `CloseSession`; long-lived per-session state belongs to the host.
