# 0002. Spec-first web layer

Status: accepted

`api/openapi.yaml` is the source of truth. `oapi-codegen` v2.9 runs as a `go tool` and generates the
models, the gin routes, the strict server interface and the embedded spec into `app/api/types.gen.go` and `app/api/server.gen.go`.

- The generated file is committed; `make check` regenerates it and fails on any diff.
- `Condition` and `Tick` keep full schemas in the spec but arrive in Go as `json.RawMessage`
  (`x-go-type`), so the domain parser can report errors with paths such as `condition.all[1].right`.
- Only `/metrics` and `/openapi.json` are registered by hand.
- The server maps `apperr` kinds to 400/404/503 and every other error to a logged 500.

Consequence: a new endpoint starts in the spec, and the compiler lists every controller that must change.
