# td-alerts

Go alert engine for the Twelve Data hackathon task described in `task-repo/README.md`.

- `make check` is the one gate (generate + clean diff, gofmt, golangci-lint, `go test -race`). Run it before every commit.
- Secrets only through `ws-secret run twelvedata/api-key -- <command>` (env `TWELVEDATA_API_KEY`). No key values in files.
- The real Twelve Data API is used only by the final e2e; everything else runs against the stub (reads `testdata/twelvedata/`).
