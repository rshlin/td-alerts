# Semantics

This document is the only authority on which firings a stream of ticks and
commands must produce. The engine and the oracle are written from it
independently. In the examples `L` is the rule's level, and the mode is
`crosses` (`CrossAny`) and the rearm policy `every` unless stated otherwise.

## Values and time

1. **State is per slot.** A slot is a pair (rule, symbol). A rule on one symbol
   has one slot; a wildcard rule (`*`) has an independent slot for every symbol.
   Symbols are compared in ASCII upper case.
   *Example: one tick of AAPL never changes what rule `*` does on MSFT.*
2. **Ticks are evaluated in arrival order**, one at a time per symbol, whatever
   their timestamps. A late or repeated tick is an ordinary tick, unless one of two
   policies drops it. Both are off by default:
   - `DROP_STALE` drops a tick whose `TS` is below the symbol clock (rule 3);
   - `DROP_DUPLICATES` drops a tick that equals the symbol's previous tick in `TS`,
     price, bid, ask, `day_volume` and the flags that say which of bid, ask and
     `day_volume` the feed sent. `n` and the receive time are not compared.

   A dropped tick counts as never having arrived: it has no effect on the clock, the
   series and the history, and the next tick is compared with the latest one that was
   kept. So the first tick of a symbol is never dropped. The numbers `n` come from
   the feed and stay as they are: that of a dropped tick is missing, no firing and no
   ack carries it, and below "tick `n+1`" means the next tick that was kept.

   Ticks that are sent while the feed is disconnected are not replayed: the next tick is
   compared with the last one that arrived.

   With `FEED_CONNECTIONS` above 1 the server must send each symbol on only one of them.
   Otherwise every tick counts once per connection, in an interleaved order: volumes and
   averages are wrong and rules fire falsely. `DROP_DUPLICATES` does not repair that.

   The counters `stale` and `duplicates` count these ticks whether they are dropped or
   not. Without `DROP_STALE` a tick can be in both.
   *Example: prices 99, 101 with timestamps 10 s, 8 s: the second tick fires up; with
   `DROP_STALE` nothing fires. Example: `sma(3)` at L=100 on 0, 111, 90, 102, 102, the
   last two with the same timestamp: up fires at n=4 and down at n=5; with
   `DROP_DUPLICATES` only up fires.*
3. **Symbol clock.** `now = max(previous now, tick.TS)`, over all ticks of the
   symbol, including those that arrived before the rule was added. Windows and
   cooldowns use `now`, never the raw timestamp or the wall clock: a series is
   given every tick, replayed ones included, with `TS` already set to `now`. The
   payload of a firing keeps the raw `TS`.
   *Example: timestamps 10, 8, 11 s give `now` = 10, 10, 11 s.*

   One timestamp far in the future would hold the clock there: cooldowns would not end and
   windows would never move on. So a tick is skipped as a **time outlier** if its `TS` is
   more than `MAX_TIME_JUMP` (24 h, 0 = off) ahead of both the symbol clock and the time at
   which it was received. It counts as never having arrived, like a dropped tick in rule 2,
   except that `time_outliers` counts it and no other counter but `ticks`. A symbol that was
   silent for days is not affected, nor is a feed with a time of its own, if the ticks of
   each symbol are closer together than `MAX_TIME_JUMP`. If such a feed jumps further into
   the future for good, its ticks are skipped until the wall clock has caught up: set
   `MAX_TIME_JUMP=0` for it.

   The first tick of a symbol cannot be judged, because it has no clock to compare with: it
   is always taken. In a pair rule (rule 30) that is also the first tick of the other symbol
   that its shard gets.
   *Example: with timestamps of today, then one of next year, then of today again, the
   second tick changes nothing.*
4. **A rule sees the values of its series**, computed by the code in
   `internal/domain`, which the oracle shares. A tick for which the series has no
   value does not exist for the slot: no side, no firing, no baseline. It does
   advance the symbol clock. Values are always finite.
   *Example: `sma(3)` on prices 1, 2, 3 gives the slot its first value on the
   third tick.*

   `volume_sum` adds up the increases of `day_volume` over a reference, the last
   value accepted. A value below half of the reference starts a new day: it counts
   in full and becomes the reference. A smaller drop is a late tick: it adds nothing
   and the reference stays. A late tick of the previous day that comes after the reset
   cannot be told from trading: its increase counts as volume, and the next tick of the
   new day then usually looks like another reset and counts in full again.
   *Example: `day_volume` 1000, 1200, 1150, 1250, 30 adds 0, 200, 0, 50, 30. If a late
   1260 and then 40 follow, they add 1230 and 40.*

## Crossing

5. **Side.** `side(v) = v >= L`: true is "above", false is "below". The comparison
   is exact, without a tolerance. Equality is above.
   *Example: at L=100, side(100) is above and side(99.99) is below.*
6. **Crossing.** A crossing is a change of side between two consecutive values of
   the slot: up is below to above, down is above to below. Only the two end
   points matter, so a gap crosses every level it jumps over.
   *Example: 99, 100, 100, 99, 100 at L=100 gives up, nothing, down, up. A jump
   from 99 to 103 fires the rules at 100, 101, 102 and 103, each once.*
7. **Modes.** The direction of a firing is the side entered.

   | Mode | Fires on | Can fire on its baseline (rule 8) |
   |---|---|---|
   | `crosses` | up and down | no |
   | `crosses_up` | up | no |
   | `crosses_down` | down | no |
   | `is_above` | up | yes, if the baseline is above |
   | `is_below` | down | yes, if the baseline is below |

   `is_above` and `is_below` fire on entering the state, not on every tick in it.
   *Example: `is_above` at L=100 on 101, 102, 99, 100 fires on 101 and on 100.
   `is_below` never fires on a value of exactly 100.*

## Baseline and insertion

8. **The first value of a slot is its baseline.** It sets the side and is not a
   crossing. Only `is_above` and `is_below` can fire on it.
   *Example: first value 101 at L=100: `crosses` and `crosses_up` stay silent,
   `is_above` fires up.*
9. **Insertion.** An add command takes effect between two ticks of the symbol.
   Let `n` be the number (`Tick.N`) of the symbol's latest tick before it. The
   baseline is the latest value the series has produced for the symbol, even if
   tick `n` itself gave none. An insertion firing of `is_above` or `is_below`
   happens at once and carries tick `n`. Crossings are possible from tick `n+1` on.
   If the series has never produced a value, there is no baseline yet: it is the
   first value that comes later.
   *Example: ticks 1 and 2 are 99 and 101, then rules at L=100 are added:
   `is_above` fires at n=2; `crosses` first fires when the price falls below 100.
   Example: `volume_sum` is 500 on tick 5, tick 6 has no volume, then `is_above` at
   L=400 is added: it fires at once with n=6.*
10. **Where the value at insertion comes from.** Rules with the same series
    parameters share one series per symbol. It lives as long as some live rule uses
    it (a rule with a spent `once` is live until deleted; an update that keeps the
    series keeps it running). After the last one is gone, it is created anew. A new
    series first replays the ticks the engine has retained for the symbol, the latest
    ones up to a configured number; it has produced only the values of that replay.
    At least the latest tick is retained, so `last` always has a baseline on a symbol
    that was seen.
    From then on it equals a series that has run since the symbol's first tick if
    all ticks were retained, or if the retained ones cover its latest value: the `n`
    ticks of `sma(n)`, or the window and a tick before it (for `volume_sum` one with a
    volume). Otherwise it may differ while its window still reaches back before the
    retained ticks; `ema` never forgets its first price, so it keeps a difference that
    fades with every tick. A `volume_sum` for which no volume from before its window is
    retained has no reference: the first volume tick it sees counts as nothing, and its
    values may differ until that tick has left the window, or longer if it was a late
    tick. A symbol retains fewer ticks than configured if the memory for the ticks of
    all symbols was used up while it was filling its own; `history_capped` counts these
    symbols.
    An observer that does not know what was retained can predict only `last` and
    series that have run since the symbol's first tick.
    *Example: `sma(3)` added after three ticks of which only one was retained has
    no baseline; its first value comes two ticks later.*
11. **The ack** of an add reports, per rule, `n` (0 if the symbol was not seen or if the
    feed sends no `n`) and the baseline, or that there is none. For a wildcard rule it reports only
    `SymbolN`, the `n` of every symbol seen so far that the rule evaluates. Firings
    on tick `n` may reach a subscriber before the ack reaches the caller. An ack
    with an error means that the shard applied nothing of the command.
    *Example: after tick 7 at 101 the ack of a rule on `last` says n=7, baseline 101.*
12. **Wildcard.** For every symbol already seen, adding a wildcard rule is an
    insertion under rules 9 and 10. A symbol seen later starts with its first
    value as the baseline. Each shard creates wildcard slots only for the first
    symbols it sees, up to a configured number. Later symbols are not evaluated by
    wildcard rules: each of their ticks is counted in `wildcard_overflow` while a
    wildcard rule is live.

    All wildcard rules together get at most `MAX_WILDCARD_SLOTS` (20,000,000) slots, an
    equal share of them on each shard. Once a shard has used up its share, a wildcard rule
    gets no slot there on further symbols and is not evaluated on them. `wildcard_refused`
    counts the slots that were refused, and a warning is logged once. Slots go to the rules
    in the order in which they were added, and within a rule to the symbols in the order in
    which the shard first saw them. Deleting a wildcard rule gives its slots back for rules
    that are added and for symbols that appear afterwards, but a rule that was refused a
    slot on a shard gets no further ones there until it is updated or created again.

    Rules that name a symbol are not affected by these limits.
    *Example: `is_above *` at L=100, added when AAPL is 150 and MSFT 50, fires for
    AAPL at once; TSLA appears later at 200 and fires on its first tick.*

## Rearm

13. **Every** fires on each event the mode selects.
    *Example: `crosses_up` at L=100 on 99, 101, 99, 101 fires twice.*
14. **Once** fires at most once per slot; an insertion firing counts. The rule
    stays listed but the slot is finished.
    *Example: `once *` can fire once for AAPL and once for MSFT.*
15. **Cooldown(d).** After a firing at symbol clock `t` the slot is silent while
    `now - t < d`; a tick with `now - t >= d` can fire. An insertion firing starts
    a cooldown at the symbol clock of tick `n`. Suppressed events neither fire nor
    extend the cooldown.
    *Example: d=10 s, fired at 0 s: a crossing at 9 s is silent, one at 10 s fires.*
16. **A crossing inside a cooldown is not remembered**, but the side is still
    tracked on every value. The first tick after the cooldown is compared with the
    value just before it, like any other tick. This holds for `is_above` and
    `is_below` too: being in the state when the cooldown ends is not an event.
    *Example: d=10 s, L=100, values 99, 101, 99, 99, 101 at 0, 1, 5, 11, 12 s:
    up fires at 1 s, the fall at 5 s is silent, nothing happens at 11 s although
    the cooldown is over, up fires at 12 s.*

## Update and deletion

17. **Update.** An add command with the ID of a live rule replaces it, whatever the
    `Version`. The side, the spent `once` and the cooldown are forgotten, and the
    new definition is inserted under rules 9 to 12, so an insertion firing is
    possible. `fire_no` continues per slot. An update may not change the symbol: that
    takes a deletion and a new ID. A shard that gets an add for a live ID with a
    different symbol answers with an error and applies nothing of the command. One
    command never holds the same ID twice.
    *Example: a `once is_above` rule fired with `fire_no` 1; updated while the
    price is above the new level, it fires at once with `fire_no` 2.*
18. **Deletion** takes effect between two ticks: no later tick fires the rule.
    Firings already made are still delivered. The ack reports `n` or `SymbolN` as
    in rule 11, the last tick the rule could fire on. Deleting an unknown ID does
    nothing and is left out of the ack. IDs are never reused.
    *Example: deleted with `n` = 7: a firing on tick 7 is delivered, tick 8 is silent.*

## Numbering and order

19. **`fire_no`** counts the firings of a slot: 1, 2, 3, ... without gaps. Insertion
    firings count; suppressed and baseline-only events do not.
    *Example: two firings with a suppressed crossing between them are 1 and 2.*
20. **Order.** A slot fires at most once per tick; only an update can add an insertion
    firing with the same `n` after it. Firings of one slot are delivered
    in `fire_no` order, and firings of one symbol in the order of its ticks. The
    order of the firings of different rules within one tick, or within one add
    command, is **not guaranteed**. Neither is the order between symbols.
    *Example: a jump from 99 to 103 may deliver the rules at 100 and 101 in either
    order, but both before anything from the next tick of that symbol.*

## Delivery

Every firing gets one global sequence number `seq`, which is the SSE `id`. The
log of firings lives in memory: it and its ids do not survive a restart.

21. **A connection** receives the firings of its owner (of all owners without
    `?owner=`) in `seq` order from its start position, without duplicates or gaps,
    until it disconnects or gets a `resync`. Connections of one owner are
    independent: each receives everything.
    *Example: two tabs of owner u1 both receive every firing of u1.*
22. **With `Last-Event-ID: s`** the start position is right after `s`. This is
    exactly-once across reconnects, and `EventSource` does it by itself. If `s` is
    above the head, as after a restart, the client gets a `resync` (rule 25).
    An id from before a restart that is not above the new head cannot be recognised: the
    client continues after that number in the new log, without a `resync`, and misses the
    firings up to it.
    *Example: the connection broke after id 41: the next one starts with the
    owner's first firing with `seq` > 41.*
23. **Without it, `?owner=X`** starts at the owner's cursor: the highest position
    any `?owner=X` connection has flushed to its socket. The cursor is created
    at the head of the log before the owner's first rule takes effect, so firings
    between creating the rule and the first connection are delivered. An owner that
    never had a rule has no cursor yet: the stream starts at the current head. A
    stream without `?owner=` also starts there and is guaranteed only while it stays
    connected.
    *Example: a rule is created, fires twice, then its owner connects for the first
    time: both firings arrive.*
24. **Three weak cases without `Last-Event-ID`.** The first two give no duplicates
    but may lose the tail; the third may repeat firings:
    - several connections of one owner: the cursor follows the fastest, so a
      slower one that reconnects skips what it had not yet received;
    - a connection that breaks with flushed bytes still in the kernel's socket
      buffer: they count as delivered although the client never read them;
    - a connection that breaks during a write: the cursor has not moved, so frames
      of that write that did arrive are sent again.

    *Example: the connection breaks after 100 KiB of a 256 KiB write: the next one
    without `Last-Event-ID` starts with the first frame of that write.*
25. **`resync`.** Connected clients that keep accepting bytes hold the log: when it
    is full, the engine slows the feed down instead of losing firings. The firings are
    written in pieces of up to 256 KiB; a client that has not accepted a piece by the
    write deadline (5 s) counts as disconnected, and the connection is closed. A disconnected
    client holds the log only for a grace period, and not at all once the log is
    full. If the client's position has been evicted or is above the head, it gets
    `event: resync` with the current head and continues from there; the firings in
    between are lost to it. An expired grace period alone never causes a `resync`.
    *Example: a client returns after an hour and its position is still in the log:
    it gets everything.*
26. **`?lossy=1`** is a sampled stream for the demo page, with or without `?owner=`. It
    starts at the current head, whatever `Last-Event-ID` says, and sends the newest
    firings, up to about 200 per second. It has no guarantees, never holds the log,
    never gets a `resync` and does not move the owner's cursor.
    *Example: in a storm the page shows some firings and skips the rest.*

## Two series in one rule

27. **Pair.** The value of a pair rule is `diff`, a - b, or `ratio`, a / b, of two
    operands: a is the rule's series on its symbol, the **primary** one, and b is the
    pair's series on the **other** symbol, which may be the same. Neither symbol can be
    `*`. Each operand sees only the ticks of its own symbol, with the clock of that symbol.
    A tick of either symbol gives the pair a value if it gave one to an operand on that
    symbol and both operands have had one; the latest values count. There is no value if
    the result is not finite, as for a `ratio` with b = 0.
    Everything above applies to these values. The slot belongs to the primary symbol, also
    for `fire_no`. `now` is the later one of the two symbol clocks.
    *Example: `diff` of `sma(1)` and `sma(2)` of one symbol at L=0 on 10, 10, 12, 8 has
    the values 0, 1, -2 from the second tick on and fires down on the fourth.*
    *Example: `ratio` of AAPL and MSFT at L=2 on AAPL 90, MSFT 50, MSFT 40, AAPL 70: the
    baseline is 1.8, up fires on MSFT 40 and down on AAPL 70.*
28. **What a pair firing carries.** `n`, `price` and `tick_ts` are those of the tick that
    caused it. If that is a tick of the other symbol, the payload names it in
    `tick_symbol`; otherwise there is no such field. An insertion firing carries the latest
    tick of the primary symbol.
    *Example: in the second example above the first firing has the symbol AAPL, n=2,
    price 40 and `tick_symbol` MSFT.*
29. **Order of two symbols.** The ticks of two symbols are evaluated in their arrival order
    if both come over one connection. Over two connections their relative order is not
    defined: two runs of the same feed may fire differently.
30. **Life of a pair.** A pair that no live rule had before starts with the value that
    follows from the latest values of its operands, if both have one. If the shard of the
    primary symbol is not that of the other one, it gets the ticks of the other symbol only
    while a live pair rule there needs them and retains only the latest one. The first pair
    rule to need them starts as if the other symbol had never been seen, and the first tick
    that reaches the shard after the insertion is the first one to count, also for the two
    policies of rule 2.
    The acks of an add and of a deletion also report `other_n`, the same as `n` for the
    other symbol in that shard: no later tick of either symbol fires a deleted rule. An
    observer can predict only pairs that were added before the first tick of both symbols.
    *Example: AAPL is 100 and MSFT 90, in another shard, when `is_above` at L=5 is added on
    their `diff`. It fires on the next tick of MSFT, or at once in an engine with one shard.*
31. **Conditions.** Each condition in `all` is a series of the symbol that the slot is on,
    for a pair rule the primary one, with a level L and a side: `above` holds if the
    latest value of the series is >= L, `below` if it is < L. Without a value neither
    holds. At the moment the rule would fire, after the tick has reached all series of its
    symbol, every condition must hold; otherwise the firing **does not happen**: it has no
    `fire_no`, leaves a `once` unspent and starts no cooldown. Like a crossing inside a
    cooldown (rule 16) it is not remembered: a condition that comes to hold later fires
    nothing. The same goes for insertion firings.
    *Example: `once`, `crosses_up` at L=100 with the condition `sma(2)` `above` 99, on
    90, 100, 101, 95, 104: the crossing on the second tick is suppressed, as the mean is
    95; nothing happens on the third, where the mean is 100.5; the rule fires on the fifth,
    where it is 99.5, with `fire_no` 1.*
