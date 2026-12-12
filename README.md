# td-alerts

td-alerts reads a flooded market feed, checks every price against many thousands of alert
rules, and streams the alerts to their owners over server-sent events (SSE). It is one Go
process that keeps its state in memory; only the rules are on disk.

## Quick start

It needs Go 1.26. Run each command in its own terminal, in this directory:

```sh
go run ./cmd/flood -symbols 100 -rate 20000 -ts-step 50us -ticks 1000000000
FEED=ws FEED_URL=ws://127.0.0.1:9100/ws go run ./cmd/td-alerts
./scripts/rules.sh demo && open http://127.0.0.1:8080/
```

The first is a market simulator, the second the engine. The third creates two rules and
opens the page (`open` is macOS; elsewhere use a browser). Use `127.0.0.1`, not
`localhost`, which may reach another program over IPv6. Rules stay in `var/rules.db` after
a restart.

The page shows latency once a client reads a full stream:
`curl -N '127.0.0.1:8080/alerts/stream?owner=demo'`.

## How a tick becomes an alert

```
feed ─> transport ─> framing ─> decoder ─> router ─> shard 0..3 ─> sequencer ─> log ─> SSE clients
        WebSocket,   cut bytes  JSON to    by        evaluate      one order,   in RAM  each at its
        HTTP stream  into       ticks      symbol    the rules     seq 1, 2..           own position
                     messages                        of a symbol
                                                         ^
                               POST /rules ─> SQLite ────┘
```

- A shard owns its symbols and works for one goroutine at a time. That is its own one, or for
  a small read the one that has read it: a wake-up would take longer than the work.
- The rules on one value of one symbol are sorted by level. A tick looks only at the
  levels it crosses, not at all the rules.
- Nothing on the path of a tick allocates memory or uses a disk or a database.
- Every queue blocks when it is full. A slow consumer slows the feed down; it does not
  make the engine drop ticks or alerts.

A tick needs a symbol, a price and a timestamp: seconds, ms, µs or ns since 1970, or text such
as `2026-12-12T18:00:00Z`.

A rule compares a **series** with a **level**. Series: last price, change in % over a
window, simple and exponential average, volume in a window. Modes: `crosses`,
`crosses_up`, `crosses_down`, `is_above`, `is_below`. It fires `once`, `every` time or with
a `cooldown`. The symbol `*` means all symbols. A rule can also use the difference or the
ratio of two series (`pair`) and extra conditions (`all`).

## What is guaranteed

[docs/semantics.md](docs/semantics.md) defines every case; the rule numbers are from there.

- **Exactly once across reconnects** for a client that sends `Last-Event-ID`, as
  `EventSource` does by itself (22). Without it, the stream goes on from the furthest
  position any connection of the owner has reached, and a broken connection can lose or
  repeat its tail (24).
- **No silent loss.** A client whose position is no longer in the log gets an explicit
  `resync` event (25). `/stats` counts every skipped message and tick.
- **Order.** The alerts of one symbol come in the order of its ticks. There is no defined
  order between symbols, or between different rules on one tick (20).
- **Rules change at an exact tick.** The reply to `POST /rules` names the last tick before
  the rule; the next one can fire it (9, 11). The number `n` of a tick comes from the feed: if
  the feed sends none, `n` is 0 in all replies and alerts, and rules still start between two ticks.
- **A stuck client cannot stop the engine for long.** A client that does not take a write
  (up to 256 KiB) within 5 s is disconnected (25).

The limits:

- A series may cover at most 100,000 ticks (`MAX_SERIES_N`) or 7 days (`MAX_WINDOW`). Rules on
  `*` get at most 20 million pairs of a rule and a symbol (`MAX_WILDCARD_SLOTS`); further ones
  are not evaluated, but counted as `wildcard_refused` (12).
- A tick more than 24 h (`MAX_TIME_JUMP`, 0 = off) ahead of both the latest time of its symbol
  and the clock is skipped and counted in `time_outliers` (3).
- Alerts, averages and the state of `once` and `cooldown` are lost in a restart. Only the
  rules remain, and they start afresh.
- After a restart, an old `Last-Event-ID` is recognised only if it is above the new head (22).
- Ticks that the feed sends while it is disconnected are lost (2).
- A connected client that reads slowly, but does read, slows down everyone once the log
  (4 GiB by default) is full.
- Shutdown waits a few seconds for slow clients. Alerts it must give up are counted and logged.

An independent **oracle** checks this: it replays the same ticks with its own rule
evaluation and compares every alert. It shares only the code of the series with the engine.
This run changes rules and cuts connections in the middle of a flood:

```sh
go run ./cmd/bench -rate 20000 -ticks 100000 -rules 2000 -reconnects 5
```

The last line must be `CLEAN`.

## API by example

```sh
# Create a rule. The reply has its id, the present value and the tick number n,
# which is 0 if the feed does not number its ticks.
curl -X POST 127.0.0.1:8080/rules -H 'Idempotency-Key: my-1' -d '{
  "owner": "u1", "symbol": "S0000", "series": {"kind": "last"},
  "mode": "crosses", "level": 125, "rearm": "every"}'

# 1% above the lowest price of the last minute, on any symbol, at most every 10 s.
curl -X POST 127.0.0.1:8080/rules -d '{
  "owner": "u1", "symbol": "*",
  "series": {"kind": "pct_change", "window_ms": 60000, "base": "min"},
  "mode": "is_above", "level": 1, "rearm": "cooldown", "cooldown_ms": 10000}'

# The reply to a rule on * has the number of its symbols. With /rules?symbol_n=1 it also has the
# tick number of each one, which can be megabytes.

curl '127.0.0.1:8080/rules?owner=u1'                  # list
curl -X DELETE '127.0.0.1:8080/rules/RULE_ID?owner=u1'

curl -N '127.0.0.1:8080/alerts/stream?owner=u1'       # alerts of one owner
curl -N -H 'Last-Event-ID: 41' '127.0.0.1:8080/alerts/stream?owner=u1'   # resume after 41
curl 127.0.0.1:8080/stats                             # counters and latency
```

`POST /rules` also takes an array of up to 100,000 rules; either all are created or none.
A 200 means that the rules are stored and live. [docs/rule-api.md](docs/rule-api.md) says
what to do after any other answer. An alert, with the line wrapped here:

```
id: 5
data: {"rule_id":"01M9…","owner":"u1","symbol":"S0000","series":{"kind":"last"},"mode":"crosses","level":125,
       "price":125.05,"tick_ts":1592249586000000000,"recv_ns":…,"n":4061,"dir":"up","fire_no":1,"emit_ns":…}
```

`fire_no` counts the alerts of one rule on one symbol without gaps, so a client can check
for itself that nothing is missing.

## More

- [docs/bench.md](docs/bench.md): throughput and latency, and how they were measured.
- [docs/hackathon-day.md](docs/hackathon-day.md): connect another feed, extend, debug, demo.
- [docs/decisions](docs/decisions): why the JSON decoder is our own.
- All settings are environment variables: [internal/app/settings.go](internal/app/settings.go).
