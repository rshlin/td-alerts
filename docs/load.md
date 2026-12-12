# Load test

`make load` (flags in `LOAD_ARGS`) builds `cmd/tdload` and runs it. Not part of `make check`.

## What it does

- Starts the Twelve Data stub in process (REST and WebSocket, credit limit = the configured budget).
  - A proxy in front of REST serves the daily symbols `D0000`…`D4999` as AAPL.
  - It serves live symbols without an intraday recording as BTC/USD (warm-up).
  - It counts calls and 429s per wall-clock minute.
- Starts the real server as a child (`tdload serve` = `td-alerts serve` plus pprof on its own port), with
  its DB under `var/load/<time>/`.
- Creates 10 000 rules of 500 users through the API:
  - 6000 stream rules on 500 live symbols (1–3 symbols each, 12 063 rule-symbol pairs):
    - price and the six local indicators on 1min (60 %), 5min (30 %) and 1h (10 %);
    - 70 % nested `any`/`all`;
    - 1500 of them are single-symbol price-level crossings near the symbol's probed price, so live alerts
      keep coming.
  - 2500 daily rules on 5000 symbols: `rsi`/`sma`/`ema` on 1day, `field` earnings, `crosses_above`.
  - 500 news rules.
  - 1000 indicator rules on 100 `EVAL:` symbols.
- Runs, in parallel: the live feed, `POST /eval/ticks` (5 batches/s of 100 ticks, 5 s event time per
  batch) and the daily and news workers.
- At 50 % of the run it drops the WebSocket; at 30 % it injects a press release.
- At the end it reads every user's alerts, `/metrics` (every 10 s during the run) and the CPU (30 s) and
  heap profiles. Then it restarts the server with a broken rule inserted, to populate
  `tdalerts_rules_skipped_total`.

## Runs (2026-12-12, Apple M-series laptop, stub on the same machine)

| Run | Code | Length | Note |
|---|---|---|---|
| A | before warm-up (6b) | 10 min measured, complete report | live indicators stayed unknown (no warm-up yet); credits, latency and pprof below come from here |
| B | with warm-up (6b merged) | 16 min of a planned 20, stopped early on request | no per-minute credit table (kept in the stopped process); `/metrics`, the profiles and the DB size were read by hand at 16 min |

## Numbers

| What | Run A (10 min) | Run B (16 min, warm-up on) |
|---|---|---|
| Live alert latency, arrival → `detected_at` (from the alerts) | n=959, p50 0.7 ms, p95 1.7 ms, p99 2.5 ms, max 8.1 ms | not collected (stopped run) |
| `POST /eval/ticks`, 100 ticks, commit included | n=2999, p50 19.3 ms, p95 34.7 ms, p99 44.8 ms, max 221 ms | — |
| `tdalerts_alert_latency_seconds` | no observations (never recorded, see gaps) | same |
| Live ticks/s | 318 | 322 (316 395 ticks in 16.4 min) |
| `EVAL:` ticks/s | 500 | 500 |
| Rule evaluations/s (ticks × rules on the tick's symbol) | live 7 700 (24.1 a symbol), eval 5 000 (10 a symbol) | live about 7 800 |
| Credits per minute (budget 610) | 544–547 every minute, max 547; 0 answers of 429 | not tabulated; limiter-enforced; no 429 or credit error in the server log |
| Calls by endpoint | time_series 4201, earnings 800, press_releases 1000 | — |
| RSS | 175 MB at 10 s → 466 MB at 10 min | 572 MB at 16 min (heap in use 494 MB) |
| SQLite (file + WAL) | 39.7 MB | 113 MB |
| WS drop | reconnect 1; feed back in 20–30 s (pending 500 for two samples, then 0) | reconnect 1, pending 0 at the end |
| Restart, 10 000 rules | SIGTERM stop 30 ms; `/healthz` after 510 ms; ready | — |

In run A the alerts were: live 959 (all from the price rules in the first minute, because indicators did
not warm up before 6b), eval 43 634, daily 800 and news 500. The 500 news alerts are one per news rule,
from the injected release.

### Memory

RSS is not flat while the daily worker makes its first pass over 5000 symbols. That pass is estimated at
10–14 minutes at the daily share of the budget (549 a minute); no run completed it.

In both heap profiles the largest entry is `marketdata/service.parseTable`, the daily candle cache: about
500+ bars × 5 columns for each daily symbol. It held 153 MB after 10 minutes and 196 MB after 16 minutes,
about 36 KB per daily answer (run A: 153 MB / 4201 calls). The cache is bounded by the symbols with live
rules: an entry is dropped once it has expired. So it should level off at about 5000 × 36 KB ≈ 180 MB
when every daily symbol is cached. These runs did not last long enough to show that plateau; the
warm-up run was stopped at 16 minutes.

The second entry in run B is `stream/domain.(*Series).Merge` at 43 MB: warm-up bars for 500 symbols × 3
intervals, bounded by the series retention.

## Profiles (top 5)

CPU, run A (30 s at 60 % of the run; 5.0 s of samples, about 17 % of one core):

```
1790ms 35.6%  syscall.rawsyscalln
 350ms  7.0%  runtime.pthread_cond_signal
 140ms  2.8%  github.com/ncruces/go-sqlite3-wasm/v6.load32
 140ms  2.8%  runtime.pthread_cond_wait
 120ms  2.4%  aeshashbody
```

CPU, run B (with warm-up): `syscall.rawsyscalln` 76 %, `pthread_cond_signal` 2.9 %,
`condition.(*Condition).Eval` 2.0 % (cum 4 %), then map lookups. The syscalls are mostly SQLite file I/O
and sockets.

Heap in use, run A (200 MB):

```
152.9MB 76.5%  marketdata/service.parseTable
 10.5MB  5.3%  condition.(*Parser).parseIndicator
  8.0MB  4.0%  condition.(*Parser).parseComparison
  4.5MB  2.3%  stream/service.(*Engine).compile
  2.5MB  1.3%  encoding/json.(*decodeState).objectInterface
```

Heap in use, run B: parseTable 196 MB (66 %), `(*Series).Merge` 43 MB (14 %), parseIndicator 9.5 MB,
parseComparison 6.5 MB, `(*Series).apply` 4.1 MB.

## Metrics seen

| Metric | Value seen |
|---|---|
| `tdalerts_ticks_total` | 192 567 (run A), 316 395 (run B) |
| `tdalerts_feed_reconnects_total` | 1 |
| `tdalerts_feed_pending_symbols` | 0 → 500 during the drop → 0 |
| `tdalerts_feed_data_age_seconds` | up to 57.6 |
| `tdalerts_rules_skipped_total` | 1 after the restart with the broken rule |
| `tdalerts_api_credits_total` | always 0: not wired |
| `tdalerts_api_credits_left` | always 0: not wired |
| `tdalerts_alert_latency_seconds` | 0 observations: not wired |
| `tdalerts_ticks_dropped_total{reason}` | never appeared: no correction was ignored |

## Gaps found (no engine change made here)

1. **`tdalerts_alert_latency_seconds` is now recorded.** `Stream.Ingest` and `Stream.OnTick` call
   `Metrics.AlertLatency(detected_at - tick ReceivedAt)` for each alert after its commit succeeds.
2. **`tdalerts_api_credits_total` and `_left` are now recorded.** `wireMarketData` passes the metrics to
   `marketdata.Options`; the service adds each accounted REST answer to the total and sets the gauge
   from `api-credits-left` when the header is present.
3. **The daily cache keeps 500+ bars × 5 columns for each daily symbol** (≈ 36 KB). With 5000 symbols
   that is about 180 MB. It is bounded, but it is the largest memory cost. It could keep only the
   tail that the rules need.
4. **The feed takes 20–30 s to resubscribe 500 symbols after a drop.** The stub keeps a dropped
   connection's symbols for 10 s, so the first subscribe hits the 500 limit; it is retried after
   `TWELVEDATA_WS_LIMIT_RETRY`.
