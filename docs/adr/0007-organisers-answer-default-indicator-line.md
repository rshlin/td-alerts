# 0007. Organisers' answer: a multi-line indicator defaults to its first line

Status: accepted. Supersedes row Q1 of [0006](0006-fallbacks-for-open-questions.md).

The organisers answered Q1 without a message in the channel: on 12 Dec 2026 they changed the task
README (commit 7080eec, "README: pick a line of multi-line indicators with output"). Our monitor picked
it up from the task repository, not from Slack, so silent README commits count as answers and the
monitor keeps watching the repository.

The README now says: an indicator with several lines picks one with `output`, the key of the line in
the API response `values`; without `output` the rule uses the first line, `macd` for `macd` and
`upper_band` for `bbands`; an unknown `output` is a 400 with a reason.

Decision: follow it. `output` stays as we built it. The default for `bbands` changes from our
`middle_band` to `upper_band`; for `macd` it stays `macd`. `indicator.DefaultOutput` becomes the single
definition; `condition/operands.go`, `indicator/bbands.go` and the OpenAPI `output` description use or
restate it instead of keeping their own copies.

Consequence: a stored rule without `output` on `bbands` now compares the upper band. No rule was stored
outside tests before the change.
