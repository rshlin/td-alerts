# td-alerts

Go alert engine for the Twelve Data hackathon task.

Run `make check` to generate, format-check, lint and test.

(Full README is written in task 7b.)

## Run

```sh
scripts/run.sh --stub     # development and evals: also starts cmd/tdstub, serves on 127.0.0.1:10000
ws-secret run twelvedata/api-key -- scripts/run.sh   # real Twelve Data; the env is kept across restarts
```

`scripts/run.sh` builds `bin/td-alerts` and restarts `serve` 1 s after any exit; `var/td-alerts.pid` holds the
server's PID (the `kill -9` target), not `run.sh`'s. Defaults: `HTTP_ADDR=127.0.0.1:10000`, `DB_PATH=var/td-alerts.db`, `LOG_LEVEL=info`;
all are overridable by env. Public URL (run once by the operator): `tailscale funnel --bg 10000`.
