-- Times are INTEGER unix nanoseconds in UTC; JSON columns are TEXT.
-- Each previous step has one source: the stream's in symbol_state or rule_state.held,
-- daily's in daily_cursors, news' in news.

-- +goose Up
CREATE TABLE rules (
	id         TEXT    NOT NULL PRIMARY KEY,
	user_id    TEXT    NOT NULL,
	name       TEXT    NOT NULL,
	symbols    TEXT    NOT NULL, -- JSON array of strings
	condition  TEXT    NOT NULL, -- JSON
	class      TEXT    NOT NULL CHECK (class IN ('stream', 'daily')),
	created_at INTEGER NOT NULL
) STRICT;
CREATE INDEX rules_by_user ON rules (user_id, created_at);

-- State of a rule on one symbol; held is the frame kept during warm-up, NULL when none.
CREATE TABLE rule_state (
	rule_id   TEXT    NOT NULL REFERENCES rules (id) ON DELETE CASCADE,
	symbol    TEXT    NOT NULL,
	active    INTEGER NOT NULL CHECK (active IN (0, 1)),
	held      TEXT,
	PRIMARY KEY (rule_id, symbol)
) STRICT;

-- Alerts outlive their rule.
CREATE TABLE alerts (
	alert_id     TEXT    NOT NULL PRIMARY KEY,
	user_id      TEXT    NOT NULL,
	rule_id      TEXT    NOT NULL,
	symbol       TEXT    NOT NULL,
	triggered_at INTEGER NOT NULL,
	detected_at  INTEGER NOT NULL, -- truncated to microseconds, as the API prints it
	"values"     TEXT    NOT NULL -- JSON object operand key -> number
) STRICT;
-- Listing orders by (detected_at, alert_id): the id breaks ties.
CREATE INDEX alerts_by_user ON alerts (user_id, detected_at, alert_id);

-- Last tick of a symbol: the previous step of its stream rules.
CREATE TABLE symbol_state (
	symbol       TEXT    NOT NULL PRIMARY KEY,
	last_tick_ts INTEGER NOT NULL,
	last_price   REAL    NOT NULL
) STRICT;

-- Closed candles; start is the beginning of the interval.
CREATE TABLE bars (
	symbol   TEXT    NOT NULL,
	interval TEXT    NOT NULL,
	start    INTEGER NOT NULL,
	open     REAL    NOT NULL,
	high     REAL    NOT NULL,
	low      REAL    NOT NULL,
	close    REAL    NOT NULL,
	PRIMARY KEY (symbol, interval, start)
) STRICT, WITHOUT ROWID;

-- Date (YYYY-MM-DD) of the last daily candle checked for a rule on a symbol.
CREATE TABLE daily_cursors (
	rule_id     TEXT NOT NULL REFERENCES rules (id) ON DELETE CASCADE,
	symbol      TEXT NOT NULL,
	candle_date TEXT NOT NULL,
	PRIMARY KEY (rule_id, symbol)
) STRICT;

-- News ids seen for a rule on a symbol. baseline = 1: the id was in the initial
-- list. The row with the empty id and baseline = 1 marks the initial list as
-- fully taken, also when it was empty.
CREATE TABLE news (
	rule_id  TEXT    NOT NULL REFERENCES rules (id) ON DELETE CASCADE,
	symbol   TEXT    NOT NULL,
	id       TEXT    NOT NULL,
	baseline INTEGER NOT NULL CHECK (baseline IN (0, 1)),
	CHECK (id <> '' OR baseline = 1),
	PRIMARY KEY (rule_id, symbol, id)
) STRICT;

-- +goose Down
DROP TABLE news;
DROP TABLE daily_cursors;
DROP TABLE bars;
DROP TABLE symbol_state;
DROP TABLE alerts;
DROP TABLE rule_state;
DROP TABLE rules;
