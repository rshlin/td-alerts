# Architecture

One Go process, one SQLite file (or one Postgres database), one OpenAPI spec. Code lives under `app/<module>/{domain,service,
controller,repository,worker}`; each layer is its own Go package, so the compiler and `depguard`
(see `.golangci.yml`) hold the boundaries. The decisions are in [docs/adr](adr/).

## Layer map

```
api/openapi.yaml --go generate--> app/api/types.gen.go (DTOs) + app/api/server.gen.go (gin routes, strict server, embedded spec)
cmd/td-alerts/main.go -> app/cli (cobra: serve) -> app/server (gin.New + explicit middleware)

app/condition    core: condition AST, parsing, operand and operator registries, three-valued Eval
app/indicator    core: API catalog, incremental indicators
app/rules        domain, service, controller, repository
app/alerts       domain, service, controller, repository
app/stream       domain (candles, book), service (engine, durable stream), repository, controller (eval ticks), worker (WebSocket feed); live pairs warm up from one /time_series call each, nothing about it stored
app/marketdata   domain, service (credit limiter, coalescing, daily and fundamentals cache, news), client (Twelve Data HTTP)
app/daily        domain, service (live check, backtest), repository, controller (backtest), worker
app/news         domain, service, repository, worker
app/platform     apperr, secret, timefmt, sqlite (+ migrations), postgres (+ migrations), metrics: separate packages, never import modules
```

| Layer | Where | May import |
|---|---|---|
| Core | `app/condition`, `app/indicator` | standard library only (condition also imports indicator); no I/O, SQL, HTTP, clocks |
| Domain | `app/<module>/domain` | standard library, core, `platform/apperr`, other modules' `domain`; no SQL, net, os |
| Service | `app/<module>/service` | core, domains, `platform/apperr`, its own ports (small interfaces declared by the consumer) |
| Controller / worker | `app/<module>/controller`, `.../worker` | generated types, WebSocket, timers, services |
| Repository / client | `app/<module>/repository`, `app/marketdata/client` | SQLite or Postgres, Twelve Data HTTP |
| Wiring | `app/cli` | everything concrete |

Dependencies point inward. Time and ids are injected (`func() time.Time`), so tests are deterministic.

## Storage adapters

Each module with storage has two adapters behind the same port: `app/<module>/repository/sqlite` and
`app/<module>/repository/postgres`. `app/cli` picks one for all modules: Postgres when `DATABASE_URL` is
set, SQLite at `DB_PATH` otherwise. The contract tests in `app/<module>/repository/repotest` run against
both adapters, so they behave the same.

## Rules that enforce it

`.golangci.yml` runs the default linters plus `depguard`. Each list has a message that names the fix.

| List | Applies to | Effect |
|---|---|---|
| `core-indicator`, `core-condition` | `app/indicator`, `app/condition` | standard library plus each other as allowed; nothing else |
| `no-io` | core and every `domain` | denies `database/sql`, `net`, `os`, `syscall` |
| `domain` | `app/*/domain` | only the standard library, core, `platform/apperr`, module domains |
| `service` | `app/*/service` | denies gin, SQL, the SQLite driver, prometheus, WebSocket, `app/api`, `app/server`, `app/cli`, `platform/sqlite`, `platform/metrics`, `marketdata/client`, and every controller, repository and worker |
| `platform` | `app/platform/**` | denies `td-alerts/app/` except `app/platform/` |
| `shared-repositories` | everything but the stream, daily, news, alerts, rules repositories and `app/cli` | denies `alerts/repository`, `rules/repository` (their `Insert` and `SaveState` take a `*sql.Tx` and are for other repositories only) |
| `app-no-stub`, `stub-no-app` | `app` and `internal/tdstub` | production code never imports the stub, the stub never imports `app` |

depguard matches by prefix, with no globs. A new module adds itself to the `domain` and `service` lists.

## Recipes

Every recipe ends with `make check`. Anything that touches the contract starts in `api/openapi.yaml`.

**Add an operator.** Add one entry to the operator registry in `app/condition` (name, arity, three-valued
evaluation). Describe it in the `Operator` enum of the spec, run `go generate ./...`, and add the case to
the contract test that compares the spec with the registry; that test fails if you forget either side.

**Add an indicator.** Put one file in `app/indicator` that implements `Indicator` (`Update`, `Value`,
`Ready`) and add its name to the `local` set in `catalog.go`. Without it the engine asks the API for
the indicator. Its parameters and outputs come from `technical_indicators.json`; the spec and the
contract test list them.

**Add an operand.** Add one entry to the operand registry in `app/condition`. The entry owns parsing and
the class (stream or daily). Its data comes from a source behind `Load(ctx, symbol, keys) (Frame, error)`
in `app/daily/service` or the stream engine. Add the schema to the spec.

**Add an endpoint.** Add the operation to `api/openapi.yaml` (success, 400/404/503 where they apply,
and the `Error` default), run `go generate ./...`, commit the generated file, then implement the new
method of `api.StrictServerInterface` in the module's controller. Return `apperr` errors; `app/server`
maps their kinds (`Invalid` 400, `NotFound` 404, `Unavailable` 503) and nothing else.

**Add a config setting.** Add a field with `env` and `envDefault` tags to the module's config struct in
its `app/cli/wire_<module>.go` (or `app/server/config.go` for HTTP). Give it a sane default, check it in
that struct's `Validate()` (return every problem, not the first), and type secrets as `secret.Secret`.
Read it only through the config; no `os.Getenv`.

**Add a migration.** Add the next numbered file `app/platform/sqlite/migrations/NNNNN_name.sql` with goose
`-- +goose Up` and `Down` sections. Tables are `STRICT`; times are unix nanoseconds. The embedded files are
applied on start before the read pool opens. Never edit an applied migration after it has shipped.

## Observability

Every response carries `X-Request-ID` (the caller's, if it is 1 to 128 printable characters, else a
new one) and every log line written with the request context carries `request_id`. `/healthz` means the
process is alive. `/readyz` runs the registered `server.Check`s (SQLite always; the live feed registers
its own) and answers 503 `{"error": "not ready: <check>, ..."}` when one fails: the failing check names
only, their reasons go to the log. `/metrics` is Prometheus; only `app/platform/metrics` imports it, and
services record through small interfaces.
