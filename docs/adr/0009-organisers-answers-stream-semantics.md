# 0009. Organisers' answers on stream semantics (Q8, Q9, Q11, Q12)

Status: accepted. Confirms rows Q8, Q11 and Q12 of [0006](0006-fallbacks-for-open-questions.md);
supersedes row Q9.

On 12 Dec 2026 at 15:28 the organisers answered in the hackathon channel (items 3–6 of our questions;
items 1–2 became README commits, see [0007](0007-organisers-answer-default-indicator-line.md) and
[0008](0008-organisers-answer-mixed-rules.md)).

| Row | Their answer, in short | Decision |
|---|---|---|
| Q8 empty interval | `EVAL:` is a stand-in for a real symbol; do what you would do for a real symbol with no ticks in an interval | Unchanged: no candle. The API omits intervals without trades, and a real symbol's candles come from ticks the same way |
| Q11 too few candles | Live symbols warm up from `/time_series`; for `EVAL:`, until an indicator has enough candles every comparison with it is false | Unchanged: "no value" → false; live pairs warm up (task 6b) |
| Q12 crossing length | An indicator crossing is true only on the tick that closes the candle where it crossed; false on later ticks | Unchanged: one step |
| Q9 latency | The WebSocket timestamp is the minute the price belongs to; the moment of the price is when the event arrives; use that as `triggered_at`; latency is measured from it to `detected_at`. An event with an older minute is a correction to a closed candle's close | **Changed**, below |

Q9, the new decision:
- Live ticks: `triggered_at` = the time the event arrived (`Tick.ReceivedAt`); the feed minute stays in
  the alert `values`. `EVAL:` ticks keep `triggered_at` = the tick timestamp (README "Eval ticks").
- A live event whose minute is older than the symbol's current minute is no longer dropped as out of
  order. It sets the close of that closed candle (and widens its high/low); a 5min or 1h candle whose
  last minute it is gets the same close; indicators that read the corrected candle are recomputed from
  the stored bars. A correction is not a price moment: rules are not evaluated on it, and the next tick
  sees the corrected indicators. A correction for a candle no longer kept, or for a pair no rule needs,
  is ignored and counted. `EVAL:` keeps the 400 for an out-of-order tick (README).
- The latency metric is measured from arrival to commit, matching the organisers' measure.

Change points: `stream/service/engine.go` (alert time, correction path), `stream/domain` candle series
(correct a closed bar), task 6a (pass older-minute live ticks to the engine instead of dropping them).
