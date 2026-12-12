# 0006. Fallbacks for questions the organisers have not answered

Status: accepted

Six questions went to the organisers on 12 Dec 2026; they answered on the same day (see ADRs
[0007](0007-organisers-answer-default-indicator-line.md) to [0009](0009-organisers-answers-stream-semantics.md)),
and C1 is a README-vs-API conflict we closed ourselves. The engine did not wait for answers. For each item we pick one behaviour
and say why. A setting would be added only where an operator of a production deployment would
reasonably want the other behaviour; none of the seven has such a reason, so all are decided in code.
If an organiser answers differently, the change point is the one place to edit, plus its test.

| Id | Question | Decision | Why | Change point |
|---|---|---|---|---|
| Q1 (superseded by [0007](0007-organisers-answer-default-indicator-line.md)) | Which line of `macd` / `bbands` a rule compares | Optional `output` in the indicator operand, API names; default `macd` and `middle_band`; unknown output → 400 | The main line is what "MACD" and "Bollinger" mean unqualified; a rule that needs another line names it. Per rule, not per deployment | `indicator.DefaultOutput`; today `condition/operands.go` `defaultOutputs`, the `""` case in `indicator/bbands.go` and the OpenAPI `output` description repeat it, so an answer edits all four until they are folded into `DefaultOutput` |
| Q7 | Rule mixing an intraday interval with `1day` / `field` / `news` | 400 with the reason | README L23 gives `price` a different meaning in stream and daily rules, so a mixed rule has no single meaning; split it into two rules | `condition/parse.go` `classify` |
| Q8 | Candle for an interval with no ticks (`EVAL:`) | No candle | README L69: "a candle closes when the first tick of the next interval arrives", so an interval without a tick never opens one | `stream/domain/candles.go` `Series` |
| Q9 (superseded by [0009](0009-organisers-answers-stream-semantics.md)) | What the 1 s latency is measured on | Was: `triggered_at` = feed timestamp (README L44), `received_at` in alert `values`. Now: live `triggered_at` = arrival time, the feed minute in `values.feed_time`; latency metric from arrival to commit | The feed stamps minute starts, so `detected_at − triggered_at` (run_evals.py) cannot be under 1 s with the feed timestamp | `stream/service/engine.go` `alert` and `FeedTimeKey` |
| Q11 | Indicator before enough candles | No value → every comparison with it is false | The API prints 0 for warm-up bars (`testdata/twelvedata/first_bars`); a 0 read as a value would fire `rsi lt 30` on a new symbol | `indicator` `Ready()`; leading-zero trim in `marketdata/service/daily.go` |
| Q12 | How long an indicator crossing is true | One tick (the step where it happens) | A crossing is an event, the same for price and indicators; holding it to candle close would fire `all[...]` on later ticks the crossing did not cause. A candle-level crossing would be a new operator | `condition/operators.go` crosses operators |
| C1 | `earnings` of an ETF (the API returns data for SPY) | Absent, per README L27 and case F03 | README names the case; the API's ETF earnings are not real reports (SPY: two "reports" nine days apart, with an EPS an ETF does not have), so no operator would want them | `marketdata/service/fundamentals.go` |

Consequences: no new setting. Related knobs already exist: `TWELVEDATA_DAILY_SETTLE` (margin after an
exchange close) and per-rule news `max_age_hours`. Our README lists these decisions; the triage register
links here; an organiser's answer changes one change point plus its test.
