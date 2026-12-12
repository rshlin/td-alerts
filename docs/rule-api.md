# Rule API

What a client of `POST /rules` and `DELETE /rules/{id}?owner=X` can rely on. Which
firings a rule produces is defined in [semantics.md](semantics.md).

- **200** means that the change is stored and in effect on every shard. `rules` has one
  ack per rule, in the order of the request, with the tick from which on the change is in
  effect: [semantics.md](semantics.md), rules 11, 18 and 30. The feed numbers the ticks: if it
  does not, `n` is 0 everywhere. For a rule on `*` the ack
  has the number of `symbols` that the rule evaluates so far. With `?symbol_n=1` it also
  has `symbol_n`, the `n` of each of them: this can be many megabytes.
- **400** means that the request is wrong and nothing was changed. It names the rule and
  the field. `n` of a series may be at most `MAX_SERIES_N` (100000) and `window_ms` at
  most `MAX_WINDOW` (168h), also in `pair` and `all`, because a series keeps that many
  ticks in memory. Rules that are already stored are not checked again at a start.
- **503 with `Retry-After: 1`** means that the change is not confirmed. Either the reply
  says that it is still pending, and then it takes effect later, or nothing was changed.
  This happens when there is no confirmation within `ACK_TIMEOUT` (5 s), when
  `MAX_PENDING` (1024) changes are unfinished for that long, and at shutdown. Repeat the
  request; send a POST with an `Idempotency-Key`, otherwise the repeat can create a
  second rule.
- **404 for a DELETE** means that the rule cannot fire any more. A DELETE that got 503
  is repeated until it gives 200 or 404. It also works while the POST is still pending.
- **500 after a store failure** can leave a rule listed by `GET /rules` that is not live,
  and the next start would make it live again: repeat the DELETE, or delete the rule if
  it was a POST that failed.

## Idempotency-Key

A POST with the key of an earlier one gets the original reply, byte for byte, and
creates nothing; `symbol_n` in the query of the repeat does not change the reply. With a
different body, compared byte by byte, it gets 409. Keys belong to the owner, in a batch
to that of its first rule. A request that created nothing is not remembered. A repeat can
create a second rule in these cases:

- after a restart: keys are kept in memory only;
- after the key was dropped: the latest 100,000 requests with at most 64 MiB of replies
  are kept for all owners together, so one busy owner can displace the keys of another;
- after a 500 whose rules could not be removed from the store again.
