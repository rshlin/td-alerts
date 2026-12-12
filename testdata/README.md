# testdata

Responses recorded once from the real Twelve Data API (REST and WebSocket, plan pro),
2026-12-12 09:49-09:54 UTC. No API key is present in any file. The stub from task 1d reads
`testdata/twelvedata/` by flag. `twelvedata/index.json` lists every recorded REST request
(file, endpoint, params, timing, status, content type); the two `stream/*.ndjson` files are not in it.

## Directories (under `twelvedata/`)

- `catalog/`: `technical_indicators.json` (endpoint catalog).
- `daily/`: 1day time series and RSI/SMA (AAPL also ADX, ATR, BBANDS, EMA, MACD, ROC, STOCH) per symbol.
- `intraday/<symbol>/<interval>/`: time series and indicators (BBANDS, EMA, MACD, ROC, RSI, SMA) for BTC-USD and EUR-USD at 1min, 5min, 1h.
- `first_bars/`: the earliest bars of the series and indicators.
- `fundamentals/`: profile, statistics, earnings, financial statements and similar for AAPL, SPY, MSFT, BTC-USD.
- `news/`: press releases for AAPL, BTC-USD, MSFT, including paging and a past-the-end page.
- `errors/`: API error bodies; `unknown_endpoint.txt` is plain text (404 page), not JSON.
- `quirks/`: responses without a timezone parameter.
- `stream/`: WebSocket recordings (`ticks.ndjson`, `large_subscription.ndjson`, per-symbol bars).

## Trims applied to the raw recording (15 MB, 159 files)

- Removed `boundary/`, `catalog/forex_pairs.json`, `catalog/cryptocurrencies.json`, and the 5min and 1h directories for ETH-USD and GBP-USD.
- `stream/large_subscription.ndjson` cut to its first 20 lines.
- `news/**/*.json`: each press release `body` cut to its first 300 characters.
- BTC-USD and EUR-USD 5min and 1h: newest 2000 bars in `time_series.json`, newest 300 rows in each indicator file. 1min files are whole.
- `errors/unknown_endpoint.json` renamed to `.txt`; `index.json` updated and entries for removed files dropped.
- JSON files were re-serialised compactly (`index.json` keeps its indentation).

## Not in git

`testdata/twelvedata/` is ignored by git on the owner's decision: the samples stay on the machine that
recorded them. Tests that need them look for the directory in `TDALERTS_SAMPLES` (default
`testdata/twelvedata` from the module root) and are skipped with an explicit message when it is
absent. Git worktrees get it as a symlink to the main checkout.
