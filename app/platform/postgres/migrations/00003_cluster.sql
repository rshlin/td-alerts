-- Membership and symbol leases of app/cluster: several instances on one database.
-- Times are BIGINT unix nanoseconds of the database clock (clock_timestamp()), never an
-- instance's clock. symbol is a lease key: a symbol, or EVAL for every EVAL: symbol.

-- +goose Up
CREATE TABLE members (
	id            TEXT   NOT NULL PRIMARY KEY,
	advertise_url TEXT   NOT NULL,
	heartbeat_at  BIGINT NOT NULL
);

CREATE TABLE symbol_leases (
	symbol     TEXT   NOT NULL PRIMARY KEY,
	owner      TEXT   NOT NULL,
	expires_at BIGINT NOT NULL
);
CREATE INDEX symbol_leases_by_owner ON symbol_leases (owner);

-- +goose Down
DROP TABLE symbol_leases;
DROP TABLE members;
