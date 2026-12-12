# Throughput and latency

Measured on 2026-12-12. The rows without a limit are from 08:12 to 08:28, at commit `23a4d3b`.
The engine has been merged with later changes since; a comparison at 1M ticks/s and without a
limit showed no difference. The rows with a rate are from 09:08 to 09:16, with the engine of
`a92a4d6`: the earlier ones had an error of up to about 0.1 ms in due to receipt, because the
flood kept its schedule on another clock than the receipts.
Every run was checked by the oracle: each alert exactly once, none missing, none unexpected.

## In short

- One WebSocket connection: **about 7M ticks/s**. Eight connections: about 12M.
- From 10,000 to 1M ticks/s the median alert reaches its client **0.06 to 0.09 ms after its
  tick was due**, and 33 to 55 us after the engine has read the tick.
- The limit in alerts is **about 6M per second**.
- The p99 is mostly that of the machine, which was busy with other work: see
  [What limits it](#what-limits-it).

## Machine and method

Apple M2 Max, 8 performance and 4 efficiency cores, 32 GiB, macOS 15.0.1, Go 1.26.0. Other
programs kept two to three cores busy all the time. The load average before each row is in
the table; 12 would be a full machine.

- The flood is a process of its own with `GOMAXPROCS=3` and sends WebSocket frames over the
  loopback interface. The socket's receive buffer is 6 MiB (`feed_read_buffer` in `/stats`).
- The engine has `GOMAXPROCS=8`. **The clients that receive the alerts run in its process**,
  so the numbers include their work.
- A row is the median of 5 runs, with the lowest and the highest in brackets. Rows at 50% and
  90% refer to the median maximum of the same row in the table.
- **read to receipt**: from the engine's read of a tick to the client's receipt of the alert.
- **due to receipt**: from the moment the tick was due in the flood's schedule, so it includes
  all waiting, also that of a flood that is late itself. Without a limit there is no schedule.
- **Clock**: the schedule, the engine's reads and the receipts all use the wall clock, the one
  that two processes share. An alert whose tick was read before it was due shows that the
  clocks disagree. The bench counts these and fails above 0.1%; the rows here have none. It
  does not see a disagreement that makes the latency look longer.
- **blocked**: how long connections waited for a full shard queue, all together.

Repeat a row with its name and a rate, 0 for no limit:

```sh
scripts/bench.sh ws100 0
scripts/bench.sh ws100 100000
SHARDS=8 scripts/bench.sh connections 0
scripts/bench.sh ws100 1000000 -profile cpu=cpu.pprof     # or mutex, block, allocs, trace
```

| Row | What it is |
|---|---|
| `ws100` | 100 symbols, 10,000 rules, 4 clients, 1 connection; the others differ from it as follows |
| `few` | 8 symbols, 1,000 rules |
| `many` | 5,000 symbols |
| `connections` | 8 feed connections |
| `clients` | 50 clients |
| `mixed` | also 100 pair rules, 10 wildcard rules, 10 broken client connections |
| `storm` | every rule fires on every crossing |
| `skew` | 90% of the ticks and of 100,000 rules on one symbol: about 14 alerts per tick |
| `few-heavy` | 8 symbols, 100,000 rules: about 3 alerts per tick |

## Results

Latencies are p50 / p99 / p999.

| Row | Rate | Load | Ticks/s | Alerts/s | Read to receipt | Due to receipt | Blocked | RSS, MiB |
|---|---|---|---|---|---|---|---|---|
| ws100 | 1k/s | 10 | 0.000999M [0.000999-0.001] | 0k | 63 us / 147 us / 279 us | 311 us / 426 us [393 us-721 us] / 1.0 ms | 0 ms | 74 |
| ws100 | 10k/s | 8 | 0.00999M [0.00999-0.01] | 1k | 37 us / 205 us / 983 us | 82 us / 524 us [360 us-3.0 ms] / 3.8 ms | 0 ms | 81 |
| ws100 | 50k/s | 10 | 0.05M [0.05-0.05] | 3k | 33 us / 360 us / 2.5 ms | 59 us / 1.6 ms [377 us-15.2 ms] / 24.1 ms | 0 ms | 87 |
| ws100 | 200k/s | 11 | 0.2M [0.2-0.2] | 13k | 41 us / 426 us / 4.1 ms | 63 us / 885 us [393 us-4.7 ms] / 9.4 ms | 0 ms | 121 |
| ws100 | 1000k/s | 10 | 0.999M [0.999-0.999] | 63k | 55 us / 1.1 ms / 3.8 ms | 86 us / 1.7 ms [852 us-8.1 ms] / 8.1 ms | 0 ms | 235 |
| ws100 | unlimited | 12 | 6.79M [6.51-6.96] | 429k | 508 us / 2.0 ms / 6.0 ms | - | 2 ms | 322 |
| ws100 | 50% | 11 | 3.39M [3.39-3.39] | 213k | 164 us / 3.1 ms / 7.6 ms | 213 us / 8.4 ms [3.0 ms-88.1 ms] / 13.1 ms | 9 ms | 279 |
| ws100 | 90% | 13 | 6.08M [5.88-6.1] | 381k | 360 us / 3.3 ms / 12.6 ms | 1.2 ms / 52.4 ms [29.4 ms-109.1 ms] / 52.4 ms | 16 ms | 427 |
| few | unlimited | 13 | 7.2M [7.1-7.26] | 224k | 377 us / 688 us / 1.1 ms | - | 0 ms | 160 |
| few | 50% | 11 | 3.59M [3.59-3.6] | 112k | 106 us / 3.7 ms / 7.6 ms | 147 us / 9.4 ms [4.2 ms-21.0 ms] / 12.6 ms | 4 ms | 155 |
| few | 90% | 13 | 6.44M [6.3-6.47] | 200k | 180 us / 885 us / 2.1 ms | 254 us / 16.3 ms [1.4 ms-54.5 ms] / 17.8 ms | 0 ms | 233 |
| many | unlimited | 15 | 6.97M [6.71-7.03] | 64k | 410 us / 2.1 ms / 3.8 ms | - | 3 ms | 409 |
| many | 50% | 14 | 3.48M [3.12-3.48] | 32k | 74 us / 2.2 ms / 5.8 ms | 106 us / 5.5 ms [4.7 ms-402.7 ms] / 10.0 ms | 1 ms | 414 |
| many | 90% | 15 | 6.25M [5.77-6.27] | 57k | 254 us / 1.8 ms / 7.6 ms | 426 us / 44.0 ms [11.0 ms-176.2 ms] / 46.1 ms | 19 ms | 664 |
| connections | unlimited | 15 | 11.9M [11.6-12.5] | 751k | 2.4 ms / 8.9 ms / 12.1 ms | - | 3438 ms | 345 |
| connections | 50% | 15 | 5.94M [5.92-5.94] | 372k | 1.0 ms / 14.7 ms / 35.7 ms | 3.8 ms / 56.6 ms [12.1 ms-88.1 ms] / 83.9 ms | 2386 ms | 454 |
| connections | 90% | 16 | 9.94M [9.2-10.6] | 622k | 2.5 ms / 15.7 ms / 39.8 ms | 79.7 ms / 218.1 ms [134.2 ms-469.8 ms] / 234.9 ms | 8881 ms | 693 |
| clients | unlimited | 14 | 6.89M [6.59-7.05] | 435k | 852 us / 2.6 ms / 3.9 ms | - | 2 ms | 324 |
| clients | 50% | 16 | 3.44M [3.44-3.44] | 216k | 295 us / 5.5 ms / 9.4 ms | 377 us / 12.1 ms [5.0 ms-26.2 ms] / 17.8 ms | 27 ms | 294 |
| clients | 90% | 17 | 6.19M [6.07-6.19] | 388k | 655 us / 4.1 ms / 7.9 ms | 983 us / 29.4 ms [8.4 ms-125.8 ms] / 31.5 ms | 46 ms | 457 |
| clients | 100k/s | 13 | 0.0999M [0.0999-0.1] | 7k | 39 us / 2.0 ms / 3.9 ms | 66 us / 3.9 ms [2.4 ms-6.3 ms] / 9.4 ms | 0 ms | 124 |
| mixed | unlimited | 13 | 6.36M [5.91-6.49] | 426k | 557 us / 1.4 ms / 1.8 ms | - | 0 ms | 337 |
| mixed | 50% | 15 | 3.18M [3.17-3.18] | 213k | 156 us / 3.7 ms / 6.8 ms | 205 us / 11.5 ms [4.5 ms-15.7 ms] / 16.3 ms | 5 ms | 294 |
| mixed | 90% | 15 | 5.72M [5.56-5.72] | 381k | 426 us / 3.3 ms / 12.1 ms | 1.7 ms / 44.0 ms [11.0 ms-192.9 ms] / 46.1 ms | 27 ms | 444 |
| storm | unlimited | 13 | 7.12M [7.05-7.16] | 752k | 377 us / 754 us / 1.3 ms | - | 0 ms | 351 |
| storm | 50% | 16 | 3.55M [3.49-3.56] | 373k | 102 us / 3.3 ms / 6.3 ms | 147 us / 8.9 ms [6.8 ms-12.6 ms] / 11.5 ms | 1 ms | 386 |
| storm | 90% | 15 | 6.4M [6.38-6.4] | 671k | 172 us / 2.2 ms / 3.9 ms | 246 us / 13.6 ms [3.4 ms-44.0 ms] / 16.3 ms | 1 ms | 631 |
| skew | unlimited | 17 | 0.362M [0.251-0.428] | 5117k | 15.2 ms / 35.7 ms / 41.9 ms | - | 750 ms | 1987 |
| skew | 50% | 15 | 0.181M [0.18-0.181] | 2682k | 344 us / 29.4 ms / 48.2 ms | 442 us / 39.8 ms [28.3 ms-125.8 ms] / 50.3 ms | 109 ms | 2446 |
| skew | 90% | 13 | 0.324M [0.27-0.325] | 4746k | 2.6 ms / 60.8 ms / 79.7 ms | 3.0 ms / 75.5 ms [19.9 ms-604.0 ms] / 83.9 ms | 676 ms | 4383 |
| few-heavy | unlimited | 20 | 2.24M [1.61-2.54] | 5768k | 83.9 ms / 251.7 ms / 268.4 ms | - | 797 ms | 4313 |
| few-heavy | 50% | 12 | 1.12M [1.12-1.12] | 3328k | 557 us / 17.8 ms / 29.4 ms | 655 us / 28.3 ms [10.0 ms-88.1 ms] / 33.6 ms | 49 ms | 3104 |
| few-heavy | 90% | 13 | 1.64M [1.4-1.86] | 4347k | 75.5 ms / 453.0 ms / 486.5 ms | 121.6 ms / 771.8 ms [260.0 ms-1140.9 ms] / 805.3 ms | 1493 ms | 5381 |

At 1,000 ticks/s the due-to-receipt median is higher than at 10,000 because of the flood: it
sleeps between ticks, and here a sleep of 1 ms ends 0.25 ms late in the median.

Compare the p99 and p999 of two rows only with their ranges in mind. Where a row is worse at
50% than at 90%, such as read to receipt in `few`, stalls of the machine hit more of its runs.

At 90% there is little room to catch up after a stall, so even the median from due to receipt
differs between runs: in `ws100` from 0.28 to 80 ms.

## What limits it

**One connection: the reading goroutine and the flood.** Decoding takes 2% of the CPU time at
7M ticks/s. Most of the rest is the kernel copying sockets. The shards are not busy: blocked
time is near 0.

**Many connections: the shards.** Connections wait for full queues.

**Many alerts per tick: the delivery.** At about 6M alerts/s the sequencer, the socket writes
and the clients are at work all the time. Past that, alerts queue up in the log.

**At 100,000 ticks/s and less: nothing in the engine.** Its own code is about 1% of the CPU
samples; the rest is the kernel, the Go scheduler and the bench asking for `/stats`.

**The tail: the machine.** A small program that only reads the clock, with no engine running,
was stopped for up to 14.6 ms, and its 1 ms sleeps ended up to 24.6 ms late. The flood itself
was at most 9 to 22 ms late in four runs at 200,000 ticks/s whose p99 from due to receipt was
2.4 to 12 ms. The garbage collector is not the cause: with
`GOGC=off` the tail of `skew` got longer, not shorter.

## Defaults and why

Medians with [lowest-highest] of runs that took turns with the default, 5 each unless the
table says otherwise. "Maximum" is ticks/s of `ws100` without a limit.

| Setting | Default | Reason |
|---|---|---|
| `SHARDS` | 4 | 2 is slower where shards are the limit; 6 and 8 gain less than the noise and have a longer tail: see the table below |
| `SHARD_BY` | `first_seen` | `hash` puts 6 of 12 common tickers on one shard of 4, this puts 3. 8 symbols on 8 connections, 9 runs: blocked 3.2 s [2.2-4.0] with `hash`, 1.3 s [0.8-2.0] with this. No difference with 100 symbols |
| `INLINE_LIMIT` | 64 | CPU time against 0, in runs of 4 s: 4.3 s [4.2-5.1] against 6.3 s [5.9-6.4] at 100k ticks/s, 11.3 s [10.7-11.6] against 15.5 s [14.1-16.3] at 1M. 16 and 256 were not better. With `FEED_CONNECTIONS` above 1, compare with `INLINE_LIMIT=0`: the review saw longer tails with 64 in 4 of 5 pairs of runs on 8 connections, not proven beyond the noise |
| `BATCH_TICKS` | 256 | Maximum 6.97M [6.90-7.07], with 64 only 6.40M [6.01-6.67]. Without a limit 1024 has a p99 from read to receipt of 5.5 ms [1.5-10.0] against 1.1 ms [1.0-2.6] |
| `READ_BUFFER` | 512 KiB | Maximum 6.97M [6.90-7.07], with 64 KiB 6.57M [3.75-6.77]. 256 KiB lowers the median from read to receipt at the maximum, 344 us [311-557] against 475 us [459-557] in 9 runs, but not from due to receipt at 6M |
| `FIRING_CAP` | 256 | not varied |
| `GOGC`, `GOMAXPROCS` | Go's | `GOGC=400` gained nothing beyond the noise in any row tried and took more memory, in `skew` 2264 MiB [2230-2281] against 1984 [1952-1987]. Maximum with 4, 8 and 12 processors, 7 runs: 7.13M [6.73-7.28], 7.08M [6.75-7.15], 6.83M [6.24-7.16] |
| `GOMEMLIMIT` | set by the binary | a ceiling that follows from `LOG_BYTES` and `HISTORY_BUDGET` |

`SHARDS` in the row `connections` without a limit, 5 runs each, load 13 to 15:

| `SHARDS` | Ticks/s | Read to receipt p50 | p99 | p999 | Blocked |
|---|---|---|---|---|---|
| 2 | 9.69M [9.32-9.88] | 2.1 ms [2.0-2.2] | 4.7 ms [4.5-5.8] | 6.0 ms [5.5-8.4] | 4.7 s [4.5-4.9] |
| 4 | 11.9M [10.1-13.7] | 2.4 ms [2.0-3.1] | 8.4 ms [6.3-14.7] | 12.1 ms [8.1-27.3] | 3.4 s [2.8-4.2] |
| 6 | 12.4M [11.2-12.9] | 2.9 ms [2.6-4.1] | 15.2 ms [13.1-17.8] | 22.0 ms [18.9-29.4] | 2.9 s [2.8-3.3] |
| 8 | 13.0M [11.6-14.2] | 2.6 ms [2.1-3.7] | 14.2 ms [10.5-23.1] | 25.2 ms [17.8-35.7] | 2.1 s [1.3-3.0] |

So `bin/td-alerts` without any of these settings is the fast configuration.

## Tried and not kept

- **Cursors that do not share the log's `done` channel.** It looked faster at first. Runs in
  turn showed the opposite: 211 to 383 ns per firing before and 2,111 to 2,315 after with
  1,000 clients that read all the time, and no gain with 50 real ones. The likely reason: readers
  that are held up are behind already, so a new alert need not wake them.
- **Polling before a blocking receive** (`SPIN_US`) was not built. Small reads no longer wake
  another goroutine, so at 10k to 200k ticks/s there is nothing left to poll for.
- **The flip of windowed sums** (up to 2.5 ms, measured earlier with 360,000 timestamps in one window)
  stays. The cost per tick is the same for a window of a minute and of an hour. With
  timestamps in whole seconds, an hour is 3,600 entries.
- **The decoder for messages with spaces** costs compact messages 3% to 10% more decoding time
  (measured earlier). Decoding is 2% of the CPU time.

## Profile-guided build

Not used yet. It comes last, right before the freeze, with a profile of the real feed's shape:

```sh
scripts/bench.sh ws100 1000000 -profile cpu=/tmp/cpu.pprof
go build -pgo=/tmp/cpu.pprof -o bin/td-alerts ./cmd/td-alerts
```
