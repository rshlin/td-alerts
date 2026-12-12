# 0001: The engine decodes with our own scanner

Status: accepted, 2026-12-12

## Context

The decoder turns every frame of the feed into ticks, on one core per connection.
It must accept exactly what `stdjson` accepts and must not allocate. The question
was whether a library, or simdjson through cgo, beats the hand-written `scan`. cgo
costs a C++ toolchain and cross-compilation, so it had to win by more than 30% over
the best pure Go decoder.

## Candidates

Each library filled its best case; messages it refused went to `stdjson`.

- **goccy/go-json** 0.12.0, **bytedance/sonic** 1.16.0 (native arm64 code, skipped
  values not validated), **valyala/fastjson** 1.6.10, **buger/jsonparser** 1.6.1.
- **simdjson** 4.6.9 On-Demand through cgo, C++ writing straight into `[]Tick`: one
  call per message; one call per 250 messages, each parsed alone (batch) or all with
  `iterate_many`.
- minio/simdjson-go 0.4.5 was not measured: it supports amd64 only.

## Numbers

CPU time in ns per message: median (min to max) of 10 interleaved rounds of 3 passes
over 1M messages, frames to `[]Tick` including copies and the cgo call. Go 1.26.0,
GOMAXPROCS=1, M2 Max with other builds running (load average 10 to 18), so compare
within a column and do not read the absolute values as capacity. "Spaced" is the
corpus with a blank after every `:` and `,`.

| Decoder | Documented message | Corpus | Spaced | Allocs/msg | Agrees with stdjson |
|---|---|---|---|---|---|
| **scan** | **93 (84-103)** | **147 (139-157)** | 331 (320-345) | 0 | yes |
| scan, blank-tolerant (prototype) | 84 (82-91) | 129 (126-136) | **143 (140-148)** | 0 | yes |
| simdjson, `iterate_many` | 122 (120-133) | 181 (172-195) | 181 (174-198) | 0 | no: skipped values |
| simdjson, batch | 127 (123-139) | 175 (170-203) | 185 (178-205) | 0 | no: skipped values |
| simdjson, call per message | 151 (142-171) | 190 (182-201) | 202 (189-214) | 0 | no: skipped values |
| goccy | 188 (185-202) | 240 (225-282) | 245 (238-275) | 3 | almost: a null after a value |
| jsonparser | 286 (280-294) | 354 (348-383) | 367 (352-409) | 0 | no: invalid JSON |
| fastjson | 297 (292-327) | 369 (362-388) | 399 (382-427) | 0 | no: rounds prices wrongly |
| sonic | 438 (429-457) | 515 (493-527) | 513 (487-540) | 2 | almost: `-0`, a null after a value |
| stdjson | 4200 | 4900 | 5100 | 90 | reference |

The two scan rows run the same code on compact input: the difference there is noise
and run order, against `scan`. Starting from a newline-delimited read buffer, where
`iterate_many` needs no copy and `scan` must find the newlines, `scan` still leads on
the corpus, 154 to 175, and loses on spaced input, 332 to 170.

## Decision

Use `scan`. On compact JSON, the form we expect from the feed, it is the fastest and
the only fast candidate that agrees with `stdjson` everywhere. No library stays in
`go.mod`.

On spaced JSON the committed `scan` loses to simdjson by 1.8 times and to goccy by
1.35 times. That does not justify cgo: the prototype that tolerates one blank closes
the gap in pure Go and is faster than simdjson there too.

## What would change it

- **The live feed sends blanks.** Add the blank-tolerant path to `scan`, not simdjson.
  We have not checked a recorded live frame.
- **Much larger messages**, or many ignored fields: simdjson's fixed cost per document
  would matter less. Measure again.
- **amd64 servers.** All numbers are arm64; sonic and simdjson have wider SIMD there.
  `BenchmarkDecode` repeats the measurement for `scan`.
