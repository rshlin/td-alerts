GOLANGCI_VERSION := v2.16.0
GOLANGCI := $(CURDIR)/bin/golangci-lint

.PHONY: tools fmt lint test check web-check

# The linter must be built with the module's Go version or newer, otherwise it refuses to run.
tools:
	GOTOOLCHAIN=go1.26.0 GOBIN=$(CURDIR)/bin go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_VERSION)

fmt:
	gofmt -w $$(git ls-files '*.go')

lint:
	$(GOLANGCI) run

test:
	go test -race ./...

# The one gate: generated code is committed, formatting is clean, lint and tests pass.
# The diff check covers only the spec and the generated code, so unrelated work in progress
# does not fail it. File walks use tracked files only, so .worktrees/, task-repo/ and .local/
# never fail the gate.
check:
	go generate ./...
	git diff --exit-code -- api app/api
	test -z "$$(git status --porcelain -- api app/api)"
	test -z "$$(gofmt -l $$(git ls-files '*.go'))"
	$(GOLANGCI) run
	go test -race ./...

# The frontend's own gate (web/): the engine's gate needs no Node.
web-check:
	cd web && npm ci --no-fund --no-audit && npm run check
