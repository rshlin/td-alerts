# Use cases

One card per scenario td-alerts serves. Screens, design tasks and end-to-end checks name a card by id
(`UC4`) and never restate it; a change of who, a step, a variant or what is out of scope is an edit here.

**Format.** The booking workspace's use-case card, with one field renamed: its "Business kinds" is "Rule
kinds" here (stream, daily, news). `→ state-key` marks a step that shows a screen; each key appears once in this file.
Cards without a screen (API, operator) have no arrows. `(a reading)` marks our interpretation, not a
stated requirement. `Agreed: proposed` stays until the owner agrees the card.

**Sources.** The task is `task-repo/README.md` ("README", local clone); the contract is
[api/openapi.yaml](../api/openapi.yaml); decisions are in [adr/](adr/). The task design and the triage register
(C-numbers) are local notes, `docs/superpowers/specs/2026-12-12-td-alerts-task-{design,triage}.md`. Cards describe
the intended product. The engine runs rules on the stream, on daily candles and on news, and serves no pages: the UI
(level 9) is outside its scope by the owner's decision. Cards UC1 to UC4 and UC6 to UC10 are met by [web/](../web/README.md),
a separate page over the engine's API, except groups inside a group in the form (UC3, 1a), the search of other indicators and
of fundamentals (UC4, 1a and step 2), browser notifications (UC8, 1a) and Replace (UC9, step 2). UC5 (news) is met in part:
news alerts and news rules made over the API are shown, but the form has no News. UC11 (Replace) has only the mockups
in [design/](../design/README.md).

**Screens.** The desk is one page with two panels, alerts and rules. `desk` is `alerts-list` and `rules-list` together,
with the rows UC7 and UC9 describe: one frame, not three. An alert's detail, a rule's page and the rule form open over
the desk, and closing them returns to it. The design target is a desktop window; a narrow one stacks the panels, alerts
first. The look follows the Twelve Data account (sidebar, bordered cells, symbol search, notifications panel); Mobbin
is used only for what the account does not have.

**First set**, what a UI built in a few hours must have: `desk-enter`, `desk` (with `rule-created` and `rule-deleted` as
its variations), `desk-loading`, `desk-empty`, `alerts-empty`, `desk-offline`, `desk-stale`, `rule-new`,
`rule-new-filled` (with the note `rule-symbol-unlisted`), `rule-new-error`, `rule-create-failed`, `rule-group`,
`rule-indicator`, `rule-daily`, `rule-fundamental`, `alert-live`, `alert-detail`, `rule-detail` (with the note
`backtest-unavailable`), `backtest-running`, `backtest-result`, `backtest-empty`, `backtest-failed`,
`rule-delete-confirm`. The first build leaves out the News condition and Replace; the other states come after it.

| Who | Cards | README levels |
|---|---|---|
| Trader, in the UI | UC1 to UC11 | 1, 2, 4, 6, 8, 9 |
| AI agent or script, over the API | UC12, UC13 | the API for agents; 1 to 8 |
| Evaluator, over the API | UC14 | eval ticks; 4 |
| Operator | UC15, UC16 | 3, 5, 7 |

## Trader

### UC1 · Open my alert desk

- **Who:** a trader in a browser. Nobody else is affected: rules and alerts are kept per user id.
- **Rule kinds:** all.
- **Situation and goal:** When I sit down to trade, I want to open my own rules and alerts, so I can see at
  once what fired and what is being watched.
- **Trigger:** the trader opens the public URL.
- **Main path:**
  1. (a reading) On the first visit the page asks for a user id, and says plainly that it is a name, not a
     password: anyone who knows it sees the same desk → `desk-enter`.
  2. The desk opens: the latest alerts first, the rules beside them, the user id, one main action,
     New rule → `desk`.
  3. (a reading) The browser remembers the id; the next visit starts at step 2.
- **Variants:**
  - 2a. Until the first answer comes: loading, never an empty list → `desk-loading`.
  - 2b. No rules and no alerts: the desk says what a rule is in one line and offers New rule and two examples, the
    README's EUR/USD breakout with RSI and "AAPL RSI 14 on `1day` below 30"; an example opens the form filled
    (`rule-new-filled`). It shows the id with Switch, in case it was mistyped → `desk-empty`.
  - 2c. No rules, but past alerts: the alerts panel stays, the rules panel offers New rule → `rules-empty`.
  - 2d. The engine does not answer: the desk says so and keeps trying; it never shows "no alerts"
    instead → `desk-offline`.
  - 3a. The trader switches to another id: step 1 again. Not drawn here.
- **Not in this use case:** passwords, sign-up and roles (the API is public by the task); sharing a desk.
- **Checks:**
  - Given a first visit, when the page opens, then it asks for a user id and says it is not protected.
  - Given a user with rules and alerts, when the desk opens, then both show without a further click.
  - Given the page is loaded and the engine does not answer, when the desk opens, then it says the engine is
    unreachable, not that nothing fired.
- **Rests on:** README "Engine API", level 9; openapi `UserID`; Open question O1.
- **Agreed:** 12 Dec 2026

### UC2 · Be told when a price crosses my level

- **Who:** a trader watching a pair or coin intraday.
- **Rule kinds:** stream, price only.
- **Situation and goal:** When EUR/USD nears a level I care about, I want to leave a watch on it, so I can
  look away and still act on the crossing.
- **Trigger:** New rule on the desk.
- **Main path:**
  1. The rule form opens on the commonest rule: symbols, price, crosses above, a number. There is no choice of
     rule kind up front: each condition starts with what to watch (Price, Indicator, Fundamental, News), and the form
     says what follows from it, checked on every tick or once per daily candle → `rule-new`.
  2. The trader picks EUR/USD from a short built-in list, or types a symbol, and enters 1.085. The form repeats the
     rule as a sentence, "EUR/USD price crosses above 1.085, checked on every tick". A name is optional; without one
     the sentence stands in for it → `rule-new-filled`.
  3. They create it. It appears in the rules panel, marked as new, with Backtest next to it when the rule can be
     tested (UC6) → `rule-created`.
  4. The price goes from 1.085 or below to above it: one alert (UC7, UC8). It can fire again only after a
     tick on which the condition is false.
- **Variants:**
  - 2a. Several symbols: one rule, each symbol watched and fired on its own. Not drawn here.
  - 2b. `is above` or `is below` instead of a crossing: the form always adds "if this is already true, it fires on the
    next tick". It cannot know the current price: the API has none. Not drawn here.
  - 2c. (a reading) The symbol is not in the built-in list: the form says that it was not checked and that a
    misspelt symbol never fires; the rule can still be created (O2) → `rule-symbol-unlisted`.
  - 3a. The engine refuses the rule: its reason shows at the field its path names; nothing is
    lost → `rule-new-error`.
  - 3b. No answer to the create request: entries are kept; the desk reads the rules first, and shows the rule if it
    is there or offers to try again, so there are never two → `rule-create-failed`.
  - 4a. The market is closed (a stock on Saturday): no tick, so no alert. The rule waits.
- **Not in this use case:** orders or position sizes; email, SMS and push (the engine only records alerts);
  price in a percentage, which is `roc` (UC3).
- **Checks:**
  - Given the form, when a symbol and a number are the only things entered, then the rule can be created.
  - Given a filled form, when the trader reads it, then one sentence states symbols, condition and how often it
    is checked.
  - Given a refused rule, when the form shows the reason, then it stands at the field to fix and the other
    entries are kept.
- **Rests on:** README "Rule", levels 2 and 9; openapi `createRule`, `Operator`; O2.
- **Agreed:** 12 Dec 2026

### UC3 · Alert only when several conditions agree

- **Who:** a trader with an intraday setup, for example a breakout confirmed by RSI.
- **Rule kinds:** stream, with price and indicators on `1min`, `5min` or `1h`.
- **Situation and goal:** When a crossing alone gives too many false signals, I want to require a second
  condition, so I can be interrupted only by setups I would trade.
- **Trigger:** Add condition in the rule form (`rule-new-filled`).
- **Main path:**
  1. The form holds two conditions joined by "all of these" → `rule-group`.
  2. In the second one the trader picks RSI, 14, `5min`, is below, 40. Only the six indicators the stream
     supports are offered: SMA, EMA, RSI, MACD, Bollinger Bands, ROC → `rule-indicator`.
  3. They create the rule. It fires on the tick where the whole condition becomes true.
- **Variants:**
  - 1a. "Any of these", and one level of groups inside the first → `rule-nested`.
  - 1b. A rule nested deeper, made over the API: the UI shows its whole tree but does not edit it. Not drawn here.
  - 2a. An indicator with several lines (MACD, Bollinger Bands): the trader picks the line; the first one,
    `macd` or `upper_band`, is preselected → `rule-indicator-line`.
  - 2b. An indicator on the right side, such as price crosses above SMA 20: the same picker. Not drawn here.
  - 2c. They pick a `1day` indicator, a fundamental or news next to an indicator on `1min`, `5min` or `1h`: the form
    says that one rule cannot hold both (the engine answers 400) and offers to change the interval or remove one of
    them. It does not offer two rules: for "all of these" each would fire alone → `rule-mixed`.
  - 2d. The same next to conditions on price only: allowed. The rule becomes daily, and at that moment the form says
    what UC4, step 1 says (`rule-daily`).
  - 2e. Two crossings under "all of these": the form says that both must happen on the same tick, and suggests is
    above or is below for one of them. Not drawn here.
  - 3a. The indicator still lacks candles or is warming up: that comparison cannot make the rule fire.
- **Not in this use case:** drawing on a chart; `not` and arithmetic between operands (no such operators);
  volume indicators on the stream.
- **Checks:**
  - Given two conditions, when the rule is read, then it is clear whether all or any of them must hold.
  - Given a MACD condition, when the trader has not picked a line, then the form shows that `macd` is used.
  - Given an RSI on `5min` and a P/E condition, when the form shows them, then it explains why they cannot be one rule
    before anything is sent; given a price and a P/E condition, then it accepts them as a daily rule.
  - (engine check) Given the same candles, when the engine's indicator is compared with the API's, then they differ by
    at most 0.5%.
- **Rests on:** README "Rule", level 4; openapi `Condition`, `Indicator`, `Interval`; `app/condition/parse.go`
  (`classify`); ADR 0006 (Q11, Q12), 0007, 0008.
- **Agreed:** 12 Dec 2026

### UC4 · Watch stocks on daily candles and fundamentals

- **Who:** a trader who decides once a day, on stocks, funds, forex or crypto.
- **Rule kinds:** daily: `1day` indicators and fundamentals (`field`).
- **Situation and goal:** When I hunt for oversold but cheap stocks, I want to describe that once for a list of
  symbols, so I can stop screening them by hand every evening.
- **Trigger:** New rule (`rule-new`), then Indicator on `1day` or Fundamental as what to watch.
- **Main path:**
  1. The trader lists AAPL, MSFT and NVDA and sets RSI 14 on `1day` below 30. The form says: checked once per
     closed daily candle; price means that day's close → `rule-daily`.
  2. They add a fundamental, trailing P/E below 25, found by name in a short list of common
     ones → `rule-fundamental`.
  3. They create the rule. The engine checks the latest closed candle at once, then each new one.
  4. A symbol for which the condition becomes true gives one alert, dated by its candle.
- **Variants:**
  - 1a. Another indicator: on `1day` any in the Twelve Data catalogue, the six of UC3 first, the rest behind a
    search. Not drawn here.
  - 2a. A field not in the list: the trader types its path, such as `income_statement.income_statement.1.sales`,
    and the form says that a path that does not exist is not an error, the comparison is just never
    true → `rule-field-path`.
  - 2b. "Latest earnings surprise above 5%" (`earnings.earnings.0.surprise_prc`). The form says what it does: it fires
    when the latest surprise goes above 5%, at once if the last report already is, and not again for the next
    report if that one is above 5% too (O6) → `rule-earnings`.
  - 3a. The condition already holds on the latest closed candle: one alert comes right after creation.
  - 3b. Today's candle is still open: it is not used.
  - 3c. Data cannot be loaded now: the candle is checked later, neither skipped nor counted as false.
  - 4a. The symbol has no such field (earnings of an ETF): the comparison is false.
- **Not in this use case:** intraday conditions in the same rule (UC3, 2c); the value a fundamental had on
  a past day; a message for every earnings report (O6).
- **Checks:**
  - Given a daily rule, when its form or row is read, then it says it is checked on closed daily candles.
  - Given the fundamentals list, when the trader searches "P/E", then they find it without knowing its path.
  - Given a typed path, when the form shows it, then it warns that a missing path never fires.
  - Given an earnings rule, when the trader reads it, then it says "earnings surprise", not a path, and that it does
    not report every release.
  - (engine check) Given a daily alert, when its values are compared with the API, then prices are from the last
    trading day and
    fundamentals no older than one day.
- **Rests on:** README "Data", "Rule", levels 1, 6, 7, 8; openapi `FieldOperand`; triage register C3 (both forms of a
  `statistics` path are accepted) and C4 (a rule already true fires once on creation); ADR 0006 (C1); O6.
- **Agreed:** 12 Dec 2026

### UC5 · Hear about fresh company news

- **Who:** a trader holding a few stocks.
- **Rule kinds:** news (a daily rule).
- **Situation and goal:** When a company I hold publishes something, I want to know that it did and what it is, so I
  can read it before I decide to keep the position.
- **Trigger:** New rule (`rule-new`), then News as what to watch.
- **Main path:**
  1. The trader picks a symbol and "has fresh news". The form says what counts: a press release in English
     that was not yet available when the rule was created → `rule-news`.
  2. They create it. Releases that already exist are taken as seen.
  3. A new release gives one alert for that symbol, with its title and link (UC7, 3a); a second release gives a
     second alert. (a reading) `triggered_at` is when the release was published, `detected_at` when the engine saw it.
- **Variants:**
  - 1a. A forex or crypto symbol: the form says that press releases come from companies, so the rule may never fire.
    Not drawn here.
  - 1b. Recent releases too: the trader sets how many hours back count (`max_age_hours`). Not drawn here.
  - 1c. News and another daily condition under "all of these": a release fires only if the rest holds. Under "any of
    these": only if the rest does not already hold. Not drawn here.
  - 3a. One release covers two symbols of the rule: one alert per symbol.
  - 3b. The engine restarts: a release that already fired does not fire again.
- **Not in this use case:** the text of the release; sentiment; other languages; earnings figures (UC4, 2b).
- **Checks:**
  - Given a news rule, when its form is read, then it says what counts as fresh.
  - (engine check) Given two new releases, when both have come, then there are two alerts, each with its own title.
- **Rests on:** README level 8; openapi `NewsCondition`, `Values`; triage register C6 (what is fresh) and C10 (one alert
  per symbol); O3.
- **Agreed:** 12 Dec 2026

### UC6 · See what a rule would have caught last month

- **Who:** a trader who does not trust a new rule yet.
- **Rule kinds:** daily, and stream rules on price only (counted on daily closes). Not rules with an intraday
  indicator, and not rules on news only.
- **Situation and goal:** When I have just written a rule, I want to see when it would have fired, so I can tell a
  useful rule from a noisy or dead one.
- **Trigger:** Backtest on an existing rule (the API tests only saved rules, O4).
- **Main path:**
  1. The rule's page shows its condition and the backtest of the last 30 trading days, running → `backtest-running`.
  2. The result: how many times it would have fired, and each time by symbol, date and
     values → `backtest-result`.
  3. The trader keeps the rule, deletes it (UC10) or replaces it (UC11).
- **Variants:**
  - 1a. Another window, 1 to 365 trading days. Not drawn here.
  - 1b. The rule uses an intraday indicator, or only news: no Backtest action; the page says why. News
    counts as false in a backtest, so a rule that needs it ("all of these") is treated the same way. Under "any of
    these" a line on the result says that news was not counted → `backtest-unavailable`.
  - 2a. Nothing fired: the page says so and names the causes that look the same: the condition already held before
    the window, so it never became true in it, or the symbol is unknown (O2) → `backtest-empty`.
  - 2b. The rule is price only: a line on the result of step 2 says that live it is checked on ticks, so it can fire
    more often.
  - 2c. The rule uses a fundamental: a line on the result says that today's value was used for every day. A rule on
    fundamentals only cannot change within the window, so instead of "nothing fired" the page says that a backtest
    tells nothing about it.
  - 2d. Market data is unavailable (503): the page says so and offers to try again, never "nothing
    fired" → `backtest-failed`.
- **Not in this use case:** profit and loss; comparing rules; news, which a backtest never fires.
- **Checks:**
  - Given a result, when the trader looks at it, then the count and the latest dates are readable without scrolling.
  - Given a rule with a fundamental, when its result shows, then it says the value is today's.
  - Given a failed request, when the page shows it, then it cannot be mistaken for an empty result.
- **Rests on:** README "Data", "Engine API", level 1; openapi `backtestRule`; O2, O4.
- **Agreed:** 12 Dec 2026

### UC7 · Understand what fired and why

- **Who:** a trader coming back to the desk.
- **Rule kinds:** all.
- **Situation and goal:** When I return after an hour away, I want to see what fired while I was gone and on which
  numbers, so I can decide what still deserves action.
- **Trigger:** the trader opens the desk (UC1).
- **Main path:**
  1. The alerts panel, newest detected first: symbol, the rule's name, the time it triggered, in local time with the
     zone
     shown. It holds the latest ones, with Show more for the rest → `alerts-list`.
  2. (a reading) Those not seen yet in this browser are marked as new; an alert stops being new once the desk has had
     focus for a few seconds.
  3. The trader opens one: the rule as a sentence, the value of each operand when it fired or "no value", the time it
     triggered (for a live tick the moment it arrived, for a daily rule the candle) and the time the engine detected
     it → `alert-detail`.
- **Variants:**
  - 1a. They narrow the list to one symbol or rule → `alerts-filtered`.
  - 1b. Nothing has fired yet: the list says how many rules are being watched → `alerts-empty`.
  - 1c. The alert is from a daily candle: it shows the candle's date, not a clock time.
  - 1d. The rule was deleted: its alerts stay; the row says "deleted rule" unless this browser still knows the
    name (O5). Its detail has the values and times, and no sentence → `alert-deleted-rule`.
  - 3a. The alert is for news: "New press release", the symbol, the time it was published, and the release's title as
    a link (O3) → `alert-detail-news`.
- **Not in this use case:** marking alerts as done or deleting them (no such call); a price chart.
- **Checks:**
  - Given an alert, when its details show, then each operand has a name a trader uses ("RSI 14, 5 min"), not the
    engine's key, and values that are not operands of the rule (the feed's
    minute, `received_at`) are not listed as operands.
  - Given one firing, when the list shows, then there is exactly one row for it.
  - Given a delayed alert, when its details show, then trigger and detection times are told apart.
- **Rests on:** README "Rule", "Response formats"; openapi `Alert`; ADR 0009 (Q9); O3, O5.
- **Agreed:** 12 Dec 2026

### UC8 · Catch an alert while I work

- **Who:** a trader with the desk open in a tab or on a second monitor.
- **Rule kinds:** all; it matters most for stream rules.
- **Situation and goal:** When I am busy on another screen, I want the desk to catch my eye as soon as a rule
  fires, so I can act while the move is still on.
- **Trigger:** a rule fires while the desk is open.
- **Main path:**
  1. Without a reload the new alert appears on top, highlighted, and the tab's title shows how many are
     unread → `alert-live`.
  2. The desk gets the trader's focus for a few seconds: the highlight fades and the count clears, by the rule of
     UC7, step 2.
- **Variants:**
  - 1a. (a reading) Browser notifications, only after the trader turns them on from the desk: one for each
    alert. If the browser refuses, the switch stays off and says why → `notifications-on`.
  - 1b. Many alerts at once: they are grouped with a count, not stacked over the page → `alert-burst`.
  - 1c. The connection drops: the desk says it is not live and since when; once it is back, the missed alerts
    appear, each once → `desk-stale`.
  - 1d. The engine answers, but its price feed is down (`/readyz` answers 503 and names the feed): the desk says
    that prices are not arriving and intraday rules cannot fire → `desk-feed-down`.
- **Not in this use case:** delivery with the desk closed; sounds by default; a push channel from the engine: the
  desk asks `/alerts?since=` again every second or two, from a Web Worker, because browsers slow down the timers of a
  hidden tab.
- **Checks:**
  - Given an open desk, when a rule fires, then the alert is visible within a few seconds without a reload; in a
    tab hidden for ten minutes, its title changes as fast.
  - Given a lost connection, when the trader looks at the desk, then they can tell it is not live.
- **Rests on:** README "exactly once", level 9; openapi `listAlerts`, `getReadyz`; UC13 for the polling
  rule; O7.
- **Agreed:** 12 Dec 2026

### UC9 · See what is being watched

- **Who:** a trader with more than a handful of rules.
- **Rule kinds:** all.
- **Situation and goal:** When I have made rules over several days, I want one list of what is watched, so I can
  spot gaps, duplicates and rules that never fire.
- **Trigger:** the rules panel of the desk.
- **Main path:**
  1. Every rule in a row: name, symbols, the condition as a sentence, intraday or daily, when it last fired and
     how many times → `rules-list`.
  2. The trader opens one: the full condition, its alerts, Backtest, Replace, Delete → `rule-detail`.
- **Variants:**
  - 1a. A rule without a name: its sentence stands in for it. Not drawn here.
  - 1b. A rule that never fired says "Not fired yet"; one with many symbols shows the first few and "+N". Not drawn
    here.
  - 1c. They search by symbol or name → `rules-search`.
- **Not in this use case:** pausing a rule (no such call); whether a condition is true right now, and whether a
  symbol gets data (the API does not say, O2).
- **Checks:**
  - Given ten rules, when the list shows, then each one can be told apart without opening it.
  - Given a nested condition, when its row shows, then the sentence stays readable and the full tree is one
    click away.
- **Rests on:** README level 9; openapi `listRules`, `listAlerts`; O2.
- **Agreed:** 12 Dec 2026

### UC10 · Stop watching

- **Who:** a trader whose idea is over.
- **Rule kinds:** all.
- **Situation and goal:** When a setup no longer interests me, I want to remove its rule, so I can stop being
  interrupted by it.
- **Trigger:** Delete on a rule (`rule-detail`) or on its row.
- **Main path:**
  1. The desk names the rule and says that its past alerts stay → `rule-delete-confirm`.
  2. The trader confirms. The rule leaves the list and fires no more → `rule-deleted`.
- **Variants:**
  - 2a. It was already deleted elsewhere (404): the same result as step 2, not an error.
  - 2b. No answer: the desk reads the rules again. If the rule is still there, it says that it was not deleted and
    offers to try again; if the rules cannot be read either, it says that it does not know yet → `rule-delete-failed`.
- **Not in this use case:** undo (a new rule would have a new id and a new state); deleting alerts.
- **Checks:**
  - Given the confirmation, when the trader reads it, then it names the rule and says the alerts stay.
  - Given a deleted rule, when the alerts are opened, then its past alerts are still there.
- **Rests on:** README "Engine API"; openapi `deleteRule`; triage register C7 (alerts outlive their rule).
- **Agreed:** 12 Dec 2026

### UC11 · Move a level

- **Who:** a trader whose level or threshold is out of date.
- **Rule kinds:** all.
- **Situation and goal:** When the market has moved on, I want to change one number in a rule, so I can keep
  watching without writing it again.
- **Trigger:** Replace on a rule (`rule-detail`).
- **Main path:**
  1. The form opens filled with the rule. It says that saving makes a new rule and removes the old one, whose
     alerts stay under it; the new rule's count starts from zero → `rule-replace`.
  2. The trader changes 1.085 to 1.092 and saves. The desk creates the new rule first and only then deletes the
     old one → `rule-replaced`.
- **Variants:**
  - 1a. The rule is nested deeper than the form can hold (UC3, 1b): Replace is not offered, and the page says why. Not
    drawn here.
  - 2a. The new rule is refused: the old one is untouched and keeps watching; the form behaves as in UC2, 3a. With no
    answer, as in UC2, 3b; if the new rule turns out to be there, the desk goes on to delete the old one.
  - 2b. Created, but the old one could not be deleted: the desk shows both and offers to delete the old
    one → `rule-replace-partial`.
  - 2c. The new condition is already true: it fires once as any new rule does.
- **Not in this use case:** editing in place with the same id, history and state (no such call); versions.
- **Checks:**
  - Given the form, when it opens, then every field holds the old rule's value.
  - Given a refused change, when the trader goes back to the list, then the old rule is still there.
- **Rests on:** README "Engine API" (create and delete only), level 9; openapi `createRule`, `deleteRule`.
- **Agreed:** 12 Dec 2026

## AI agent or script

### UC12 · Write a valid rule from the spec alone

- **Who:** an AI agent acting for a trader. The trader is affected: the rule is created under their id.
- **Rule kinds:** all.
- **Situation and goal:** When my trader says "tell me if Apple gets oversold", I want to turn that into a rule and
  correct my own mistakes, so I can finish without asking a person how the API works.
- **Trigger:** the agent reads `GET /openapi.json`.
- **Main path:**
  1. The spec gives it the endpoints and the rule schema, with operators, intervals and examples.
  2. It sends `POST /users/{user_id}/rules` and gets `201 {"rule_id"}`.
  3. It runs the backtest and tells the trader when the rule would have fired.
- **Variants:**
  - 2a. The rule is invalid: `400 {"error": "condition.all[1].right: missing"}`, the path and the reason.
    Nothing is created. The agent fixes it and sends it again.
  - 2b. The request times out with no answer: creating is not idempotent, so the agent lists the rules before it
    sends again.
  - 3a. `503`: market data is unavailable for now; the agent tries later and does not report "never fired".
  - 3b. The rule uses an intraday indicator: the backtest answers 400. The rule itself is valid; it cannot be tested on
    the past.
- **Not in this use case:** plain-language rules parsed by the engine; API keys and quotas; an MCP server.
- **Checks:**
  - Given a rule with one mistake in its symbols or condition, when it is posted, then the 400 names its path, and
    fixing only that gives 201.
  - Given any error answer, when it is parsed, then it is `{"error": "<reason>"}`, also for an unknown URL, a wrong
    method and a body that is too large.
  - Given a condition the spec rejects, when it is posted, then the engine rejects it too; what only the engine can
    reject (an unknown indicator, a parameter out of range, a mixed rule) also gets a 400 with its path.
- **Rests on:** README "AI agents will use this API too"; openapi; ADR 0002;
  `app/condition/contract_test.go`.
- **Agreed:** 12 Dec 2026

### UC13 · Collect each new alert once

- **Who:** a script or an agent that passes alerts on, and the UI itself (UC8).
- **Rule kinds:** all.
- **Situation and goal:** When I forward alerts to my trader's chat, I want to fetch only what is new, so I can pass
  on each alert exactly once, also after my own restart.
- **Trigger:** the script's timer.
- **Main path:**
  1. It calls `GET /users/{user_id}/alerts` with `since` set 10 seconds before the newest `detected_at` it has seen.
  2. It gets the alerts from that moment on, oldest first, some of them again.
  3. It skips every `alert_id` it already has, forwards the rest, and saves the newest `detected_at` and the ids of
     the overlap.
- **Variants:**
  - 1a. First run: no `since`, the whole history.
  - 1b. A malformed `since`: 400 with the reason.
  - 2a. Two alerts are saved in another order than they were detected: the overlap catches the late one. Without it
    the alert could be missed: `detected_at` is set before the save, and stream, daily and news save on their own (O7).
  - 2b. The engine was restarted in between: the same alerts with the same ids, no copies.
- **Not in this use case:** webhooks, WebSocket or SSE from the engine; paging; acknowledging an alert.
- **Checks:**
  - Given `since` equal to an alert's `detected_at` as the API printed it, when alerts are listed, then that alert
    is in the answer.
  - Given two users, when one lists alerts, then the other's never appear.
- **Rests on:** README "Response formats"; openapi `listAlerts`; `app/stream/service/engine.go`
  (`DetectedAt`); O7.
- **Agreed:** 12 Dec 2026

## Evaluator

### UC14 · Check the engine on ticks I choose

- **Who:** the organisers' script, or a developer with a reference answer.
- **Rule kinds:** stream, on `EVAL:` symbols only.
- **Situation and goal:** When I need to know that the engine is exactly right, I want to feed it my own ticks and
  compare its alerts, so I can judge it without waiting for the market.
- **Trigger:** a rule on `EVAL:A` exists, created as in UC12.
- **Main path:**
  1. The script posts ticks in time order to `POST /eval/ticks`, with no token.
  2. The engine runs them through the same path as live ticks: candles, indicators, rules, alerts.
  3. `200 {"accepted": N}` comes only once the alerts are saved; the script reads `/alerts` right away.
  4. `triggered_at` equals the timestamp of the tick that fired.
- **Variants:**
  - 1a. A tick out of order, a symbol without `EVAL:`, or a bad price: 400 naming `ticks[3]`, and no tick of the
    request is applied.
  - 1b. Two ticks with the same timestamp: both are accepted, in the order sent.
  - 1c. The rule is created between two requests: its first tick is compared with the symbol's previous one, and its
    indicators use the candles already built.
  - 2a. An interval without ticks: no candle for it.
  - 2b. An indicator without enough candles: comparisons with it are false; there is no warm-up from the API.
  - 3a. `kill -9` after the 200: the rules, their state and the last tick are still there (UC15).
- **Not in this use case:** `EVAL:` symbols in daily rules (400) or in a backtest (skipped); live prices.
- **Checks:**
  - Given ticks 1.0849 then 1.0852 and a rule "crosses above 1.085", when they are posted, then `/alerts` has
    exactly one alert, triggered at the second tick.
  - Given a request whose last tick is out of order, when it is refused, then posting the same ticks without it
    gives the same alerts as if the first request had never been sent.
- **Rests on:** README "Eval ticks"; openapi `evalTicks`; ADR 0006 (Q8, Q11).
- **Agreed:** 12 Dec 2026

## Operator

### UC15 · Restart without losing or repeating an alert

- **Who:** the operator. Every trader is affected: they must not notice.
- **Rule kinds:** all.
- **Situation and goal:** When the process dies or I deploy, I want it to carry on from where it was, so I can
  restart at any moment without warning the traders.
- **Trigger:** `kill -9`, a crash or a deploy.
- **Main path:**
  1. `scripts/run.sh` starts the process again a second after it exits.
  2. The engine loads rules, their state, the last ticks and the candles from SQLite, and answers the API.
  3. It reconnects to the stream, and prices flow again within 30 s.
  4. It fills the candles missed while it was down; until then the indicators they feed can neither fire
     a rule nor make it ready to fire again.
- **Variants:**
  - 2a. A condition was true before the restart and still is: no second alert.
  - 3a. Twelve Data still holds the old connection's symbols: the engine keeps asking until they are free.
  - 4a. A crossing happened while it was down: at most one alert, at the tick on which the result became known.
  - 4b. A second `kill -9` during the fill: the same result as one.
  - 4c. A daily candle closed while it was down: it is checked after the start, once.
- **Not in this use case:** several processes or machines (ADR 0003); ticks missed while down, which are not replayed.
- **Checks:**
  - Given alerts and rules, when the process is killed and starts again, then both lists are the same.
  - Given a rule whose condition stays true over the restart, when ticks resume, then no alert is added.
  - Given a restart, when 30 s have passed, then a price rule on BTC/USD can fire again.
- **Rests on:** README level 3; ADR 0003; task design, the sections on semantics (point 4) and on the live feed and
  warm-up.
- **Agreed:** 12 Dec 2026

### UC16 · Know that the engine keeps up

- **Who:** the operator, with hundreds of users and thousands of rules on one Twelve Data key.
- **Rule kinds:** all.
- **Situation and goal:** When traders rely on the engine all day, I want to see whether it is late, blind or out of
  credits, so I can act before they miss an alert.
- **Trigger:** a monitor's check, or a trader's complaint.
- **Main path:**
  1. `GET /healthz` says the process is alive; `GET /readyz` says the database and the feed are.
  2. `GET /metrics` shows the alert delay, ticks, reconnections, age of data, credits and symbols waiting for a slot.
  3. A failed API request is traced in the logs by its `X-Request-ID`.
- **Variants:**
  - 1a. The feed is down: `/readyz` answers 503 and names it; the API still serves rules and alerts.
  - 2a. The minute's credits are spent (429): requests wait for the next minute; a backtest goes before warm-up,
    warm-up before daily checks and news.
  - 2b. More than 500 symbols are wanted, the stream's limit: the rest wait, forex and crypto first in line; their
    rules are accepted but not live (O2).
- **Not in this use case:** a screen in the UI; alerting the operator; raising the limits.
- **Checks:**
  - Given the feed is cut, when `/readyz` is called, then it answers 503 and the reason names the feed.
  - Given thousands of daily symbols, when they are checked, then no minute spends more credits than its budget.
  - Given a load of thousands of rules, when ticks flow, then the delay from a tick's receipt to its saved alert
    stays under 1 s, memory stays bounded, and a tick checks only the rules of its own symbol.
- **Rests on:** README "Data", levels 5 and 7; [architecture.md](architecture.md), "Observability"; ADR 0009 (Q9).
- **Agreed:** 12 Dec 2026

## Open questions

Each is the owner's. Until it is answered, the card follows the default. The owner agreed the cards on 12 Dec 2026
with these defaults; a decided row says so.

| Id | Question | Default in the cards | Cards |
|---|---|---|---|
| O1 | A user id is not protected. Is an unprotected name on the first screen acceptable for the demo? | yes, and the page says so | UC1 |
| O2 | The engine accepts an unknown symbol or one waiting for a stream slot, and the rule silently never fires. Should the API say so? | the API stays as it is; the UI warns in general words | UC2, UC6, UC9, UC16 |
| O3 | An alert's `values` hold only numbers in the code, so a news alert cannot name its release. Add the title and link? | **decided, yes** (12 Dec 2026): `title`, `url` (when the API gives one), `news_id` | UC5, UC7 |
| O4 | A backtest needs a saved rule, which may fire meanwhile. Add a backtest of an unsaved rule? | no; create, test, then keep or delete | UC6 |
| O5 | An alert of a deleted rule has only `rule_id`. Keep the rule's name on the alert? | no; "deleted rule", or the name if the browser remembers it | UC7 |
| O6 | A rule on the latest earnings surprise stays silent when two reports in a row pass the threshold. Add "a new report came out" as a condition? | no; the form says how the rule behaves | UC4 |
| O7 | `detected_at` is set before an alert is saved, so a poller using the exact last time can miss one. Set it inside the save, in order? | **decided, yes** (12 Dec 2026): the engine sets it inside the save, in order; clients still overlap by 10 s | UC8, UC13 |
