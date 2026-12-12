# td-alerts

A Go alert engine on Twelve Data. Users create rules (`all` / `any` / comparisons of price, indicators,
fundamentals and news); the engine watches the live WebSocket stream and the daily candles and records
exactly one alert per firing, also across `kill -9`.

Public URL: https://146-190-177-37.sslip.io (HTTPS through the Caddy edge) and http://201-79-72-189.sslip.io (plain HTTP straight to the engine's load balancer); both run on DigitalOcean Kubernetes in fra1 with the real Twelve Data API. No authentication on the endpoints, as the task asks.
The machine-readable contract is `api/openapi.yaml`, served at `/openapi.json`.

## Run

Needs Go (see `go.mod`) and Python 3 for the scripts.

```sh
scripts/run.sh --stub                     # td-alerts on 127.0.0.1:10000 against a local Twelve Data stub (cmd/tdstub) on a free port
export TWELVEDATA_API_KEY=...             # the real API
scripts/run.sh
```

`scripts/run.sh` builds `bin/td-alerts`, starts `td-alerts serve` and restarts it one second after any
exit. `var/td-alerts.pid` holds the server's PID (not the script's). Every setting is an environment
variable, so the exported key is inherited by each restart. The stub replays recorded samples from
`testdata/twelvedata/`; they are not committed, and tests that need them skip with a message.

- `make check`: regenerates the code from the OpenAPI spec and fails on any diff, checks `gofmt`, runs
  `golangci-lint` (default linters plus `depguard`, see `.golangci.yml`) and `go test -race ./...`.
  `make tools` builds the pinned linter into `bin/` once.
- Organisers' evals: `python3 run_evals.py --url http://127.0.0.1:10000` (from `task-repo/evals`; add
  `--only daily|stream|...`).
- Restart check by hand: `python3 run_evals.py --url ... --only stream --save-state state.json`, then
  `kill -9 $(cat var/td-alerts.pid)`, then `python3 run_evals.py --url ... --after-restart state.json`.
- Automated restart check: `scripts/kill9-check.py` feeds the same random `EVAL:` tick stream twice
  through `POST /eval/ticks`, once with `kill -9` after random acknowledged batches and once without, and
  requires identical alerts (no loss, no repeat). It prints PASS or FAIL.

### Storage

SQLite by default: one file at `DB_PATH`, one instance. With `DATABASE_URL` set the same data lives in
Postgres instead; still one instance. The multi-instance path stays as described in "Running several
instances".

### Settings

Environment only, parsed into one typed config (`app/cli/config.go`); a bad start prints every problem
at once. Every setting has a default that works locally; only the API key is required. The key is a
`secret.Secret`: it prints as `***` in logs and JSON.

| Variable | Default | Meaning |
|---|---|---|
| `TWELVEDATA_API_KEY` | none, required | Twelve Data key |
| `LOG_LEVEL` | `info` | slog level |
| `DB_PATH` | `var/td-alerts.db` | the SQLite file |
| `DATABASE_URL` | empty | Postgres connection URL (a secret, never logged); empty means SQLite at `DB_PATH` |
| `DATABASE_MAX_CONNS` | `10` | Postgres connection pool size |
| `INSTANCE_ID` | the hostname | this instance's name in the cluster and in `X-Forwarded-By` |
| `CLUSTER_REPLICAS` | `1` | instances on one Postgres; above 1 they share the symbols by lease and each uses `TWELVEDATA_CREDITS_PER_MINUTE / CLUSTER_REPLICAS`; ignored with SQLite |
| `CLUSTER_ADVERTISE_URL` | empty | where the other instances reach this one (forwarded `/eval/ticks`); required with Postgres and `CLUSTER_REPLICAS` > 1 |
| `CLUSTER_HEARTBEAT` | `2s` | heartbeat and lease renewal interval |
| `CLUSTER_LEASE_TTL` | `10s` | a member without a heartbeat, and its symbol leases, expire after this (at least twice the heartbeat) |
| `CLUSTER_RESYNC` | `30s` | how often the wanted symbols are read again from the stored rules |
| `HTTP_ADDR` | `127.0.0.1:10000` | listen address |
| `HTTP_MAX_BODY_BYTES` | `1048576` | request body cap (413 above) |
| `HTTP_SHUTDOWN_TIMEOUT` | `10s` | graceful shutdown bound |
| `TWELVEDATA_REST_URL` | `https://api.twelvedata.com` | REST base URL |
| `TWELVEDATA_HTTP_TIMEOUT` | `20s` | one REST call |
| `TWELVEDATA_CREDITS_PER_MINUTE` | `610` | credit budget of one calendar minute |
| `TWELVEDATA_BACKGROUND_RESERVE` | `0.1` | share of the budget that daily and news calls leave to backtest and warm-up |
| `TWELVEDATA_MAX_ATTEMPTS` | `4` | tries of one call that fails on the network or with a 5xx |
| `TWELVEDATA_BACKOFF_BASE` / `_MAX` | `500ms` / `8s` | pause between tries: doubles from base up to max |
| `TWELVEDATA_NO_DATA_TTL` | `24h` | how long "the API has no data for this" is remembered |
| `TWELVEDATA_DAILY_SHORT_CACHE` | `2m` | cache life of a daily answer while the expected latest bar is missing or just closed |
| `TWELVEDATA_DAILY_SHORT_RETRIES` | `3` | short-cache refetches per expected bar, then the recheck below |
| `TWELVEDATA_DAILY_RECHECK` | `1h` | how often a bar that did not come (an exchange holiday) is looked for |
| `TWELVEDATA_DAILY_SETTLE` | `5m` | how long after its close a bar may still change |
| `TWELVEDATA_FUNDAMENTALS_TTL` | `20h` | how long a fundamentals answer is used |
| `TWELVEDATA_WS_URL` | `wss://ws.twelvedata.com/v1/quotes/price` | WebSocket URL |
| `TWELVEDATA_WS_HEARTBEAT` | `10s` | heartbeat interval |
| `TWELVEDATA_WS_SILENCE` | `30s` | no message for this long: reconnect |
| `TWELVEDATA_WS_BACKOFF_MIN` / `_MAX` | `1s` / `15s` | reconnect backoff |
| `TWELVEDATA_WS_RECONCILE` | `1s` | how often the subscribed set is reconciled with the wanted one |
| `TWELVEDATA_WS_LIMIT_RETRY` | `5s` | retry of a subscribe the feed did not confirm or refused for the symbol limit |
| `TWELVEDATA_WS_MAX_SYMBOLS` | `500` | most symbols subscribed at once |
| `STREAM_MAX_IDLE_SYMBOLS` | `1000` | symbols without rules (in practice `EVAL:`) whose candles are kept; the least recently used goes first |
| `STREAM_FLUSH_INTERVAL` | `1s` | how often last ticks and open candles with no transition are written |
| `STREAM_WARMUP_CONCURRENCY` | `4` | warm-up requests in flight (counting those waiting for credits) |
| `STREAM_WARMUP_RETRY` | `15s` | next warm-up request of a pair whose last bar may still change, or after a failed request |
| `STREAM_WARMUP_SETTLE` | `60s` | an answer sent this long after a bar closed proves a bar missing from it is a real hole |
| `DAILY_CONCURRENCY` | `4` | symbols the daily worker checks at once |
| `DAILY_RETRY_AFTER` | `2m` | recheck after a failed daily check or an unknown expiry |
| `NEWS_POLL_INTERVAL` | `5m` | how often each symbol's press releases are polled |
| `NEWS_RETRY_AFTER` | `1m` | repoll after a failed news step |
| `NEWS_CONCURRENCY` | `2` | symbols polled at once |
| `NEWS_PAGE_SIZE` / `NEWS_MAX_PAGES` | `50` / `20` | paging of one symbol's press release list; a longer list fails the step |

## Levels completed

Levels 1 to 8. The engine serves no UI (level 9): the trader's desk is a separate page in [web/](web/README.md).
With the engine running, start it with `cd web && npm ci && npm run dev`.

| Level | What it relies on |
|---|---|
| 1 Daily data | `app/daily`: `GET .../backtest?days=` evaluates a rule on every closed daily candle of its window; the live daily worker checks new closed candles. Data comes through `app/marketdata`. |
| 2 Stream | `app/stream/worker`: one WebSocket client subscribes to the symbols that have stream rules and feeds the same durable engine as `POST /eval/ticks`. |
| 3 Restart | State is committed to the store (SQLite or Postgres) before anything is acknowledged and restored before the server starts (see duplicates, below). `scripts/kill9-check.py` proves it. |
| 4 Indicators on the stream | The engine builds candles from ticks, updates `sma`, `ema`, `rsi`, `macd`, `bbands`, `roc` incrementally (`app/indicator`), and warms them up from `/time_series`. A live (symbol, interval) pair warms up when a rule first needs it, after a restart, and when the feed confirms a subscription again (reconnect, regained slot) with a gap that crossed the pair's interval boundary. It takes one `/time_series` call per pair, asked again after 15 s while the bar before the first local candle may still change; until it is done its indicators are unknown and rules on them neither fire nor re-arm. Nothing about warm-up is stored. Other indicators are not computed on the stream: such a rule gets a 400. |
| 5 Stream at scale | A tick reads only the rules of its symbol; candle retention, idle symbols and subscriptions are bounded (see settings). Measured on the stub with 500 live symbols and 10 000 rules (run A, 10 min, before warm-up): about 320 live ticks/s plus 500 `EVAL:` ticks/s, live alert latency from price rules (arrival to `detected_at`; run A, 10 min, before warm-up) p99 2.5 ms, `POST /eval/ticks` of 100 ticks p99 45 ms ([docs/load.md](docs/load.md)). |
| 6 Fundamentals | `field` operands in daily rules: endpoint plus path, array indexes allowed; a missing path (or an ETF's `earnings`) is absent, so every comparison with it is false. |
| 7 Load | Credit limiter with priorities, request coalescing, caches (see credits). `429` makes everyone wait for the next minute. Load test: 5000 daily symbols kept 544–547 calls a minute under the 610 budget, with no 429 (10-minute run before warm-up); with warm-up of 500 live symbols added, run B (stopped at 16 of a planned 20 min) had no 429 either. RSS grew to 470–570 MB and had not levelled off when the runs ended ([docs/load.md](docs/load.md)). |
| 8 News and earnings | Earnings go through `field`. News is an operand, `{"news": {"max_age_hours": N}}`; one alert per fresh press release. |

On the real API (12 Dec 2026, 16:57 Dubai time), 18 always-true rules on BTC/USD and EUR/USD (sma, ema, rsi,
macd, bbands, roc on 1min, 5min and 1h) warmed up from /time_series and fired within 30 s of creation; all
36 values matched the API's own /sma, /ema, /rsi, /macd, /bbands, /roc on the same closed candle, worst
relative difference 4.6e-7.

## How rules are found for a tick

- A rule is stored with its symbols and compiled once, when it is created or restored. The engine keeps
  a rule index per symbol (`symState.rules` in `app/stream/service/engine.go`). A tick looks up its own
  symbol and evaluates only those rules; no other rule is touched. An `EVAL:` symbol takes exactly the
  same path as a live one.
- Candles are built from ticks per tracked interval (`1min`, `5min`, `1h`, aligned to UTC). A candle
  closes when the first tick of the next interval arrives; only then do indicators read it (`Update`
  once per closed bar). An interval with no tick opens no candle. A live tick older than the symbol's
  current minute is a correction: it sets the close of that closed candle, indicators are recomputed from
  the kept bars, and no rule is evaluated on it.
- A condition evaluates to true, false or undecided over three-valued operands (present, absent,
  unknown). A comparison with an absent operand is false; with an unknown one (warm-up) it is undecided,
  and `all` / `any` propagate that. `crosses_above` and `crosses_below` compare the previous step with
  this one and are true on that step only.
- Daily rules are not on the tick path. `app/daily/worker` groups them by symbol, checks a symbol when
  its cached daily data is due to change (until the next close) and at once after a rule is created.
  News rules have their own worker (`app/news/worker`) that polls each symbol's press releases.
- A rule mixing intraday and `1day` / `field` / `news` operands is a 400 that names both operands
  (ADR 0008).

## How duplicate alerts are prevented

- **State per (rule, symbol).** `active` says whether the condition is true since the rule last fired.
  A rule fires on false to true only, and again only after it was false.
- **One transaction per step.** A stream step writes its alerts, rule states (`active` and `held`), last
  ticks and candles in one store transaction (`app/stream/repository/store.go`). A daily check writes
  alerts, states and the date cursor in one; a news step writes alerts and the decided news ids in one.
  A crash leaves either all of a step or none of it, so no alert is written without the state that
  suppresses it.
- **Commit before acknowledgement.** `POST /eval/ticks` answers `200` only after its step is committed.
  A live step with a transition is committed before the next tick is processed. If a commit fails, memory
  is ahead of the disk, so the process exits and `scripts/run.sh` restarts it from the disk.
- **Restore before serve.** On start the engine is rebuilt from the store (rules, states, last ticks,
  candles; indicators are replayed from the stored bars) before the HTTP server and the feed start.
- **Held across warm-up.** While a pair warms up, a rule keeps its last complete step (`held`, stored with
  the state) and compares against it, so a crossing is not invented or repeated across the gap.
- **Across a restart.** An indicator crossing that happens exactly across a restart may be missed; it is
  never duplicated.
- **Daily and news.** The cursor (last candle date checked) and the set of decided news ids are stored with
  the alert, so a restart or a repeated poll cannot fire the same candle or press release twice. The
  press releases already listed when a rule is first checked are a baseline: they fire only if they are
  newer than the rule's `max_age_hours` before its creation.
- **Evidence.** `scripts/kill9-check.py` (see Run) compares a run with random `kill -9` against an
  undisturbed one.

## How credits are spent

All Twelve Data REST calls go through one service (`app/marketdata/service`); the limiter counts one credit per call (`Config.Costs` is empty); the credit headers correct it downward.

- **Budget.** `TWELVEDATA_CREDITS_PER_MINUTE` (610 by default) per calendar minute. The limiter also reads
  `api-credits-used` / `api-credits-left` from every answer; the header can only lower what the limiter
  thinks is left in the minute, never raise it.
- **Priorities**: backtest, then warm-up, then daily, then news. Daily and news calls leave the last
  `TWELVEDATA_BACKGROUND_RESERVE` share of the minute (10 percent by default) to backtest and warm-up, and
  a waiting higher priority is never overtaken by a lower one.
- **Coalescing.** Identical calls in flight share one request; a later caller with a higher priority
  raises the shared call.
- **Caches.** A daily series is cached until the next close of its exchange (a short cache while the
  expected bar is missing or just closed). Fundamentals are cached for 20 hours. "No data" is remembered
  for 24 hours. Press releases are polled per symbol, not per rule.
- **Fewer calls per rule.** `sma`, `ema`, `rsi`, `macd`, `bbands` and `roc` on daily candles are computed
  locally from one `/time_series` answer; other indicators are fetched from their endpoint. On the stream
  every indicator is local, and warm-up needs one `/time_series` call per live pair (a retry only while its last bar may still change), at the second priority.
- **429.** The limiter stops serving everyone until the next minute, then the call goes again. After three
  429s in a row the call fails; the workers retry it later.
- A failed daily load is an error, never a false value, so a rule neither fires nor re-arms on it.

## Deploy to Kubernetes

The `Dockerfile` builds a static binary into a distroless non-root image (`ENTRYPOINT ["/td-alerts",
"serve"]`, port 10000). The Helm chart is `deploy/helm/td-alerts`: a StatefulSet with one replica and a
PersistentVolumeClaim for the SQLite file (`DB_PATH=/data/td-alerts.db`), a ClusterIP Service on port
80, probes on `/healthz` (startup, liveness) and `/readyz` (readiness), an optional Ingress and
ServiceMonitor, and `/metrics` annotated for Prometheus. Every setting from the table above goes in
`values.env`; the API key comes only from an existing Secret.

Replicas default to 1 (`replicaCount`). Above 1 needs `database.existingSecret` (the chart fails otherwise): the chart then adds a headless Service `<name>-headless`, a PodDisruptionBudget (`maxUnavailable: 1`), preferred pod anti-affinity by hostname, the `POD_NAME`, `INSTANCE_ID`, `CLUSTER_ADVERTISE_URL` and `CLUSTER_REPLICAS` variables, and NetworkPolicy rules for engine-to-engine traffic on 10000. With a database Secret the NetworkPolicy also allows egress to the database on `database.port` (default 25060, DigitalOcean managed Postgres). The StatefulSet's `serviceName` becomes the headless Service when `replicaCount` > 1, and Kubernetes does not allow changing it on a live StatefulSet: scaling a running release from 1 needs `kubectl delete statefulset <name> --cascade=orphan` before `helm upgrade` (the PVCs and pods stay).

```sh
docker build -t registry.example.com/td-alerts:0.1.0 . && docker push registry.example.com/td-alerts:0.1.0
# the key from a file with one line TWELVEDATA_API_KEY=..., never a literal on the command line
kubectl create secret generic td-alerts-twelvedata --from-env-file=twelvedata.env
helm install td-alerts deploy/helm/td-alerts -f deploy/helm/td-alerts/values-example.yaml
```

Postgres instead of the SQLite file (the file's volume stays, unused): put `DATABASE_URL=postgres://...` in a file, create a Secret from it
(never the URL as a literal on the command line) and point the chart at it. The PVC stays, unused.

```sh
kubectl create secret generic td-alerts-database --from-env-file=database.env
helm upgrade --install td-alerts deploy/helm/td-alerts -f deploy/helm/td-alerts/values-example.yaml \
  --set database.existingSecret=td-alerts-database
```

`values-example.yaml` sets the image, the Secret and an Ingress (the host is a placeholder).

DigitalOcean Kubernetes with DigitalOcean Container Registry (`values-digitalocean.yaml`: the
`do-block-storage` class and a `LoadBalancer` Service, so no ingress controller is needed; HTTPS on the
load balancer via the commented `do-loadbalancer-*` annotations and `service.tlsPort`):

```sh
doctl registry login
doctl kubernetes cluster registry add <cluster>     # lets the cluster pull from the registry
docker buildx build --platform linux/amd64 -t registry.digitalocean.com/<registry>/td-alerts:0.1.0 --push .
kubectl create secret generic td-alerts-twelvedata --from-env-file=twelvedata.env
helm install td-alerts deploy/helm/td-alerts -f deploy/helm/td-alerts/values-digitalocean.yaml
kubectl get svc td-alerts                           # EXTERNAL-IP of the load balancer
```

HTTPS without a domain (`edge.*` values): the chart can add Caddy (`caddy:2`) as an edge with its own
LoadBalancer. It serves the app on both `http://` and `https://` for `edge.host` (no redirect) and gets
a Let's Encrypt certificate on its own (HTTP-01 or TLS-ALPN-01), kept on a 1Gi volume across restarts.
The host is the edge load balancer's IP under sslip.io, so the install takes two steps; the app's own
LoadBalancer Service stays as it was:

```sh
helm upgrade --install td-alerts deploy/helm/td-alerts -f deploy/helm/td-alerts/values-digitalocean.yaml \
  --set edge.enabled=true --set edge.host=pending.sslip.io --set edge.tls=internal   # placeholder, no ACME
kubectl get svc td-alerts-edge                      # EXTERNAL-IP a.b.c.d
helm upgrade td-alerts deploy/helm/td-alerts -f deploy/helm/td-alerts/values-digitalocean.yaml \
  --set edge.enabled=true --set edge.host=a-b-c-d.sslip.io
scripts/k8s-netcheck.sh --kubeconfig <file> --context <ctx> --edge-url https://a-b-c-d.sslip.io
```

The edge can also serve the desk (`web/`) on `/` and `/assets/`; every other path still goes to the engine.
Build the edge image with the desk in it and turn it on:

```sh
docker buildx build --platform linux/amd64 -f web/Dockerfile -t registry.digitalocean.com/<registry>/td-alerts-edge:0.1.0 --push .
helm upgrade td-alerts deploy/helm/td-alerts ... --set edge.web=true \
  --set edge.image.repository=registry.digitalocean.com/<registry>/td-alerts-edge --set edge.image.tag=0.1.0
```

`edge.tls=internal` uses Caddy's own CA instead (local tests; `--insecure` in the netcheck).

Local test on kind: `make k8s-local` (`scripts/k8s-local.sh`) builds both images, creates or reuses
the kind cluster `td-alerts` (kubeconfig in `var/kind/kubeconfig`, never `~/.kube/config`), loads the
images, installs the chart with the in-cluster stub (`stub.enabled=true`), runs all eval sections
through a port-forward, force-deletes the pod (the `kill -9` analogue), and runs the restart check.
`scripts/k8s-local.sh --down` removes the release and its volume. The stub image
(`docker build --target tdstub --build-context samples=...`) contains the git-ignored samples, so it is
for local testing only and is never pushed.

Network: the chart adds a NetworkPolicy for the engine pod (`networkPolicy.enabled`, on by default):
ingress only on port 10000, egress only DNS (port 53), TCP 443 to public addresses (the Twelve Data REST
API and WebSocket; RFC1918 and link-local ranges excluded) and, with `stub.enabled`, the stub; more egress
rules go in `networkPolicy.extraEgress`. The pod runs under its own ServiceAccount with no token mounted.
After a deploy, `scripts/k8s-netcheck.sh --kubeconfig <file> --context <ctx> [--url https://<public-url>]
--expect-enforced` checks in about 15 seconds that the pod is Ready with its volume bound, the Service
points at it, an outside client gets `/healthz` and `/readyz`, the pod resolves and reaches the Twelve Data
hosts on 443 (a TLS handshake, no key), and that the policy blocks an in-cluster address on 443, other
cluster ports and ingress on other ports; each check prints one PASS/FAIL line. Without
`--expect-enforced` a CNI that ignores NetworkPolicy gives SKIP instead of FAIL (kind's current kindnet
enforces it; DOKS's Cilium does). `scripts/k8s-local.sh --install` installs on kind without the evals.

## Decisions and open questions

Each decision is an ADR in `docs/adr`:

- [0001](docs/adr/0001-modules-with-clean-domain-layout.md) modules with a pure domain package per module.
- [0002](docs/adr/0002-spec-first-web-layer.md) OpenAPI is the source; the web layer is generated.
- [0003](docs/adr/0003-sqlite-wal-single-process.md) SQLite in WAL mode, one process, a scaling path on paper.
- [0004](docs/adr/0004-env-only-config.md) configuration from the environment only.
- [0005](docs/adr/0005-stub-first-testing.md) tests run against a local stub; the real API only in the final run.
- [0006](docs/adr/0006-fallbacks-for-open-questions.md) fallbacks for the questions we put to the organisers.
- [0007](docs/adr/0007-organisers-answer-default-indicator-line.md) their answer: a multi-line indicator defaults to its first line (`macd`, `upper_band`).
- [0008](docs/adr/0008-organisers-answer-mixed-rules.md) their answer: a mixed stream and daily rule is ours to decide; we return 400.
- [0009](docs/adr/0009-organisers-answers-stream-semantics.md) their answers on empty intervals, warm-up, crossing length and latency.

### Running several instances (a path, not built)

- Today one process owns the store: a SQLite file, or a Postgres database when `DATABASE_URL` is set.
- All durable state goes through ports (the stream's `Store.Commit`, the repositories), and the Postgres
  adapter already exists. What is not built is the multi-instance part: symbol leases, `SKIP LOCKED`
  workers and a credit limiter shared between instances.
- Symbols would be sharded between instances with a lease per symbol; the daily and news workers would
  claim their work with `SELECT … FOR UPDATE SKIP LOCKED`.
- Warm-up keeps no persisted state, so a symbol moving to another instance behaves like a restart: the
  previous step comes only from the stored `held`, and an indicator crossing exactly across the move may
  be missed, never duplicated.
- `EVAL:` bars must stay persisted (no API can rebuild them); live bars could be dropped from storage.

Things a reviewer should know:

- `user_id` in the path only separates users' data; it is not authentication. The endpoints are public
  by the task's contract.
- News: only English press releases count (a language tag starting with `en`); a symbol without English
  releases never fires. `max_age_hours` is at most 720 (400 above). The alert carries `news_id`, `title`
  and `url`. Each poll re-reads a symbol's releases since the oldest of its rules started, capped at
  `NEWS_MAX_PAGES` × `NEWS_PAGE_SIZE` items (1000); a busy symbol may reach the cap after weeks, and then
  its news step fails (a documented limit).
- A backtest of a rule with `field` uses today's fundamentals for the whole window, as the task says.
  News operands are false in a backtest. Intraday indicators cannot be backtested (400).
- Live `triggered_at` is the arrival time of the tick; the feed's minute is in `values.feed_time`.
  `EVAL:` ticks use the tick timestamp.
- An unknown `output` of a multi-line indicator is a 400; without it the first line is used.
- Stream rules accept `1min`, `5min`, `1h`; daily rules `1day`. Other intervals are a 400 with a reason.
- Indicator periods are bounded so a rule can always fill: a lookback above 5000 candles on a stream
  interval or 4635 on `1day` is a 400.

## Architecture

[docs/architecture.md](docs/architecture.md) has the layer map, the import rules and how to add an
operator, indicator, operand, endpoint, setting or migration. Layer rules are enforced by `depguard` in
`make check`, so a wrong import fails the gate.
