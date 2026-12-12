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
(`stdjson`: 1) over 1M messages, frames to `[]Tick` including copies and the cgo call.
Go 1.26.0, GOMAXPROCS=1, M2 Max with other builds running (load average 16 to 28), so
compare within a column and do not read the absolute values as capacity. Wall time was
too noisy to use. "Spaced" is the corpus with a blank after every `:` and `,`.

| Decoder | Documented message | Corpus | Spaced | Allocs/msg | Agrees with stdjson |
|---|---|---|---|---|---|
| **scan** | **104 (95-119)** | **161 (146-182)** | **170 (166-190)** | 0 | yes |
| simdjson, `iterate_many` | 129 (122-161) | 190 (177-226) | 190 (175-233) | 0 | no: skipped values |
| simdjson, batch | 142 (126-153) | 188 (169-217) | 198 (179-237) | 0 | no: skipped values |
| simdjson, call per message | 154 (148-175) | 194 (185-231) | 198 (191-259) | 0 | no: skipped values |
| goccy | 203 (184-228) | 243 (234-262) | 249 (238-304) | 3 | almost: a null after a value |
| jsonparser | 293 (281-317) | 365 (347-412) | 365 (351-405) | 0 | no: invalid JSON |
| fastjson | 319 (297-335) | 381 (366-415) | 398 (385-453) | 0 | no: rounds prices wrongly |
| sonic | 465 (434-543) | 518 (500-574) | 516 (498-607) | 2 | almost: `-0`, a null after a value |
| stdjson | 4400 | 5200 | 5200 | 90 | reference |

Starting from a newline-delimited read buffer, where `iterate_many` needs no copy and
`scan` must find the newlines, the medians are 111 to 127, 151 to 184 and 178 to 188
in favour of `scan`.

## Decision

Use `scan`. It has the lowest median on every input, although its range overlaps that
of simdjson, and it is the only fast candidate that agrees with `stdjson` everywhere.
cgo is far from the required 30%. No library stays in `go.mod`.

The first version of `scan` had a fast path for compact JSON only and lost to simdjson
by 1.8 times on spaced input. The fast path now accepts whitespace between tokens. That
costs it a few percent on compact input, and whether the live feed sends blanks no
longer matters.

## What would change it

- **Much larger messages**, or many ignored fields: simdjson's fixed cost per document
  would matter less. Measure again.
- **Undocumented keys, escapes, nulls or quoted numbers in most messages**: they take
  the slower general path of `scan`.
- **amd64 servers.** All numbers are arm64; sonic and simdjson have wider SIMD there.
  `BenchmarkDecode` repeats the measurement for `scan`.
