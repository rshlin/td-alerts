# Hackathon day guide

For the owner and the coding agent, under time pressure. Every path is relative to the
repository. What the engine must do is in [semantics.md](semantics.md), what HTTP clients
can rely on in [rule-api.md](rule-api.md).

| I need to | Go to |
|---|---|
| look at the feed before touching code | [1. The first 30 minutes](#1-the-first-30-minutes) |
| connect the feed | [2. What they give us](#2-what-they-give-us) |
| add a series, a mode, a field, a webhook | [3. Where to add](#3-where-to-add) |
| find out what is wrong | [4. Symptom, cause, action](#4-symptom-cause-action) |
| handle repeated or late ticks | [5. Duplicates and disorder](#5-duplicates-and-disorder) |
| show it | [6. The demo](#6-the-demo) |
| freeze | [7. The last hour](#7-the-last-hour) |
| copy code for TCP, UDP, a file, POST, a JSON envelope, CSV | [8. Snippets](#8-snippets) |

**Eight traps**

1. Use `127.0.0.1:8080`, never `localhost:8080`: Caddy listens there over IPv6 and answers
   404. For other machines use a free port: `HTTP_ADDR=0.0.0.0:8095`. `:8080` does not start.
   Not 8090: OrbStack has it on 127.0.0.1, so the engine starts, but local requests get
   OrbStack's 404. Before you take a port, `lsof -nP -iTCP:8095 -sTCP:LISTEN` must be empty.
2. Rules stay in `var/rules.db`. A test with 100,000 rules comes back at the next start.
   Use one file per purpose: `RULES_DB=var/demo.db`. A new file name is a clean start.
3. Latency in `/stats` counts from receipt to flush, **since the start**. Alerts that were
   already there when the client connected are left out, so a late or resuming client does
   not spoil it. A client that stays connected and reads slowly counts in full: that is a
   real delay. To clear the numbers, restart the engine.
4. After one `cmd/flood` run, restart the engine before the next run. The second run sends
   the same old timestamps, so windows and cooldowns stand still.
5. Time is the time **in the ticks**, not the clock. Nothing happens without a tick.
6. The tick number `n` comes from the feed, and only our flood sends it. Without it, `n` is 0
   in every reply and every alert. Rules still start between two ticks, but the oracle cannot
   check them: rely on `journal.fire_no_errors` = 0 and on rules you can check by eye.
7. 12.12.2026 is a Saturday. Stock and forex markets are closed, so a live feed may send
   only crypto. Test with `BTC/USD` before you look for a bug.
8. `go run` builds each time. Use `go build -o bin/ ./cmd/...` and `bin/td-alerts`.

## 1. The first 30 minutes

**Read in the task text, and write down:** who connects to whom; the message format; which
alert types they name; what "exactly once" means to them; whether a rule fires on being
above or on crossing; what happens at exactly the level; what they measure, and from where
to where; how many symbols, rules, clients; how they want alerts delivered.
Compare the crossing rules with rules 5 to 8 in [semantics.md](semantics.md): at the level
counts as above, and the first value never is a crossing.

**Record before you connect the engine.** Make the variables once, in the terminal that
you will also use for the engine:

```sh
mkdir -p var
export FEED_URL='wss://HOST/PATH' FEED_SUBSCRIBE='' FEED_HEARTBEAT=''
```

A WebSocket feed (Node is installed, `curl` cannot do it). Stop it with Ctrl-C:

```sh
node -e '
const ws = new WebSocket(process.env.FEED_URL);
ws.onopen = () => { if (process.env.FEED_SUBSCRIBE) ws.send(process.env.FEED_SUBSCRIBE); };
ws.onmessage = (e) => console.log(e.data);
ws.onclose = (e) => { console.error("closed", e.code, e.reason); process.exit(); };' > var/feed.ndjson
```

An HTTP stream: `curl -sN "$FEED_URL" > var/feed.ndjson`. For SSE, cut the prefix off
afterwards: `sed -n 's/^data: //p' var/feed.sse > var/feed.ndjson`. TCP:
`nc HOST PORT > var/feed.ndjson`. UDP: `nc -ul PORT > var/feed.ndjson`.

**Look at it:**

```sh
head -3 var/feed.ndjson
# number of messages, values of event, all keys, number of symbols
jq -Rcn '[inputs | fromjson? | if type=="array" then .[] else . end] | {messages: length,
  events: (group_by(.event) | map({(.[0].event|tostring): length}) | add),
  keys: (map(keys[]) | unique), symbols: (map(.symbol) | unique | length)}' var/feed.ndjson
# per symbol, against the tick before: late, repeated, day_volume that fell
jq -Rn '[inputs | fromjson? | if type=="array" then .[] else . end | select(.price)] | group_by(.symbol)
  | map([range(1;length) as $i | [.[$i-1], .[$i]]]) | add // []
  | {compared: length, late: (map(select(.[1].timestamp < .[0].timestamp)) | length),
     repeated: (map(select((.[0]|del(.n)) == (.[1]|del(.n)))) | length),
     volume_fell: (map(select(.[1].day_volume < .[0].day_volume)) | length)}' var/feed.ndjson
```

Both skip lines that are not JSON, such as a last one that Ctrl-C has cut. `compared: 0` means
that the names are others: change `.price`, `.symbol`, `.timestamp` and `.day_volume` in the
second command, `.event` and `.symbol` in the first. If the ticks are inside an envelope,
write `fromjson? | .data? // empty |` for `fromjson? |`, with the name of its key.

**Then answer these:**

| Question | If so | Setting or file |
|---|---|---|
| Timestamp in seconds, ms, µs or ns? | All work: above 1e11 it is ms, above 1e14 µs, above 1e17 ns | If it is finer than seconds set `TS_RESOLUTION=1ms`, or windows and cooldowns below 1 s are refused |
| Timestamp as text? | `2026-12-12T18:00:00.5+04:00` works, also with a blank for the `T`. Without a zone it is UTC. Any other text is malformed | `ParseTime` in `decoder/time.go`, which both decoders use |
| No timestamp? | Malformed: it is required | `interpret` in `decoder/scan/scan.go` and `appendTick` in `decoder/stdjson/stdjson.go`; then use the time of receipt, in both |
| A made-up feed whose time is more than 24 h ahead of the clock? | It works while the ticks of each symbol are at most 24 h apart. After a larger gap they are skipped, and `time_outliers` grows | `MAX_TIME_JUMP=0` |
| Blanks after `:` and `,`? | Nothing to do | |
| Numbers as strings, `null`? | Strings work. `null` means absent, so `null` as `price` is malformed | |
| Several ticks in one array? | Works, if the array is one message. **One bad element drops the whole array** | Watch `malformed` in `/stats` |
| JSON over several lines, or objects without a line end? | Works in WebSocket, not in an HTTP stream | New framing, see section 2 |
| Ticks inside an envelope, `{"type":"trade","data":[{"s":…}]}`? | Malformed, with `keys=["type" "data"]` in the log | Snippet [JSON envelope](#json-envelope) |
| Other key names? | Malformed: `symbol`, `price`, `timestamp` are required | Section 3, "A decoder" |
| `event` has another value than `price`? | No tick; `other_messages` grows | `interpret` in `scan.go`, `appendTick` in `stdjson.go` |
| Symbol format? | Any text. Upper and lower case are the same. Rules must use the same spelling | |
| One ticker on two exchanges? | They mix into one symbol, and prices jump | `SYMBOL_KEY=symbol_exchange`; a rule then names `RY:TSX` |
| Is the volume cumulative (`day_volume`)? | `volume_sum` expects that | A size per trade needs its own series, section 3 |
| Repeats, late ticks? | All are evaluated, in order of arrival | Section 5 |
| Several connections allowed? | Usually **do not**. All send the same subscribe message, so each tick counts twice | Keep `FEED_CONNECTIONS=1`, unless the server itself splits the symbols |
| Must we split the symbols over connections? | New code | `feed()` in `internal/app/feed.go`: one transport per connection, each with its own `Subscribe` |

(`decoder/` is `internal/adapters/decoder/`.)

**Why is a message refused?** The engine logs one malformed message in 10 s and counts all:

```
level=WARN msg="malformed message skipped" err="scan: price is missing, or a number is malformed or out of range"
  bytes=37 keys="[\"symbol\" \"last\" \"timestamp\"]" suppressed=0 total=1
```

(One line, wrapped here.) `keys` are the first 16 names at the top of the message, so you
see at once that the price is called `last`. For an array they are those of its **first**
element, which need not be the bad one. `suppressed` is the number of malformed messages
since the line before. Values are never shown, as they may hold a key. To see them, save the
program [`var/why/main.go`](#why-is-a-message-refused) from section 8, then
`go run ./var/why < var/feed.ndjson` names the bad field per message.

## 2. What they give us

The engine takes a feed as `transport -> framing -> decoder`. Build first:
`go build -o bin/ ./cmd/...`.

| They give us | Transport, framing, decoder | Command |
|---|---|---|
| WebSocket server | `ws`, `websocket`, JSON | `FEED=ws FEED_URL=ws://HOST/PATH bin/td-alerts` |
| WebSocket with a subscribe message | the same | add `FEED_SUBSCRIBE='{"…"}'` |
| a key in a header | `ws` or `http` | add `FEED_HEADER='Authorization: Bearer KEY'` (one header only) |
| HTTP stream, a message per line | `http`, `ndjson`, JSON | `FEED=http FEED_URL=http://HOST/PATH bin/td-alerts` |
| HTTP stream, server-sent events | `http`, `sse`, JSON | `FEED=http FRAMING=sse FEED_URL=http://HOST/PATH bin/td-alerts` |
| a plain HTTP page to poll | `http`, `ndjson`, JSON | as the HTTP stream: the engine asks again 0.1 to 0.2 s after each answer that had a tick. Emergency only: it logs a warning each time |
| our own flood | `ws` | `bin/flood -symbols 100 -rate 20000` and `FEED=ws FEED_URL=ws://127.0.0.1:9100/ws bin/td-alerts` |

**Twelve Data, as documented:**

```sh
read -rs TD_KEY      # type the key, it is not shown and not in the history
FEED=ws \
FEED_URL="wss://ws.twelvedata.com/v1/quotes/price?apikey=$TD_KEY" \
FEED_SUBSCRIBE='{"action":"subscribe","params":{"symbols":"AAPL,EUR/USD"}}' \
FEED_HEARTBEAT='{"action":"heartbeat"}' \
FEED_HEARTBEAT_EVERY=10s \
RULES_DB=var/live.db \
bin/td-alerts
```

Good: the log says `feed message event=subscribe-status status=ok success=2 fails=0`.
Bad: `the feed reports a problem`, with the symbols that failed. If the key is refused, the
log says `handshake: unexpected status 200`. To see the reason:

```sh
curl -s --http1.1 -H 'Connection: Upgrade' -H 'Upgrade: websocket' -H 'Sec-WebSocket-Version: 13' \
  -H 'Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==' "https://ws.twelvedata.com/v1/quotes/price?apikey=$TD_KEY"
```

(Tried with the public key `demo`, which is refused this way. Not tried with a valid key.)

Other settings that matter on the day; all are in `internal/app/settings.go`:

| Setting | Default | Change it when |
|---|---|---|
| `HTTP_ADDR` | `127.0.0.1:8080` | others must reach the API |
| `SHARDS` | 4 | [bench.md](bench.md) says so |
| `SHARD_BY` | `first_seen` | `hash` brings back the old placement of symbols, in case of doubt |
| `INLINE_LIMIT` | 64 | 0 sends all work to the shards' goroutines, in case of doubt. With `FEED_CONNECTIONS` above 1, compare with 0: the tail may be shorter |
| `DECODER` | `scan` | `stdjson` is about 40 times slower, but easy to change |
| `LOG_BYTES` | 4 GiB | you want to show eviction: 67108864 |
| `WRITE_DEADLINE` | 5s | a stuck client must go sooner |
| `HISTORY_TICKS` | 4096 | a rule added late needs a longer past |
| `MAX_SERIES_N` | 100000 | a rule with a larger `n` is refused. A series keeps that many ticks in memory per symbol |
| `MAX_WINDOW` | 168h | a rule with a longer `window_ms` is refused. The same memory |
| `MAX_WILDCARD_SLOTS` | 20,000,000 | `wildcard_refused` is above 0. It limits `*` rules × symbols, about 200 bytes each |
| `MAX_TIME_JUMP` | 24h | `time_outliers` grows although the feed is right. 0 turns the check off |
| `LOG_LEVEL` | `info` | |

### Cases that need new code

The interfaces are in `internal/ports/ports.go`. "Wire" means: `LoadSettings` in
`internal/app/settings.go` (the list of allowed values, the `switch` for the framing) and
`feed()` in `internal/app/feed.go`.

| They give us | Copy from | Implement | Remember |
|---|---|---|---|
| plain TCP | [snippet](#tcp) | `ports.Transport`; wire | `FRAMING` ndjson |
| UDP | [snippet](#udp) | `ports.Transport`; wire | UDP has no backpressure: what we do not read in time is lost without a trace in `/stats`. Look at `netstat -s -p udp` |
| a file | [snippet](#a-file) | `ports.Transport`; wire | The engine reconnects at the end of a file, so `Open` must give it only once |
| they POST ticks to us | [snippet](#http-post-ingest) | a handler in `cmd/internal/service/service.go` that writes into one pipe | One pipe keeps the order. Do not call `Engine.Ingest` per request: that costs megabytes each time |
| they connect to us by WebSocket | `serveWS` in `cmd/flood/server.go` for the handshake | a handler in `service.go`: hijack, then `Engine.Ingest(ctx, rw, framing)` | Read from the buffered reader that `Hijack` returns. `framing.WebSocket()` masks its replies, which only a client may do: add a variant that passes `false` to `AppendFrame` in `wsFramer.send`, or clients fail on a ping |
| length prefix, or JSON without line ends | `internal/adapters/framing/ndjson.go` | `ports.Framing`, `ports.Framer`; wire | Keep state between calls; `advance == 0` means "more bytes". Add it to `TestFramersAgreeAtAnySplit` |
| JSON with the ticks inside an envelope | [snippet](#json-envelope) | `ports.Decoder`; wire as for CSV | Change the names in one place. It also takes other key names |
| CSV or another layout | [snippet](#csv) | `ports.Decoder`; wire in `newDecoder` in `service.go` and in the values of `DECODER` | Never keep `msg`, and never quote it in an error: errors are logged. `TS` is in **nanoseconds**. Set `FlagVolume`, `FlagBid`, `FlagAsk` for the fields that came |

## 3. Where to add

After each change: `make lint test test-alloc`, then one bench run:
`bin/bench -rate 20000 -ticks 100000 -rules 2000 -reconnects 5` must end with `CLEAN`.

**First idea for any new rule type: make it a series.** The engine visits a rule only when
its value crosses its level. So "above 100 for 5 ticks in a row" is not a mode. It is the
series "lowest of the last 5 ticks" with `crosses_up` at 100. A series is also the
cheapest change, because the oracle uses the same code.

### A series

1. `internal/domain/series.go`: the new `Kind…` constant, **after the other kinds and before
   `kindCount`** (the number is in the database). A new parameter is a field of `SeriesSpec`;
   it must be comparable and 0 for the other kinds.
2. `internal/domain/names.go`: its name in `KindNames`, for the API and the alerts.
3. `internal/domain/window.go`: a type with `Update(t *Tick) (v float64, ok bool)`, and
   `RegisterSeries` in `init`. Copy `sma` (counts ticks) or `volumeSum` (time window).
   Return `finite(v)`. Do not allocate per tick.
4. `internal/domain/rule.go`: `SeriesSpec.validate`.
5. `internal/adapters/httpapi/rules.go`: `usesN` or `usesWindow` in `seriesJSON.decode`.
   A new parameter: also `seriesJSON` and `encodeSeries`.
6. `internal/adapters/render/json.go`: `appendSeries`, so that alerts show its parameters.
7. Only for a new parameter: a column in `internal/adapters/rulestore/sqlite.go` (see "A rule field").
8. `internal/adapters/web/index.html`: an `option` in `kind`, and `data-for` of its fields.
9. `cmd/bench/rules.go`: the name in `encodeSeries`, and a case in `named` so that rules use it.
10. `docs/semantics.md`, rule 4.

If you forget step 2 or the `RegisterSeries` of step 3, `TestEveryConstantIsNamedAndImplemented`
fails and `POST /rules` answers 400. Nothing tells you of a forgotten step 6. Without the name
of step 9 the bench panics, not the engine.

Proof: the oracle shares the series, so it **cannot** find a wrong formula. Add a slow,
obvious version to `recompute` and the spec to the list in `TestWindowsMatchRecompute`
(`internal/domain/window_test.go`), and a row in `TestWindowDoesNotAllocate`.

```sh
go test ./internal/domain -run 'TestWindowsMatchRecompute|TestWindowDoesNotAllocate'
```

A volume per trade: let the decoder put the size into `DayVolume` with `FlagVolume`, and
add a series like `volumeSum` that adds `t.DayVolume` itself as `delta`.

### A mode

1. `internal/domain/rule.go`: the constant, after `IsBelow` and before `modeCount`.
2. `internal/domain/names.go`: its name in `ModeNames`.
3. `internal/domain/shard.go`: a case in `Mode.fires`. `up` is the side entered, `baseline`
   means first value. If you forget this step or step 2, the same test as above fails and
   `POST /rules` answers 400.
4. `internal/oracle/oracle.go`: `baseline` and `cross`. Write it from the text of the rule,
   not from `fires`.
5. `cmd/bench/rules.go`: `IntN(5)` in `rule`, and the names in `encodeRules`.
6. `internal/adapters/web/index.html`: an `option` in `mode`.
7. `docs/semantics.md`, rules 7 and 8.

Proof: raise `IntN(5)` in `TestShardMatchesNaive` (`internal/domain/shard_test.go`) and in
`randomCase` (`internal/oracle/oracle_test.go`), and teach the naive evaluation of each file
the mode. Then the bench.

### A rearm policy

Like a mode, but: the constant after `Cooldown` and before `rearmCount` in `rule.go`; its name
in `RearmNames` in `names.go`; `offer` in `shard.go` (the check at the top, the `switch` at the
end; a forgotten case there behaves like `every`) and state in `slot`, which `place` resets;
`fire` in `oracle.go`; `IntN(3)` and the names in
`cmd/bench/rules.go`; `rearm` in `index.html`; rules 13 to 16 in the semantics. The payload does not
name the policy. Proof: the same two tests with `IntN(3)`.

### A rule field

1. `internal/domain/rule.go`: the field in `Rule`, its check in `Validate`.
2. `internal/adapters/httpapi/rules.go`: `ruleJSON`, `decode`, `encodeRule`. Unknown fields are refused,
   so a client gets 400 until this is done.
3. `internal/adapters/rulestore/sqlite.go`: `columns`, `Put` (one more `?`), `List`, and
   `ALTER TABLE rules ADD COLUMN …` in `upgrade`. The upgrade runs only on a **new** file:
   start with a new `RULES_DB`, or the old file fails with "no such column".
4. Where it acts: `internal/domain/shard.go`, and the same meaning in `internal/oracle/oracle.go`.
5. To show it in alerts: `RulePrefix` in `internal/adapters/render/json.go`.
6. `cmd/bench/rules.go`: `rule` and `encodeRules`.

Proof: `TestStoreRoundTrip` (`rulestore`), `TestRuleLifecycle` (`httpapi`),
`TestShardMatchesNaive`, the bench.

### A transport

A package under `internal/adapters/transport/` with `Open`, then "wire" (section 2). `Close` must
end a blocked `Read`. Errors must not contain the URL: it holds the key.
Proof: add a path to `cmd/flood/server.go` and a row to `TestFeedMatchesOracle`
(`cmd/flood/flood_test.go`). It checks the new way in against the oracle.

### A decoder

- **Only other key names:** in `internal/adapters/decoder/scan/scan.go`, add the name in `keyIndex`, for
  example `case "price", "p":`. That is all for `scan`. It then leaves its fast path, which
  knows only the documented keys. In `stdjson.go` change the names in `appendTick` too, or
  the fuzz test fails.
- **Ticks inside an envelope:** a new package, see [JSON envelope](#json-envelope).
- **Another layout:** a new package, see [CSV](#csv).

Proof: a recorded message as a row in `TestDecodedValues`
(`internal/adapters/decoder/scan/scan_test.go`), then
`go test ./internal/adapters/decoder/scan -fuzz FuzzScanMatchesStdjson -fuzztime 30s`.

### A notifier (webhook)

There is no notifier interface. A notifier is one more reader of the log.

**Fast way, no change in the engine:** a small program that reads the SSE stream.

```sh
curl -sN 'http://127.0.0.1:8080/alerts/stream?owner=demo' |
  awk '/^id: /{id=$2} /^data: /{print id "\t" substr($0,7); fflush()}' |
  while IFS=$'\t' read -r id body; do
    curl -s -o /dev/null -H "Idempotency-Key: $id" -d "$body" http://127.0.0.1:19300/
  done
```

It shows the idea, one request at a time and without retries. For more, write it in Go
around `flood.Collect` (`internal/flood/client.go`), which parses the stream and gives the
id to resume from.

**Inside the engine:**

1. `internal/adapters/webhook/webhook.go`: copy the loop of `stream.run` and `deliver` in
   `internal/adapters/httpapi/sse.go`. Open `journal.Open("", 0, false)`, then repeat: `Next`, send,
   `Commit`. `Next` gives ready SSE text (`id: …\ndata: …\n\n`), and as much as the buffer
   holds: give it 16 KiB, not 256. If a request fails, send the same bytes again **before**
   `Commit`: `Next` has already moved on. Handle `resync`.
2. `internal/app/settings.go`: `WEBHOOK_URL`.
3. `cmd/internal/service/service.go`: open the cursor in `New`, start the loop in `Run`, and let `Run`
   wait for it before it closes the journal.

Delivery is then **at least once**: send `id` along, so that the receiver can drop repeats.
A receiver that is slower than the alerts slows the whole engine once the log is full, and
one that takes longer than `WRITE_DEADLINE` for a batch can get a `resync`.
Proof: copy `TestReconnectIsExactlyOnce` (`internal/adapters/httpapi/sse_test.go`) with an
`httptest` server that fails some requests.

## 4. Symptom, cause, action

```sh
curl -s 127.0.0.1:8080/stats | jq .
while sleep 1; do curl -s 127.0.0.1:8080/stats | jq -c '{ticks,malformed,other_messages,firings,queue_depth,clients}'; done
```

Counters are totals since the start: look at the change, not at the value.

| Symptom | Look at | Cause | Action |
|---|---|---|---|
| No ticks | `feed_connected` 0, `feed_failures` grows | Cannot connect, or the server closes | The log line `feed disconnected err=…`. Status 200, 401, 403: the key |
| No ticks | `feed_connected` 1, `feed_silent_ns` grows | Not subscribed, market closed, or our flood waits | `FEED_SUBSCRIBE`. Try `BTC/USD` (trap 7). Flood: its `-connections` must equal `FEED_CONNECTIONS`; a finished one needs `curl -X POST 127.0.0.1:9100/run` (trap 4) |
| No ticks | `other_messages` grows | `event` is not `price` | Section 1, last `event` row |
| No ticks | `malformed` grows | Layout, key names, form of the timestamp | The log line `malformed message skipped err=… keys=…`, section 1. Then `go run ./var/why < var/feed.ndjson` |
| `ticks` grows, but the alerts stop | `time_outliers` grows; log: `ticks skipped: their time is more than MAX_TIME_JUMP in the future` | The feed has a time of its own, far ahead of the clock, and jumped by more than 24 h | `MAX_TIME_JUMP=0`. If it is only a tick now and then, the tick is wrong: leave it |
| Connects and drops every few seconds | `feed_failures` | Missing heartbeat, or a second connection with the same key | `FEED_HEARTBEAT`. Stop the recorder |
| Subscription refused | log: `the feed reports a problem` | Symbol not in the plan, or wrong spelling | The log names the symbols. Change `FEED_SUBSCRIBE`, restart |
| `malformed` grows a little | `malformed` | One odd message type, or one bad element in an array | The log line as above; for an array, record and run `why`. Other messages are not affected |
| An alert is missing | `GET /rules?owner=X` | No such rule, or other spelling of symbol or owner. Owners are case-sensitive | Names of all symbols: `symbol_n` in the reply to `POST /rules?symbol_n=1` with a `*` rule. Without `?symbol_n=1` the reply has only their number, `symbols` |
| An alert is missing | reply of `POST /rules` | `baseline` `null`: the series has no value yet; with `last` that means no tick of the symbol. `n` 0 says nothing if the feed sends no `n` (trap 6). Otherwise the value was already past the level, and `crosses_up` needs to come from below | Use `is_above`, or wait |
| An alert is missing | `firings` grows, the client gets nothing | Stream without `owner` starts at the present; or another `owner` | `?owner=X` |
| An alert is missing | `tick_ts` does not move | Cooldown and windows use feed time | Trap 5 |
| An alert is missing | `wildcard_overflow` > 0 | More symbols on a shard than `MAX_SYMBOLS` | Raise it |
| An alert is missing | `wildcard_refused` > 0; log: `wildcard rules do not evaluate all symbols` | `*` rules × symbols is above `MAX_WILDCARD_SLOTS`. Rules on one symbol are not affected | Raise it and restart, or delete `*` rules and create the refused one again |
| Alerts come twice | `rule_id` differs | Two equal rules: POST repeated, or old rules in the file | `Idempotency-Key`; new `RULES_DB` |
| Alerts come twice | `fire_no` differs | The price really crossed twice | `cooldown`. Or the feed is mixed: `FEED_CONNECTIONS` > 1, or two exchanges |
| Alerts come twice | the same `id` twice | The client reconnected without `Last-Event-ID` | Send it |
| Rules fire all the time | `duplicates`, `stale` | Two interleaved feeds | Section 5 |
| Latency rises | `queue_depth` near 16 on one shard | One symbol has most ticks or alerts | Fewer rules on it; a profile, below. More shards do not help one symbol |
| Latency rises | `ingest_blocked_ns` grows | Engine or a client is behind | Next row tells which |
| Latency rises | `journal.blocked_ns` grows | **A slow client** holds a full log | Stop that client, raise `LOG_BYTES` |
| Latency looks awful but all is calm | `tick_to_flush_ns` | It counts since the start, so it still has an earlier storm or a slow client | Trap 3: restart |
| `feed_delay_ns` is high | `feed_delay_ns` | Tick time to receipt: up to 1 s is rounding, the rest is the feed or our backpressure. With our flood it means nothing: its ticks are from 2020 | |
| Log full | `journal.log_bytes` near `LOG_BYTES`, `evicted` grows | **Normal.** Old alerts make room | Only `blocked_ns` matters |
| Resyncs | `journal.resyncs` | A client was away for longer than the log reaches back, or the engine was restarted | Raise `LOG_BYTES` |
| A stuck client | `clients` falls by one, 5 s after its buffers are full | It did not read; it was cut off | Nothing. Its next connection resumes or gets `resync` |
| POST gives 400 | the reply names `MAX_SERIES_N` or `MAX_WINDOW` | `n` or `window_ms` is above the limit | Raise it and restart; mind the memory |
| POST gives 503 | `queue_depth`, `journal.blocked_ns` | Shards are blocked | [rule-api.md](rule-api.md): repeat, with an `Idempotency-Key` |
| `journal.fire_no_errors` > 0 | | A bug in the engine | Last good commit, then the bench |

Where is the time going? `go tool pprof -http=: 'http://127.0.0.1:8080/debug/pprof/profile?seconds=15'`

## 5. Duplicates and disorder

Without settings every tick counts, in the order of arrival. `/stats` counts `duplicates`
and `stale` anyway, so run first and look.

| Setting | Drops | Use it when | Does not solve |
|---|---|---|---|
| `DROP_DUPLICATES=true` | a tick equal to the **previous** tick of the symbol: time, price, bid, ask, volume | the feed sends messages twice in a row; averages and `volume_sum` matter | repeats that come later, with another tick in between; two connections with the same symbols |
| `DROP_STALE=true` | a tick older than the newest time of the symbol | late ticks cause false crossings | late ticks within the same second (feeds with whole seconds); a tick with a wrong time in the future, after which all good ticks are dropped. `MAX_TIME_JUMP` catches it only if it is more than 24 h ahead |

Two things to know before you switch them on:

- A repeat cannot cross a level on `last`, so it fires nothing there. It does change
  `sma` and `ema`.
- With whole seconds, two real trades at the same price, time and volume look like a repeat.
  This concerns quotes without `day_volume` most.

If the task counts repeats as separate ticks, leave both off. The oracle knows both:

```sh
bin/bench -rate 20000 -ticks 100000 -late 0.01 -duplicates 0.02 -drop-stale -drop-duplicates
```

To reorder ticks (wait a little, then sort) there is nothing. It would cost that wait in
latency. The place would be the router, `internal/app/router.go`.

## 6. The demo

### Preflight, 19:15 to 19:40

- [ ] `ps -Ao pid,pcpu,command -r | head` – stop what eats the CPU. On the morning of the 12th a
      `nomad` process of `~/projects/booking` took a whole core all the time. The owner
      decides whether to stop it.
- [ ] Close browsers but one window, Docker, other coding agents, video calls.
- [ ] Power cable in: `pmset -g batt`. Low power mode off: `pmset -g | grep lowpowermode`.
- [ ] No sleep: `caffeinate -dims` in a spare terminal. Notifications off.
- [ ] Terminal font large. Browser at `http://127.0.0.1:8080/`.
- [ ] Nothing left from tests: `lsof -nP -iTCP:8080 -iTCP:9100 -sTCP:LISTEN` may show only Caddy.
- [ ] `go build -o bin/ ./cmd/...`, and one full rehearsal with a clock.

Choose the rate from [bench.md](bench.md), well below the maximum. The commands were tried with
20,000 ticks/s. Four terminals, all in the repository. Type nothing by hand.

### Script, 6 minutes

**0:00 The flood.** Terminal A, then B, then C. "A simulator sends a market. The engine
reads it over a real WebSocket." Show the page: ticks per second, queue depth 0.

```sh
# A
bin/flood -symbols 100 -rate 20000 -ts-step 50us -ticks 1000000000
# B
LOG_BYTES=67108864 RULES_DB=var/demo-$(date +%H%M%S).db FEED=ws FEED_URL=ws://127.0.0.1:9100/ws bin/td-alerts
# C: a normal client
curl -sN 'http://127.0.0.1:8080/alerts/stream?owner=demo' > var/all.sse
```

`-ts-step` is one second divided by the rate, so that feed time runs like real time. The
small log makes the last part quick.

**0:45 Rules in the middle of the flood.** Terminal D. "The reply names the exact tick
after which the rule is live, `n`, and the price there, `baseline`. Nothing stopped."

```sh
scripts/rules.sh add demo S0000 crosses 125
```

Then two rules on all symbols; their reply has only the number of symbols. Alerts and latency
appear on the page. Make one more rule in the form on the page, for example `S0001` crosses 125.

```sh
scripts/rules.sh demo
```

Speak about the latency now or after the next step, which does not change it (trap 3). The
storm does if it fills the log: then everything waits, which is a real delay.

**1:45 A client drops and resumes.** "It was away for five seconds. It sends the last id it
has seen. Every alert is there once: `fire_no` has no gap and no repeat."

```sh
alerts() { awk 'FNR==1{d=""} /^id: /{id=$2; d=""} /^data: /{d=substr($0,7)} /^$/ && d {print id "\t" d; d=""}' "$@"; }
url='http://127.0.0.1:8080/alerts/stream?owner=demo'
curl -sN -m 4 "$url" > var/a.sse
last=$(alerts var/a.sse | tail -1 | cut -f1); echo "last id $last"
sleep 5
curl -sN -m 4 -H "Last-Event-ID: $last" "$url" > var/b.sse
alerts var/a.sse var/b.sse | cut -f2 | jq -s 'group_by([.rule_id, .symbol]) | map(map(.fire_no))
  | {alerts: (map(length) | add),
     gaps_or_repeats: (map([range(1; length) as $i | select(.[$i] != .[$i-1] + 1)] | length) | add)}'
```

**3:00 A storm and a stuck client.** "100,000 rules on one symbol: every one of its ticks
fires about a hundred alerts. This client has stopped reading."

```sh
curl -sN 'http://127.0.0.1:8080/alerts/stream?owner=storm' > /dev/null &   # a healthy one
jq -nc '[range(100000) | {owner:"storm", symbol:"S0000", series:{kind:"last"}, mode:"crosses",
  level:(100 + (.%1000)*0.05), rearm:"every"}]' | scripts/rules.sh post | tail -c 100
(curl -sN 'http://127.0.0.1:8080/alerts/stream?owner=storm' | sleep 60) &   # the stuck one
for i in $(seq 12); do sleep 2; curl -s 127.0.0.1:8080/stats | jq -c '{ticks,firings,clients,queue_depth,evicted:.journal.evicted}'; done
```

`clients` falls by one after 6 to 12 s: first the socket buffers fill up, then the 5 s run.
The ticks go on; if the log fills up just before that, they pause for a moment. When `evicted` is above 0, let the stuck
client come back with an old id. It is told honestly that it lost alerts:

```sh
curl -sN -m 1 -H 'Last-Event-ID: 1' 'http://127.0.0.1:8080/alerts/stream?owner=storm' | head -3
```

This gives about `rate / 100 symbols * rules / 1000` alerts per second: 20,000 here. With
another rate, change the 100,000 so that this stays the same. Far more fills the small
log in a second, and then the stuck client stops the whole engine until its 5 s are over.

**4:30 The oracle.** Stop A to D first: it needs the CPU. "A second implementation replays
the same ticks and compares every alert, while rules change and connections break."

```sh
bin/bench -rate 20000 -ticks 200000 -rules 2000 -wildcard 10 -pairs 20 -reconnects 10
```

Point at `expected`, `received`, `duplicates 0, missing 0, unexpected 0` and `CLEAN`.

**5:30 End.** Show the table in [bench.md](bench.md). If asked:

| Question | Answer |
|---|---|
| What if it crashes? | Rules are on disk, alerts are not. This was left out on purpose |
| Why no database or broker? | No disk on the path of a tick. `Transport`, `Journal` and `RuleStore` are interfaces, so one can be added |
| What if a client is slow? | First the log takes it up, then the feed slows down, and after 5 s without reading it is cut off |
| The same rules from two machines? | Not built. Symbols are already divided by hash |

If something fails: the oracle run alone is a full demo and needs neither flood nor page.

## 7. The last hour

18:12 to 19:12. No new features after 18:30.

1. **18:15** `make lint test test-alloc`. A missing linter: `make tools`.
2. **18:25** Commit. Make a known good point, and keep its programs:

   ```sh
   go build -o bin/ ./cmd/... && git tag good-1 && mkdir -p var/good && cp bin/td-alerts bin/flood bin/bench var/good/
   ```

3. **18:30 Profile-guided build.** Start the flood and the engine as on the day, with rules and
   one client. Use the real feed type and a high rate.

   ```sh
   curl -s -o cmd/td-alerts/default.pgo 'http://127.0.0.1:8080/debug/pprof/profile?seconds=30'
   go build -o bin/ ./cmd/td-alerts               # uses the file by itself; about 15 s
   go version -m bin/td-alerts | grep pgo        # must show the file
   ```

   Measure before and after with the same flood. Keep the file only if it is faster, and
   then commit it. `cmd/bench` does not use this profile.
4. **18:45** The oracle against the flood in another process, over the real transport
   (`-feed ws`, `ndjson` or `sse`):

   ```sh
   bin/flood -runs 0 -symbols 100 -rate 20000 -ticks 200000      # terminal A
   bin/bench -flood-url http://127.0.0.1:9100 -feed ws -rules 2000 -reconnects 5
   ```

5. **18:55** A start from nothing: `git status` is clean, then the quick start of the README.
   Update `docs/bench.md` and the README if something changed.
6. **19:05** `git tag final`. From now on only the rehearsal.

**Fallback.** To go back without losing anything: `git switch --detach good-1` and build, or
just start `var/good/td-alerts`. Use a new `RULES_DB`: an older program may not read a newer file.

Checklist: no key in the repository (`git grep -i apikey` shows only `apikey=$TD_KEY` and tests);
`var/` and `bin/` are not committed; the README commands work; the demo was rehearsed on the final commit.

## 8. Snippets

Each was compiled and tried with a few messages on 12.12. They are not in the repository.

### Wiring for tcp, udp and file

`internal/app/settings.go`, in `LoadSettings`:

```go
Feed: env.oneOf("FEED", "none", "ws", "http", "tcp", "udp", "file"),
// and in the switch s.Feed:
case "tcp", "udp", "file": // FEED_URL is host:port or a path
	s.Framing = env.oneOf("FRAMING", "ndjson", "sse")
```

`internal/app/feed.go`, in `feed()`, instead of the line `t := httpstream.New(…)`:

```go
var t ports.Transport
switch s.Feed {
case "tcp":
	t = tcp.New(s.FeedURL.Reveal())
case "udp":
	t = udp.New(s.FeedURL.Reveal())
case "file":
	t = file.New(s.FeedURL.Reveal())
default:
	t = httpstream.New(httpstream.Config{URL: s.FeedURL.Reveal(), Header: header})
}
```

Then, for example, `FEED=tcp FEED_URL=127.0.0.1:9200 bin/td-alerts`.

### TCP

`internal/adapters/transport/tcp/tcp.go`:

```go
// Package tcp reads a feed from a plain TCP connection.
package tcp

import (
	"context"
	"io"

	"td-alerts/internal/adapters/transport"
	"td-alerts/internal/ports"
)

type client struct{ addr string }

// New returns a transport for a host:port.
func New(addr string) ports.Transport { return client{addr} }

func (c client) Open(ctx context.Context) (io.ReadWriteCloser, error) {
	ctx, cancel := context.WithTimeout(ctx, transport.OpenTimeout)
	defer cancel()
	conn, _, err := transport.Dial(ctx, c.addr)
	return conn, err
}
```

A login line goes between `Dial` and `return`.

### UDP

`internal/adapters/transport/udp/udp.go`, imports `context`, `io`, `net` and `ports`:

```go
type listener struct{ addr string }

// New returns a transport that listens on addr.
func New(addr string) ports.Transport { return listener{addr} }

func (l listener) Open(ctx context.Context) (io.ReadWriteCloser, error) {
	var lc net.ListenConfig
	pc, err := lc.ListenPacket(ctx, "udp", l.addr)
	if err != nil {
		return nil, err
	}
	conn := pc.(*net.UDPConn)
	_ = conn.SetReadBuffer(6 << 20)
	return datagrams{conn}, nil
}

type datagrams struct{ *net.UDPConn }

// Read returns one datagram and ends it with a line feed for the ndjson framing.
func (d datagrams) Read(p []byte) (int, error) {
	n, err := d.UDPConn.Read(p[:len(p)-1])
	if err != nil {
		return 0, err
	}
	p[n] = '\n'
	return n + 1, nil
}

func (d datagrams) Write(p []byte) (int, error) { return len(p), nil }
```

### A file

`internal/adapters/transport/file/file.go`, imports `context`, `io`, `os`, `sync/atomic` and `ports`:

```go
type once struct {
	path   string
	opened atomic.Bool
}

// New returns a transport for one connection.
func New(path string) ports.Transport { return &once{path: path} }

func (o *once) Open(ctx context.Context) (io.ReadWriteCloser, error) {
	if o.opened.Swap(true) { // the engine reconnects at the end of the file
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return os.Open(o.path)
}
```

The file is read at full speed. Create the rules first: start the engine once without a feed,
post the rules, stop it, and start it with the same `RULES_DB` and the file.

### HTTP POST ingest

`cmd/internal/service/service.go`. In `New`, after `mux.Handle("/", api)`:

```go
pr, pw := io.Pipe()
var posting sync.Mutex
mux.HandleFunc("POST /ticks", func(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<20))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	posting.Lock()
	defer posting.Unlock()
	if _, err := pw.Write(append(body, '\n')); err != nil {
		http.Error(w, "stopping", http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusAccepted)
})
```

Add a field `pushed pipe` to `Service`, set it to `pipe{pr, io.Discard}`, and declare the type:

```go
type pipe struct {
	*io.PipeReader
	io.Writer
}
```

In `Run`, after the `if s.feed` block:

```go
feed.Go(func() { _ = s.Engine.Ingest(ctx, s.pushed, framing.NDJSON()) })
```

The body is one message per line. 202 means that the engine has read it, not that it was valid.

### JSON envelope

`internal/adapters/decoder/envelope/envelope.go`, for `{"type":"trade","data":[{"s":"A","p":1.5,"t":1797084000123}]}`,
also with one object as `data`:

```go
// Package envelope decodes ticks that are inside another JSON object.
package envelope

import (
	"encoding/json"
	"errors"

	"td-alerts/internal/adapters/decoder"
	"td-alerts/internal/adapters/decoder/scan"
	"td-alerts/internal/domain"
	"td-alerts/internal/ports"
)

var errLayout = errors.New("envelope: not an object, or its data is not one or more objects")

// object is a map because struct fields would match "t" and "T" alike.
type object = map[string]json.RawMessage

type envelope struct{ ticks ports.Decoder }

// New returns a decoder for one goroutine.
func New(opts decoder.Options) ports.Decoder { return envelope{scan.New(opts)} }

func (e envelope) Decode(dst *domain.Batch, msg []byte) error {
	var outer object
	if json.Unmarshal(msg, &outer) != nil {
		return errLayout
	}
	data := outer["data"]
	if len(data) == 0 || string(data) == "null" { // a heartbeat or a status
		return nil
	}
	if data[0] != '[' {
		data = append(append([]byte("["), data...), ']')
	}
	var theirs []object
	if json.Unmarshal(data, &theirs) != nil {
		return errLayout
	}
	ours := make([]object, len(theirs))
	for i, t := range theirs {
		// Our name on the left, theirs on the right. Also possible: exchange, bid, ask,
		// day_volume (cumulative), n.
		ours[i] = object{"symbol": t["s"], "price": t["p"], "timestamp": t["t"]}
	}
	plain, err := json.Marshal(ours)
	if err != nil {
		return errLayout
	}
	return e.ticks.Decode(dst, plain)
}
```

`scan` then reads the values, so all forms of numbers and timestamps work. If the symbol is
outside, write `outer["symbol"]` for `t["s"]`. If other messages have `data` too, return `nil`
for them: `if string(outer["type"]) != "\"trade\"" { return nil }`.

In `service.go`, at the top of `newDecoder` after `opts`:
`if s.Decoder == "envelope" { return func() ports.Decoder { return envelope.New(opts) } }`.
In `settings.go`: `env.oneOf("DECODER", "scan", "stdjson", "envelope")`. Start with `DECODER=envelope`.
One message with one tick takes about 3 µs, so a connection can take some 300,000 a second at most.

### CSV

`internal/adapters/decoder/csv/csv.go`, here for `symbol,timestamp in ms,price,day volume`:

```go
// Package csv decodes lines of symbol,timestamp in ms,price,day volume.
package csv

import (
	"bytes"
	"errors"
	"strconv"
	"unsafe"

	"td-alerts/internal/domain"
	"td-alerts/internal/ports"
)

var errLine = errors.New("csv: malformed line")

type decoder struct{}

// New returns a decoder that is safe for concurrent use.
func New() ports.Decoder { return decoder{} }

func (decoder) Decode(dst *domain.Batch, msg []byte) error {
	symbol, rest, _ := bytes.Cut(msg, []byte(","))
	ms, rest, _ := bytes.Cut(rest, []byte(","))
	price, volume, hasVolume := bytes.Cut(rest, []byte(","))
	at, errTS := strconv.ParseInt(text(ms), 10, 64)
	var t domain.Tick
	var errPrice, errVolume error
	t.TS = at * 1e6
	t.Price, errPrice = strconv.ParseFloat(text(price), 64)
	if hasVolume {
		t.DayVolume, errVolume = strconv.ParseFloat(text(volume), 64)
		t.Flags |= domain.FlagVolume
	}
	if len(symbol) == 0 || errTS != nil || errPrice != nil || errVolume != nil {
		return errLine
	}
	dst.SetSymbol(&t, symbol)
	dst.Ticks = append(dst.Ticks, t)
	return nil
}

// text is valid only as long as b: strconv does not keep it.
func text(b []byte) string { return unsafe.String(unsafe.SliceData(b), len(b)) }
```

In `service.go`, at the top of `newDecoder` after `opts`: `if s.Decoder == "csv" { return csv.New }`.
In `settings.go`: `env.oneOf("DECODER", "scan", "stdjson", "csv")`. A header line counts as one malformed
message. `ParseFloat` accepts `NaN` and `Inf`: refuse them if the feed may send them.

### Why is a message refused

`var/why/main.go` (`var/` is not committed):

```go
// Says why the decoder refuses a message: one message per line on stdin.
package main

import (
	"bufio"
	"fmt"
	"os"

	"td-alerts/internal/adapters/decoder"
	"td-alerts/internal/adapters/decoder/stdjson"
	"td-alerts/internal/domain"
)

func main() {
	d := stdjson.New(decoder.Options{})
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(nil, 64<<20)
	for in.Scan() {
		b := domain.NewBatch(1)
		if err := d.Decode(b, in.Bytes()); err != nil {
			fmt.Printf("REFUSED %v: %.200s\n", err, in.Text())
			continue
		}
		fmt.Printf("%d ticks: %.200s\n", len(b.Ticks), in.Text())
	}
}
```
