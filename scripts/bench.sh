#!/usr/bin/env bash
# Repeats a row of docs/bench.md: cmd/flood in a process of its own sends the feed over
# WebSocket to the engine in cmd/bench, which checks every alert.
#
#   scripts/bench.sh ROW RATE [bench flag...]      RATE in ticks per second, 0 = unlimited
#
# SECONDS_LONG=8 sets the length of a run, TICKS its size if RATE is 0. The settings of the
# engine come from the environment. BENCH and FLOOD name other binaries than those built here.
set -euo pipefail
cd "$(dirname "$0")/.."

row=${1:?row} rate=${2:?rate}
shift 2

flood=(-symbols 100) bench=(-rules 10000) unlimited=8000000
case $row in
  ws100) ;;
  skew) flood=(-symbols 100 -skew 0.9) bench=(-rules 100000) unlimited=300000 ;;
  storm) bench=(-rules 10000 -storm) unlimited=6000000 ;;
  few) flood=(-symbols 8) bench=(-rules 1000) ;;
  few-heavy) flood=(-symbols 8) bench=(-rules 100000) unlimited=3000000 ;;
  few-connections) flood=(-symbols 8 -connections 8) bench=(-rules 1000) unlimited=16000000 ;;
  many) flood=(-symbols 5000) bench=(-rules 10000) ;;
  quiet) bench=(-rules 10000 -reachable 0.01) ;;
  connections) flood=(-symbols 100 -connections 8) ;;
  clients) bench=(-rules 10000 -clients 50) ;;
  mixed) bench=(-rules 10000 -pairs 100 -wildcard 10 -reconnects 10) ;;
  *) echo "unknown row $row" >&2; exit 2 ;;
esac

seconds=${SECONDS_LONG:-8}
ticks=${TICKS:-$unlimited}
if [[ $rate -gt 0 ]]; then ticks=$((rate * seconds)); fi
port=${PORT:-19100}
if curl -s "http://127.0.0.1:$port/params" >/dev/null; then
  echo "port $port is in use: another run would disturb this one, and share its flood" >&2
  exit 1
fi

if [[ -z ${BENCH:-} ]]; then go build -o bin/bench ./cmd/bench; BENCH=bin/bench; fi
if [[ -z ${FLOOD:-} ]]; then go build -o bin/flood ./cmd/flood; FLOOD=bin/flood; fi

echo "load before: $(sysctl -n vm.loadavg 2>/dev/null || cat /proc/loadavg)" >&2
GOMAXPROCS=3 "$FLOOD" -addr "127.0.0.1:$port" -runs 0 -ticks "$ticks" -rate "$rate" "${flood[@]}" >/dev/null 2>&1 &
pid=$!
trap 'kill $pid' EXIT
until curl -sf "http://127.0.0.1:$port/params" >/dev/null; do
  kill -0 $pid
  sleep 0.05
done
GOMAXPROCS=${GOMAXPROCS:-8} "$BENCH" -flood-url "http://127.0.0.1:$port" "${bench[@]}" "$@"
