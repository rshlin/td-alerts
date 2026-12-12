# 0003. SQLite in WAL mode, one process, with a scaling path

Status: accepted

State lives in one SQLite file (ncruces/go-sqlite3, no cgo; goose migrations embedded in the binary).

- One writer connection, a small read-only pool; WAL with `synchronous=normal`, a busy timeout and
  foreign keys on.
- A tick step (alerts, rule state, last tick, bars) is one transaction, so a crash leaves a consistent
  prefix of the stream and alerts become visible only after they are committed.
- Rules are the unit of work for daily and news; symbols are the unit for the stream.

Scaling path: the store sits behind ports, so several processes and Postgres change the repositories
and the wiring, not the services. Stream work shards by symbol, daily and news by rule. Nothing for this
is built now.
