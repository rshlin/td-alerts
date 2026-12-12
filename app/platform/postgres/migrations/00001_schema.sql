-- The schema of app/platform/sqlite/migrations/00001_schema.sql on Postgres.
-- Times are BIGINT unix nanoseconds in UTC; prices DOUBLE PRECISION; JSON columns TEXT.
-- Differences: rule_state.active and news.baseline are BOOLEAN (pgx does not encode
-- a Go bool into an integer), and rules.seq stands for SQLite's rowid as the
-- tie-break of ORDER BY created_at.

-- +goose Up
CREATE TABLE rules (
	id         TEXT   NOT NULL PRIMARY KEY,
	user_id    TEXT   NOT NULL,
	name       TEXT   NOT NULL,
	symbols    TEXT   NOT NULL, -- JSON array of strings
	condition  TEXT   NOT NULL, -- JSON
	class      TEXT   NOT NULL CHECK (class IN ('stream', 'daily')),
	created_at BIGINT NOT NULL,
	seq        BIGINT GENERATED ALWAYS AS IDENTITY
);
CREATE INDEX rules_by_user ON rules (user_id, created_at);

-- State of a rule on one symbol; held is the frame kept during warm-up, NULL when none.
CREATE TABLE rule_state (
	rule_id TEXT    NOT NULL REFERENCES rules (id) ON DELETE CASCADE,
	symbol  TEXT    NOT NULL,
	active  BOOLEAN NOT NULL,
	held    TEXT,
	PRIMARY KEY (rule_id, symbol)
);

-- Alerts outlive their rule.
CREATE TABLE alerts (
	alert_id     TEXT   COLLATE "C" NOT NULL PRIMARY KEY, -- bytewise, as SQLite orders it
	user_id      TEXT   NOT NULL,
	rule_id      TEXT   NOT NULL,
	symbol       TEXT   NOT NULL,
	triggered_at BIGINT NOT NULL,
	detected_at  BIGINT NOT NULL, -- truncated to microseconds, as the API prints it
	"values"     TEXT   NOT NULL  -- JSON object operand key -> number
);
-- Listing orders by (detected_at, alert_id): the id breaks ties.
CREATE INDEX alerts_by_user ON alerts (user_id, detected_at, alert_id);

-- Last tick of a symbol: the previous step of its stream rules.
CREATE TABLE symbol_state (
	symbol       TEXT             NOT NULL PRIMARY KEY,
	last_tick_ts BIGINT           NOT NULL,
	last_price   DOUBLE PRECISION NOT NULL
);

-- Closed candles; start is the beginning of the interval.
CREATE TABLE bars (
	symbol     TEXT             NOT NULL,
	"interval" TEXT             NOT NULL,
	start      BIGINT           NOT NULL,
	open       DOUBLE PRECISION NOT NULL,
	high       DOUBLE PRECISION NOT NULL,
	low        DOUBLE PRECISION NOT NULL,
	close      DOUBLE PRECISION NOT NULL,
	PRIMARY KEY (symbol, "interval", start)
);

-- Date (YYYY-MM-DD) of the last daily candle checked for a rule on a symbol.
CREATE TABLE daily_cursors (
	rule_id     TEXT NOT NULL REFERENCES rules (id) ON DELETE CASCADE,
	symbol      TEXT NOT NULL,
	candle_date TEXT NOT NULL,
	PRIMARY KEY (rule_id, symbol)
);

-- News ids seen for a rule on a symbol. baseline: the id was in the initial list.
-- The row with the empty id and baseline marks the initial list as fully taken,
-- also when it was empty.
CREATE TABLE news (
	rule_id  TEXT    NOT NULL REFERENCES rules (id) ON DELETE CASCADE,
	symbol   TEXT    NOT NULL,
	id       TEXT    NOT NULL,
	baseline BOOLEAN NOT NULL,
	CHECK (id <> '' OR baseline),
	PRIMARY KEY (rule_id, symbol, id)
);

-- +goose Down
DROP TABLE news;
DROP TABLE daily_cursors;
DROP TABLE bars;
DROP TABLE symbol_state;
DROP TABLE alerts;
DROP TABLE rule_state;
DROP TABLE rules;
