#!/usr/bin/env bash
# Build and run td-alerts in a restart loop.
#   scripts/run.sh [--stub]      STUB=1 is the same as --stub
# Every setting is an env var (HTTP_ADDR, DB_PATH, LOG_LEVEL, TWELVEDATA_*); the environment is
# inherited by every restart, so start this once inside `ws-secret run twelvedata/api-key -- ...`.
# --stub also starts cmd/tdstub on a free local port and points the Twelve Data URLs at it.
set -u

cd "$(dirname "$0")/.."
mkdir -p bin var

stub="${STUB:-0}"
for arg in "$@"; do
	case "$arg" in
	--stub) stub=1 ;;
	-h | --help)
		sed -n '2,6p' "$0"
		exit 0
		;;
	*)
		echo "run.sh: unknown argument: $arg" >&2
		exit 2
		;;
	esac
done

export HTTP_ADDR="${HTTP_ADDR:-127.0.0.1:10000}"
export DB_PATH="${DB_PATH:-var/td-alerts.db}"
export LOG_LEVEL="${LOG_LEVEL:-info}"

server_pid=""
stub_pid=""
stopping=0

stop_all() {
	stopping=1
	[ -n "$server_pid" ] && kill "$server_pid" 2>/dev/null
	[ -n "$stub_pid" ] && kill "$stub_pid" 2>/dev/null
	return 0
}

# bail_if_stopping leaves at once when a signal arrived during setup.
bail_if_stopping() {
	if [ "$stopping" = 1 ]; then
		stop_all
		[ -n "$stub_pid" ] && wait "$stub_pid" 2>/dev/null
		rm -f var/td-alerts.pid
		exit 0
	fi
}

# check_stub stops everything when the stub died, as the server would run against nothing.
check_stub() {
	[ -z "$stub_pid" ] && return 0
	if ! kill -0 "$stub_pid" 2>/dev/null; then
		echo "run.sh: stub died" >&2
		stop_all
		exit 1
	fi
}
trap stop_all INT TERM

go build -o bin/td-alerts ./cmd/td-alerts || exit 1

if [ "$stub" = 1 ]; then
	go build -o bin/tdstub ./cmd/tdstub || exit 1
	port=$(python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])') || exit 1
	bin/tdstub -addr "127.0.0.1:$port" -data "${TDALERTS_SAMPLES:-testdata/twelvedata}" &
	stub_pid=$!
	bail_if_stopping
	export TWELVEDATA_REST_URL="http://127.0.0.1:$port"
	export TWELVEDATA_WS_URL="ws://127.0.0.1:$port/v1/quotes/price"
	export TWELVEDATA_API_KEY=stub
	echo "run.sh: stub pid $stub_pid on 127.0.0.1:$port" >&2
	sleep 1
	bail_if_stopping
	check_stub
fi
bail_if_stopping

while [ "$stopping" = 0 ]; do
	check_stub
	bin/td-alerts serve &
	server_pid=$!
	bail_if_stopping
	echo "$server_pid" >var/td-alerts.pid
	wait "$server_pid"
	status=$?
	# A trapped signal interrupts the first wait; wait again for the server to finish stopping.
	[ "$stopping" = 1 ] && wait "$server_pid" 2>/dev/null
	server_pid=""
	[ "$stopping" = 1 ] && break
	echo "run.sh: td-alerts exited with status $status; restarting in 1s" >&2
	sleep 1
done
if [ -n "$stub_pid" ]; then
	kill "$stub_pid" 2>/dev/null
	wait "$stub_pid" 2>/dev/null
fi
rm -f var/td-alerts.pid
exit 0
