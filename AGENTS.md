# td-alerts

Go alert engine for the Twelve Data hackathon task described in `task-repo/README.md`.

- `make check` is the one gate (generate + clean diff, gofmt, golangci-lint, `go test -race`). Run it before every commit.
- `web/` is the frontend (React, Vite), separate from the engine: `make web-check` is its gate, for commits that touch `web/`, `api/openapi.yaml` or `design/src/*.css`, which `web/` imports. Design and mockups: `design/`.
- Secrets only through `ws-secret run twelvedata/api-key -- <command>` (env `TWELVEDATA_API_KEY`). No key values in files.
- The real Twelve Data API is used only by the final e2e; everything else runs against the stub (reads `testdata/twelvedata/`).
- Architecture: `docs/architecture.md` (layer map, depguard rules, "how to add an operator / indicator / operand / endpoint / config setting / migration").
- Decisions: `docs/adr/` ([0001 modules](docs/adr/0001-modules-with-clean-domain-layout.md), [0002 spec-first](docs/adr/0002-spec-first-web-layer.md), [0003 SQLite WAL](docs/adr/0003-sqlite-wal-single-process.md), [0004 env config](docs/adr/0004-env-only-config.md), [0005 stub-first testing](docs/adr/0005-stub-first-testing.md), [0006 fallbacks for open questions](docs/adr/0006-fallbacks-for-open-questions.md), [0007 organisers: first indicator line](docs/adr/0007-organisers-answer-default-indicator-line.md), [0008 organisers: mixed rules](docs/adr/0008-organisers-answer-mixed-rules.md), [0009 organisers: stream semantics](docs/adr/0009-organisers-answers-stream-semantics.md)).
