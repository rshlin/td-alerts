#!/usr/bin/env bash
# End-to-end test on Postgres: start postgres:17-alpine in Docker (container td-alerts-pg), the stub and
# `td-alerts serve` with DATABASE_URL, run the organisers' evals (all sections, --save-state), kill -9 the
# server, start it again on the same database and run the restart check (--after-restart).
#   scripts/pg-local.sh
# Free local ports only (never 8090 or 10000). Env: TASK_REPO (default <main repo>/task-repo),
# TDALERTS_SAMPLES (default testdata/twelvedata). Logs land in var/pg-local/.
set -euo pipefail

cd "$(dirname "$0")/.."
main_repo=$(dirname "$(git rev-parse --path-format=absolute --git-common-dir)")
task_repo="${TASK_REPO:-$main_repo/task-repo}"
samples="${TDALERTS_SAMPLES:-testdata/twelvedata}"
container=td-alerts-pg
logs=var/pg-local
mkdir -p bin "$logs"
: >"$logs/serve.log"

case "${1:-}" in
"") ;;
-h | --help)
	sed -n '2,7p' "$0"
	exit 0
	;;
*)
	echo "pg-local.sh: unknown argument: $1" >&2
	exit 2
	;;
esac

if [ ! -d "$samples" ]; then
	echo "pg-local.sh: $samples (the recorded samples) is missing; the stub needs it" >&2
	exit 1
fi
if docker container inspect "$container" >/dev/null 2>&1; then
	echo "pg-local.sh: a container named $container exists already; stop it first (docker stop $container)" >&2
	exit 1
fi

free_port() { python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])'; }

stub_pid=""
server_pid=""
state=""
# The trap runs under set -e: every step ends in || true, or a stopped server's status 143 would exit
# the script before the container is stopped.
cleanup() {
	if [ -n "$server_pid" ]; then kill "$server_pid" 2>/dev/null || true; wait "$server_pid" 2>/dev/null || true; fi
	if [ -n "$stub_pid" ]; then kill "$stub_pid" 2>/dev/null || true; wait "$stub_pid" 2>/dev/null || true; fi
	docker stop "$container" >/dev/null 2>&1 || true
	if [ -n "$state" ]; then rm -f "$state" || true; fi
}
trap cleanup EXIT

go build -o bin/td-alerts ./cmd/td-alerts
go build -o bin/tdstub ./cmd/tdstub

echo "== postgres:17-alpine as $container"
pg_port=$(free_port)
docker run -d --rm --name "$container" -e POSTGRES_USER=tdalerts -e POSTGRES_PASSWORD=tdalerts \
	-e POSTGRES_DB=tdalerts -p "127.0.0.1:$pg_port:5432" postgres:17-alpine >/dev/null
# Over TCP: the init phase listens on the Unix socket only, so a TCP answer means the real server is up.
for i in $(seq 1 60); do
	docker exec "$container" pg_isready -q -h 127.0.0.1 -U tdalerts -d tdalerts && break
	[ "$i" = 60 ] && {
		echo "pg-local.sh: Postgres did not become ready" >&2
		exit 1
	}
	sleep 1
done
export DATABASE_URL="postgres://tdalerts:tdalerts@127.0.0.1:$pg_port/tdalerts?sslmode=disable"

stub_port=$(free_port)
bin/tdstub -addr "127.0.0.1:$stub_port" -data "$samples" >"$logs/stub.log" 2>&1 &
stub_pid=$!
export TWELVEDATA_REST_URL="http://127.0.0.1:$stub_port"
export TWELVEDATA_WS_URL="ws://127.0.0.1:$stub_port/v1/quotes/price"
export TWELVEDATA_API_KEY=stub
port=$(free_port)
export HTTP_ADDR="127.0.0.1:$port"
# DB_PATH points at a file that must never appear: with DATABASE_URL set, SQLite is not opened.
export DB_PATH="$logs/unused.db"
export LOG_LEVEL=info

# start_server starts serve in the background and waits for /readyz.
start_server() {
	bin/td-alerts serve >>"$logs/serve.log" 2>&1 &
	server_pid=$!
	for _ in $(seq 1 60); do
		curl -fsS "http://127.0.0.1:$port/readyz" >/dev/null 2>&1 && return 0
		kill -0 "$server_pid" 2>/dev/null || break
		sleep 1
	done
	echo "pg-local.sh: serve did not become ready; see $logs/serve.log" >&2
	return 1
}

state=$(mktemp -t td-alerts-pg-state)
status=0
start_server
echo "== evals (all sections) on http://127.0.0.1:$port, Postgres on :$pg_port"
(cd "$task_repo/evals" && python3 run_evals.py --url "http://127.0.0.1:$port" --save-state "$state") || status=1

echo "== kill -9 serve (pid $server_pid)"
kill -9 "$server_pid"
wait "$server_pid" 2>/dev/null || true
server_pid=""

start_server
echo "== restart check on http://127.0.0.1:$port"
(cd "$task_repo/evals" && python3 run_evals.py --url "http://127.0.0.1:$port" --after-restart "$state") || status=1
if [ -e "$DB_PATH" ]; then
	echo "pg-local.sh: $DB_PATH exists: serve opened SQLite instead of Postgres" >&2
	status=1
fi
exit "$status"
