GO ?= go

.PHONY: all build fmt vet test race cover layers vuln tidy bench clean

all: fmt vet build test

build:
	$(GO) build ./...

fmt:
	gofmt -w $$(find agent dino pkg agentapi cmd examples -name '*.go' -type f)

vet:
	$(GO) vet ./...

test:
	$(GO) test ./... -count=1 -timeout=10m

race:
	$(GO) test -race ./... -count=1 -timeout=10m

cover:
	$(GO) test ./... -coverprofile=coverage.out -count=1
	$(GO) tool cover -func=coverage.out | tail -1

# Enforce docs/design/package-layout.md.
layers:
	@! $(GO) list -deps ./agent/... | grep -q 'github.com/xichan96/cortex/dino'
	@! $(GO) list -deps ./agent/... | grep -q 'github.com/xichan96/cortex/agentapi'
	@! $(GO) list -deps $$( $(GO) list ./pkg/... | grep -v '/pkg/mcp$$' ) | grep -q 'github.com/xichan96/cortex/agent/'
	@echo "layer boundaries OK (pkg/mcp is a time-boxed deprecated shim)"

vuln:
	GOFLAGS=-mod=mod $(GO) run golang.org/x/vuln/cmd/govulncheck@v1.10.0 ./...

api:
	PATH="$$PATH:$$($(GO) env GOPATH)/bin" scripts/check-api.sh $${BASE:-v1.74.0}

tidy:
	$(GO) mod tidy
	$(GO) mod vendor
	$(GO) mod tidy -diff

bench:
	$(GO) test -run '^$$' -bench . -benchmem ./agent/engine ./dino/queue ./pkg/eventbus

clean:
	rm -f coverage.out quickstart sbom.json
	$(GO) clean -testcache
