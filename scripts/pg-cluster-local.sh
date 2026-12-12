#!/usr/bin/env bash
# Two-instance end-to-end test on Postgres: one postgres:17-alpine container (td-alerts-pg-cluster), the stub
# and two `td-alerts serve` processes (A and B) on one DATABASE_URL, with CLUSTER_REPLICAS=2, a 1s heartbeat
# and a 5s lease TTL. Steps:
#   1. the public evals (--save-state) against A;
#   2. rule propagation: a rule created through B is listed through A;
#   3. /eval/ticks sent to B answers like a run sent straight to the EVAL owner, and fires exactly one alert;
#   4. kill -9 A, wait TTL + 2 s, --after-restart against B;
#   5. no user has two alerts with the same (rule_id, symbol, triggered_at).
#   scripts/pg-cluster-local.sh
# Free local ports only (never 8090 or 10000). Env: TASK_REPO (default <main repo>/task-repo),
# TDALERTS_SAMPLES (default testdata/twelvedata). Logs land in var/pg-cluster-local/. Stub only.
set -euo pipefail

cd "$(dirname "$0")/.."
main_repo=$(dirname "$(git rev-parse --path-format=absolute --git-common-dir)")
task_repo="${TASK_REPO:-$main_repo/task-repo}"
samples="${TDALERTS_SAMPLES:-testdata/twelvedata}"
container=td-alerts-pg-cluster
logs=var/pg-cluster-local
lease_ttl=5
mkdir -p bin "$logs"
: >"$logs/serve-a.log"
: >"$logs/serve-b.log"

case "${1:-}" in
"") ;;
-h | --help)
	sed -n '2,12p' "$0"
	exit 0
	;;
*)
	echo "pg-cluster-local.sh: unknown argument: $1" >&2
	exit 2
	;;
esac

if [ ! -d "$samples" ]; then
	echo "pg-cluster-local.sh: $samples (the recorded samples) is missing; the stub needs it" >&2
	exit 1
fi
if docker container inspect "$container" >/dev/null 2>&1; then
	echo "pg-cluster-local.sh: a container named $container exists already; stop it first (docker stop $container)" >&2
	exit 1
fi

free_port() { python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])'; }

stub_pid=""
a_pid=""
b_pid=""
state=""
work=""
# Every step ends in || true: a stopped process has status 143 and the trap runs under set -e.
stop_pid() {
	if [ -n "$1" ]; then
		kill "$1" 2>/dev/null || true
		wait "$1" 2>/dev/null || true
	fi
}
cleanup() {
	stop_pid "$a_pid"
	stop_pid "$b_pid"
	stop_pid "$stub_pid"
	docker stop "$container" >/dev/null 2>&1 || true
	if [ -n "$state" ]; then rm -f "$state" || true; fi
	if [ -n "$work" ]; then rm -f "$work"/* 2>/dev/null || true; rmdir "$work" 2>/dev/null || true; fi
}
trap cleanup EXIT

go build -o bin/td-alerts ./cmd/td-alerts
go build -o bin/tdstub ./cmd/tdstub

echo "== postgres:17-alpine as $container"
pg_port=$(free_port)
docker run -d --rm --name "$container" -e POSTGRES_USER=tdalerts -e POSTGRES_PASSWORD=tdalerts \
	-e POSTGRES_DB=tdalerts -p "127.0.0.1:$pg_port:5432" postgres:17-alpine >/dev/null
for i in $(seq 1 60); do
	docker exec "$container" pg_isready -q -h 127.0.0.1 -U tdalerts -d tdalerts && break
	[ "$i" = 60 ] && {
		echo "pg-cluster-local.sh: Postgres did not become ready" >&2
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
export DB_PATH="$logs/unused.db"
export LOG_LEVEL=info
export CLUSTER_REPLICAS=2
export CLUSTER_HEARTBEAT=1s
export CLUSTER_LEASE_TTL=${lease_ttl}s

port_a=$(free_port)
port_b=$(free_port)
while [ "$port_b" = "$port_a" ]; do port_b=$(free_port); done
url_a="http://127.0.0.1:$port_a"
url_b="http://127.0.0.1:$port_b"

# start_server NAME PORT LOGFILE: starts serve in the background, sets <name>_pid and waits for /readyz.
start_server() {
	local name=$1 port=$2 log=$3 pid
	HTTP_ADDR="127.0.0.1:$port" INSTANCE_ID="$name" CLUSTER_ADVERTISE_URL="http://127.0.0.1:$port" \
		bin/td-alerts serve >>"$log" 2>&1 &
	pid=$!
	if [ "$name" = a ]; then a_pid=$pid; else b_pid=$pid; fi
	for _ in $(seq 1 60); do
		curl -fsS "http://127.0.0.1:$port/readyz" >/dev/null 2>&1 && return 0
		kill -0 "$pid" 2>/dev/null || break
		sleep 1
	done
	echo "pg-cluster-local.sh: serve $name did not become ready; see $log" >&2
	return 1
}

state=$(mktemp -t td-alerts-pgc-state)
work=$(mktemp -d -t td-alerts-pgc)
status=0
fail() {
	echo "FAIL: $*" >&2
	status=1
}

start_server a "$port_a" "$logs/serve-a.log"
start_server b "$port_b" "$logs/serve-b.log"
echo "== A=$url_a (pid $a_pid) B=$url_b (pid $b_pid) Postgres :$pg_port stub :$stub_port"

echo "== 1. evals (all sections) against A"
(cd "$task_repo/evals" && python3 run_evals.py --url "$url_a" --save-state "$state") || fail "evals against A"

tag=$(python3 -c 'import secrets; print(secrets.token_hex(3))')
prop_user="cluster-prop-$tag"
rule='{"name":"cluster propagation","symbols":["BTC/USD"],"condition":{"left":{"price":{}},"op":"gt","right":{"value":0}}}'

echo "== 2. rule propagation: create through B, read through A"
rule_id=$(curl -fsS -X POST -H 'Content-Type: application/json' -d "$rule" "$url_b/users/$prop_user/rules" |
	python3 -c 'import json,sys; print(json.load(sys.stdin)["rule_id"])') || rule_id=""
if [ -z "$rule_id" ]; then
	fail "create rule through B"
else
	seen=no
	for _ in $(seq 1 20); do
		if curl -fsS "$url_a/users/$prop_user/rules" |
			python3 -c 'import json,sys; sys.exit(0 if any(r["rule_id"]==sys.argv[1] for r in json.load(sys.stdin)["rules"]) else 1)' "$rule_id"; then
			seen=yes
			break
		fi
		sleep 0.5
	done
	[ "$seen" = yes ] && echo "ok: rule $rule_id seen through A" || fail "rule $rule_id created through B is not listed through A within 10 s"
fi

echo "== 3. /eval/ticks through B equals a run straight to the EVAL owner"
# The owner is the holder of the EVAL lease; before the cluster wiring there is no lease and A stands in.
owner=$(docker exec "$container" psql -tA -U tdalerts -d tdalerts \
	-c "SELECT owner FROM symbol_leases WHERE symbol='EVAL'" 2>/dev/null | tr -d '[:space:]' || true)
case "$owner" in
b) owner_url=$url_b ;;
*) owner_url=$url_a ;;
esac
echo "EVAL lease holder: ${owner:-none}; direct run goes to $owner_url"
eval_rule() { # name symbol
	printf '{"name":"%s","symbols":["%s"],"condition":{"left":{"price":{}},"op":"gt","right":{"value":0}}}' "$1" "$2"
}
eval_ticks() { # symbol
	local t
	t=$(python3 -c 'import datetime; print(datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%S.%f")[:-3]+"Z")')
	printf '{"ticks":[{"symbol":"%s","price":1.5,"timestamp":"%s"}]}' "$1" "$t"
}
eval_user_fwd="cluster-eval-fwd-$tag"
eval_user_dir="cluster-eval-dir-$tag"
curl -fsS -X POST -H 'Content-Type: application/json' -d "$(eval_rule fwd "EVAL:fwd$tag")" "$url_b/users/$eval_user_fwd/rules" >/dev/null || fail "create EVAL rule (forwarded)"
curl -fsS -X POST -H 'Content-Type: application/json' -d "$(eval_rule dir "EVAL:dir$tag")" "$url_b/users/$eval_user_dir/rules" >/dev/null || fail "create EVAL rule (direct)"
sleep 2 # let the rules reach the owner
code_fwd=$(curl -sS -o "$work/fwd.json" -w '%{http_code}' -X POST -H 'Content-Type: application/json' \
	-d "$(eval_ticks "EVAL:fwd$tag")" "$url_b/eval/ticks" || true)
code_dir=$(curl -sS -o "$work/dir.json" -w '%{http_code}' -X POST -H 'Content-Type: application/json' \
	-d "$(eval_ticks "EVAL:dir$tag")" "$owner_url/eval/ticks" || true)
echo "via B: $code_fwd $(cat "$work/fwd.json")   direct: $code_dir $(cat "$work/dir.json")"
if [ "$code_fwd" = 200 ] && [ "$code_fwd" = "$code_dir" ] && cmp -s "$work/fwd.json" "$work/dir.json"; then
	echo "ok: same status and body"
else
	fail "/eval/ticks via B differs from the direct run"
fi
sleep 1
for u in "$eval_user_fwd" "$eval_user_dir"; do
	n=$(curl -fsS "$url_a/users/$u/alerts" | python3 -c 'import json,sys; print(len(json.load(sys.stdin)["alerts"]))' || echo err)
	[ "$n" = 1 ] && echo "ok: $u has exactly 1 alert" || fail "$u has $n alerts, expected exactly 1"
done

echo "== 4. kill -9 A (pid $a_pid), wait TTL ${lease_ttl}s + 2 s, restart check against B"
kill -9 "$a_pid"
wait "$a_pid" 2>/dev/null || true
a_pid=""
sleep $((lease_ttl + 2))
(cd "$task_repo/evals" && python3 run_evals.py --url "$url_b" --after-restart "$state") || fail "--after-restart against B"

echo "== 5. duplicate check over every user the evals touched"
users=$(python3 - "$state" "$prop_user" "$eval_user_fwd" "$eval_user_dir" <<'PY'
import json, sys
u = json.load(open(sys.argv[1]))["user"]
print("\n".join([u, u + "-other"] + sys.argv[2:]))
PY
)
dups=0
for u in $users; do
	curl -fsS "$url_b/users/$u/alerts" >"$work/alerts.json" || {
		fail "list alerts of $u through B"
		continue
	}
	d=$(python3 - "$work/alerts.json" <<'PY'
import collections, json, sys
a = json.load(open(sys.argv[1]))["alerts"]
c = collections.Counter((x["rule_id"], x["symbol"], x["triggered_at"]) for x in a)
bad = {k: n for k, n in c.items() if n > 1}
for k, n in bad.items():
    print("  duplicate x%d: %s" % (n, k), file=sys.stderr)
print(len(bad))
PY
	)
	echo "$u: $(python3 -c 'import json,sys; print(len(json.load(open(sys.argv[1]))["alerts"]))' "$work/alerts.json") alerts, $d duplicated keys"
	dups=$((dups + d))
done
[ "$dups" = 0 ] || fail "$dups duplicated (rule_id, symbol, triggered_at) keys"

[ "$status" = 0 ] && echo "== PASS" || echo "== FAILED (logs in $logs/)"
exit "$status"
