GOLANGCI_VERSION := v2.16.0
GOLANGCI := $(CURDIR)/bin/golangci-lint

.PHONY: tools fmt lint test check web-check load image k8s-local pg-local pg-cluster-local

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

# The load test on the stub (docs/load.md): about 11 minutes, so it is not part of check.
# Flags go in LOAD_ARGS, e.g. LOAD_ARGS="-duration 2m"; the run's files land in var/load/<time>/.
load:
	go build -o bin/tdload ./cmd/tdload
	bin/tdload $(LOAD_ARGS)

# The container images (Dockerfile): the engine, and the stub with the local samples baked in (never pushed).
image:
	docker build -t td-alerts:dev .
	docker build --target tdstub --build-context samples="$$(cd testdata/twelvedata && pwd -P)" -t td-alerts-stub:dev .

# Install the chart on a local kind cluster with the stub, run the evals, force-delete the pod and run
# the restart check (scripts/k8s-local.sh; about 5 minutes). Not part of check.
k8s-local:
	scripts/k8s-local.sh

# The evals and the kill -9 restart check on Postgres in Docker (scripts/pg-local.sh; about 2 minutes).
# Not part of check.
pg-local:
	scripts/pg-local.sh

# Two serve processes on one Postgres: evals, rule propagation, /eval/ticks, kill -9 A, restart check on B,
# duplicate alert check (scripts/pg-cluster-local.sh). Not part of check.
pg-cluster-local:
	scripts/pg-cluster-local.sh
