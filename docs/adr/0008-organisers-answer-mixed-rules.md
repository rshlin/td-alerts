# 0008. Organisers' answer: mixing stream and daily operands is ours to decide

Status: accepted. Confirms row Q7 of [0006](0006-fallbacks-for-open-questions.md).

The organisers answered Q7 without a message in the channel: on 12 Dec 2026 they added to the task
README (commit 2e38231) that a rule mixing stream intervals with `1day` indicators or `field` is up to
the participant — accept it with documented semantics, or return `400` with a reason. Evals do not cover
it; review does, and "a crash or a silently wrong result costs points".

Decision: keep the `400` with a reason that names both operands (as built in `condition/parse.go`
`classify`). A mixed rule has no single evaluation clock (README L23 defines `price` differently for
stream and daily rules), so any acceptance would need invented semantics; rejecting it loudly is the
choice that can neither crash nor be silently wrong. Our README documents it.

Consequence: no code change; a review-facing test asserts the 400 and its reason for each mixed form
(`1min` indicator with `1day` indicator, with `field`, with `news`).
