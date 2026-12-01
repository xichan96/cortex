## Summary

<!-- What changes, and why? Link the issue/RFC. -->

## Type

- [ ] fix
- [ ] feat
- [ ] refactor
- [ ] test
- [ ] docs / CI
- [ ] breaking change (RFC + migration note required)

## Verification

- [ ] `gofmt -l` clean
- [ ] `go build ./...` / `go vet ./...`
- [ ] `go test -race ./...`
- [ ] coverage floor (≥55%) and layer-boundary gates
- [ ] focused tests added/updated for the changed behaviour
- [ ] `CHANGELOG.md` updated for user-visible changes

## API / compatibility

<!-- New exports, changed signatures, deprecations, migration notes. -->

## Risk

<!-- Shutdown/concurrency/security implications; rollback plan. -->
