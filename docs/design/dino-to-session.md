# Dino → Session Rename (v1.75.0)

> Status: accepted
> Target: v1.75.0, one-time breaking change
> Module path: **unchanged** (`github.com/xichan96/cortex`). No `/v2`.

## Decisions

- The L3 package is named `session`, with the existing `dino/session` promoted
  to the root package (avoiding `session/session`).
- The root `dino` facade is deleted. No compatibility package is kept.
- Import paths change from `cortex/dino/...` to `cortex/session/...`.
- Exported `Dino*` identifiers are renamed (`Factory`, `New`, etc.).
- On-disk state moves from `./dino_sessions` to `.cortex/sessions` (and
  `.cortex/traces`), with a one-time rename migration and tests.
- This is a deliberate breaking release; downstream hosts must update imports
  and identifiers.

## Target tree

```text
cortex/
├── pkg/                      L1
├── agent/                    L2
├── session/                  L3 (was dino)
│   ├── session.go event.go info.go planner.go snapshot.go wake.go
│   ├── factory/ client/ config/ chatstore/ mem/ agent/ tools/
│   ├── permission/ policy/ sandbox/ queue/ trace/ task/ verify/
│   └── proto/ store/ transport/ runtime/
└── agentapi/                 L4
```

## PR 1 — atomic directory and import migration

```bash
rm -rf dino/session/dino_sessions
git mv dino session
git mv session/session/proto     session/proto
git mv session/session/store     session/store
git mv session/session/transport session/transport
git mv session/session/runtime   session/runtime
git mv session/session/*.go      session/
rmdir session/session
git rm session/facade.go session/facade_test.go
```

Rewrite imports with longest prefixes first:

```bash
find . -name '*.go' -not -path './vendor/*' -not -path './.claude/*' -print0 \
 | xargs -0 sed -i '' \
   -e 's#cortex/dino/session/proto#cortex/session/proto#g' \
   -e 's#cortex/dino/session/store#cortex/session/store#g' \
   -e 's#cortex/dino/session/transport#cortex/session/transport#g' \
   -e 's#cortex/dino/session/runtime#cortex/session/runtime#g' \
   -e 's#cortex/dino/session#cortex/session#g' \
   -e 's#cortex/dino/#cortex/session/#g' \
   -e 's#cortex/dino"#cortex/session"#g'
```

Then:

- remove import aliases (`dinoTools`, `dinoAgent`, `dinoMem`, `dinoQueue`,
  `cortexsession`) where the package name already matches;
- fix `session/task/{swapper,types,types_test}.go` to use `*session.Session`;
- move `examples/dino` → `examples/session`, update imports and prefixes;
- add `session/doc.go` describing L3;
- verify no subpackage imports the root `session` package (no cycles).

## PR 2 — identifiers

- `client.DinoFactory` → `client.Factory`
- `factory.DinoFactory` alias → `factory.Factory`
- `factory.NewDinoFactory` → `factory.New`
- delete root `dino.DinoFactory` / `dino.NewDinoFactory` (facade is gone)
- `managerResultFromDino` → `managerResultFromSession`
- `agentapi/dinoruntime` → `agentapi/sessionruntime`
- extension source ID `dino-session` → `session` (accept both when reading)
- error text `dino.Config` → `session.Config`

## PR 3 — disk paths

| Old | New |
|---|---|
| `./dino_sessions` | `.cortex/sessions` |
| `./dino_sessions/traces` | `.cortex/traces` |
| `dino_sessions/transcripts` | `.cortex/sessions/transcripts` |

At startup, if the new directory does not exist and the old one does, rename it
once and log `DEPRECATED: moved <old> to <new>`. Add a test that the old
directory is migrated without data loss. Update `.gitignore` to `.cortex/` and
`examples/session` persistence defaults.

## PR 4 — docs, CI, tooling

- Makefile bench/layer paths: `dino` → `session`
- CI layer/fuzz paths and error messages
- `.golangci.yml` exclude paths
- issue template area label
- README / README-CN architecture trees and “agent vs Dino” section
- move `dino/README*.md` to `session/`, keep Dino as the product name built on
  the session layer
- `docs/design/package-layout.md`, `VERSIONING.md`, `CHANGELOG.md`
- add `docs/MIGRATION-v2.md` (despite the name, it documents the v1.75.0
  breaking migration; no `/v2` module is created)
- add a one-line “historical document” banner to `docs/design/review-*.md`

## Validation

```bash
gofmt -l agent session pkg agentapi cmd examples
go build ./...
go vet ./...
go test -race ./... -count=1 -timeout=10m
go list -deps ./agent/... | grep 'cortex/session'   # must be empty
go list -deps ./pkg/...   | grep 'cortex/agent'     # must be empty
grep -rn 'cortex/dino\|dino_sessions\|NewDinoFactory\|DinoFactory' --include='*.go' . | grep -v vendor
```

## Risks

- The import move is atomic: intermediate states do not compile.
- Downstream hosts break; ship the migration table and a sed helper.
- Persisted data must migrate safely; the old path is only removed after a
  successful rename.
- Wire-visible strings (`dino-session`) must be accepted on read for one
  release even if writes use `session`.
