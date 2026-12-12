#!/usr/bin/env bash
# Manages rules over HTTP. BASE_URL defaults to http://127.0.0.1:8080.
set -euo pipefail

base=${BASE_URL:-http://127.0.0.1:8080}

usage() {
  cat >&2 <<'EOF'
usage:
  rules.sh add OWNER SYMBOL MODE LEVEL [REARM] [COOLDOWN_MS]   rule on the last price, REARM defaults to every
  rules.sh post < rules.json                                   one rule or an array, any series
  rules.sh demo [OWNER]                                        two rules that soon fire on any moving feed
  rules.sh list [OWNER]
  rules.sh delete OWNER ID
EOF
  exit 2
}

post() {
  curl -sS --fail-with-body -H 'Content-Type: application/json' --data-binary @- "$base/rules"
}

case ${1:-} in
  add)
    [[ $# -ge 5 && $# -le 7 ]] || usage
    printf '{"owner":"%s","symbol":"%s","series":{"kind":"last"},"mode":"%s","level":%s,"rearm":"%s","cooldown_ms":%s}' \
      "$2" "$3" "$4" "$5" "${6:-every}" "${7:-0}" | post
    ;;
  post)
    [[ $# -eq 1 ]] || usage
    post
    ;;
  demo)
    [[ $# -le 2 ]] || usage
    post <<EOF
[{"owner":"${2:-demo}","symbol":"*","series":{"kind":"pct_change","window_ms":60000,"base":"first"},
  "mode":"crosses","level":0,"rearm":"cooldown","cooldown_ms":1000},
 {"owner":"${2:-demo}","symbol":"*","series":{"kind":"pct_change","window_ms":60000,"base":"min"},
  "mode":"is_above","level":0.5,"rearm":"every"}]
EOF
    ;;
  list)
    [[ $# -le 2 ]] || usage
    curl -sS --fail-with-body --get --data-urlencode "owner=${2:-}" "$base/rules"
    ;;
  delete)
    [[ $# -eq 3 ]] || usage
    curl -sS --fail-with-body --get -X DELETE --data-urlencode "owner=$2" "$base/rules/$3"
    ;;
  *) usage ;;
esac
