GOLANGCI_VERSION := v2.16.0
GOLANGCI := $(CURDIR)/bin/golangci-lint

.PHONY: tools fmt lint test test-alloc bench

# The linter must be built with the module's Go version or newer, otherwise it refuses to run.
tools:
	GOTOOLCHAIN=go1.26.0 GOBIN=$(CURDIR)/bin go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_VERSION)

fmt:
	$(GOLANGCI) fmt

lint:
	$(GOLANGCI) run

test:
	go test -race ./...

# Allocation tests are named *DoesNotAllocate and skip under the race detector.
test-alloc:
	go test -run DoesNotAllocate ./...

bench:
	go test -run '^$$' -bench . -benchmem ./...
