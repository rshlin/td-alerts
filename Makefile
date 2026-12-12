GOLANGCI_VERSION := v2.16.0
GOLANGCI := $(CURDIR)/bin/golangci-lint

.PHONY: tools fmt lint test check

# The linter must be built with the module's Go version or newer, otherwise it refuses to run.
tools:
	GOTOOLCHAIN=go1.26.0 GOBIN=$(CURDIR)/bin go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_VERSION)

fmt:
	gofmt -w .

lint:
	$(GOLANGCI) run

test:
	go test -race ./...

# The one gate: generated code is committed, formatting is clean, lint and tests pass.
check:
	go generate ./...
	git diff --exit-code
	test -z "$$(gofmt -l .)"
	$(GOLANGCI) run
	go test -race ./...
