#!/usr/bin/env bash
# Network checks for a deployed release: one line per check (PASS, FAIL or SKIP), exit 1 on any FAIL.
#   scripts/k8s-netcheck.sh --kubeconfig <path> --context <ctx> [--namespace td-alerts]
#       [--release td-alerts] [--url https://public-url] [--expect-enforced] [--image curlimages/curl:8.11.1]
#       [--edge-url https://host[:port] [--edge-http-url http://host[:port]] [--edge-resolve ADDR] [--insecure]]
# --edge-url checks the HTTPS edge (edge.enabled): GET /healthz over https and over http (default: the
# same host on port 80) -> 200. --insecure (curl -k) for edge.tls=internal; --edge-resolve pins the
# host to ADDR (curl --resolve), e.g. 127.0.0.1 through a port-forward.
# Two throwaway pods, deleted on exit even after a failure:
#   client  no NetworkPolicy applies to it: an outside client of the engine; listens on 443 as an
#           in-cluster (RFC1918) HTTPS target the engine must not reach.
#   probe   carries the labels the chart's NetworkPolicy selects (not the Service's), so it gets the
#           engine's policy without becoming a Service endpoint.
# The negative checks print SKIP when none of them is blocked (a CNI that does not enforce
# NetworkPolicy, e.g. an old kindnet); --expect-enforced turns that into FAIL (use it on DOKS).
# Nothing calls the Twelve Data API with a key: the HTTPS check is a HEAD of https://api.twelvedata.com/.
set -uo pipefail

kubeconfig="" context="" namespace=td-alerts release=td-alerts url="" expect_enforced=0
edge_url="" edge_http_url="" edge_resolve="" insecure=0
image=curlimages/curl:8.11.1
while [ $# -gt 0 ]; do
	case "$1" in
	--kubeconfig) kubeconfig=$2; shift 2 ;;
	--context) context=$2; shift 2 ;;
	--namespace) namespace=$2; shift 2 ;;
	--release) release=$2; shift 2 ;;
	--url) url=${2%/}; shift 2 ;;
	--image) image=$2; shift 2 ;;
	--expect-enforced) expect_enforced=1; shift ;;
	--edge-url) edge_url=${2%/}; shift 2 ;;
	--edge-http-url) edge_http_url=${2%/}; shift 2 ;;
	--edge-resolve) edge_resolve=$2; shift 2 ;;
	--insecure) insecure=1; shift ;;
	-h | --help) sed -n '2,16p' "$0"; exit 0 ;;
	*) echo "k8s-netcheck.sh: unknown argument: $1" >&2; exit 2 ;;
	esac
done
if [ -z "$kubeconfig" ] || [ -z "$context" ]; then
	echo "k8s-netcheck.sh: --kubeconfig and --context are required (the default kubeconfig is never used)" >&2
	exit 2
fi

k() { kubectl --kubeconfig "$kubeconfig" --context "$context" -n "$namespace" "$@"; }

fails=0
pass() { echo "PASS  $*"; }
fail() { echo "FAIL  $*"; fails=$((fails + 1)); }

suffix="$(date +%s)-$$"
client="netcheck-client-$suffix"
probe="netcheck-probe-$suffix"
cleanup() { k delete pod "$client" "$probe" --ignore-not-found --wait=false >/dev/null 2>&1; }
trap cleanup EXIT
trap 'exit 130' INT TERM

pod="$release-0"
svc="$release"

# a. the engine pod and its volume
# One field per call: a missing field (no Ready condition or IP yet) is then empty, never a shifted word.
field() { k get pod "$pod" -o jsonpath="$1" 2>/dev/null || true; }
ready=$(field '{.status.conditions[?(@.type=="Ready")].status}')
restarts=$(field '{.status.containerStatuses[0].restartCount}')
pod_ip=$(field '{.status.podIP}')
if [ "${ready:-}" = True ]; then pass "a pod $pod Ready"; else fail "a pod $pod Ready (got '${ready:-missing}')"; fi
if [ "${restarts:-}" = 0 ]; then pass "a pod $pod restarts 0"; else fail "a pod $pod restarts 0 (got '${restarts:-missing}')"; fi
phase=$(k get pvc "data-$pod" -o jsonpath='{.status.phase}' 2>/dev/null)
if [ "$phase" = Bound ]; then pass "a pvc data-$pod Bound"; else fail "a pvc data-$pod Bound (got '${phase:-missing}')"; fi

# b. the Service's only ready endpoint is the pod on 10000
endpoints=$(k get endpointslices -l "kubernetes.io/service-name=$svc" -o jsonpath='{range .items[*]}{range .endpoints[?(@.conditions.ready==true)]}{.addresses[0]}{"\n"}{end}{end}' 2>/dev/null | sort -u | xargs)
ports=$(k get endpointslices -l "kubernetes.io/service-name=$svc" -o jsonpath='{.items[*].ports[*].port}' 2>/dev/null | tr ' ' '\n' | sort -u | xargs)
if [ -n "${pod_ip:-}" ] && [ "$endpoints" = "$pod_ip" ] && [ "$ports" = 10000 ]; then
	pass "b service $svc endpoint $pod_ip:10000"
else
	fail "b service $svc endpoint $pod_ip:10000 (got addresses '$endpoints' ports '$ports')"
fi
svc_port=$(k get svc "$svc" -o jsonpath='{.spec.ports[?(@.name=="http")].port}' 2>/dev/null)

# The throwaway pods. They sleep; every check is a kubectl exec, so its exit code is the result.
k apply -f - >/dev/null <<EOF || fail "throwaway pods created"
apiVersion: v1
kind: Pod
metadata:
  name: $client
  labels: {app.kubernetes.io/instance: $release, app.kubernetes.io/component: netcheck-client}
spec:
  restartPolicy: Never
  automountServiceAccountToken: false
  terminationGracePeriodSeconds: 0
  securityContext:
    runAsNonRoot: true
    runAsUser: 100
    sysctls: [{name: net.ipv4.ip_unprivileged_port_start, value: "0"}]
  containers:
    - name: c
      image: $image
      command: [sh, -c, "nc -lk -p 443 -e true & exec sleep 300"]
      securityContext: {allowPrivilegeEscalation: false, capabilities: {drop: [ALL]}}
---
apiVersion: v1
kind: Pod
metadata:
  name: $probe
  labels: {app.kubernetes.io/instance: $release, td-alerts/netpol: engine, app.kubernetes.io/component: netcheck-probe}
spec:
  restartPolicy: Never
  automountServiceAccountToken: false
  terminationGracePeriodSeconds: 0
  securityContext: {runAsNonRoot: true, runAsUser: 100}
  containers:
    - name: c
      image: $image
      command: [sh, -c, "nc -lk -p 10000 -e true & nc -lk -p 8080 -e true & exec sleep 300"]
      securityContext: {allowPrivilegeEscalation: false, capabilities: {drop: [ALL]}}
EOF
if ! k wait --for=condition=Ready "pod/$client" "pod/$probe" --timeout=30s >/dev/null; then
	fail "throwaway pods Ready within 30s"
	k get pod "$client" "$probe" -o wide
	k get events --field-selector "involvedObject.name=$client" -o custom-columns=REASON:.reason,MESSAGE:.message | tail -n 3
	k get events --field-selector "involvedObject.name=$probe" -o custom-columns=REASON:.reason,MESSAGE:.message | tail -n 3
	exit 1
fi
client_ip=$(k get pod "$client" -o jsonpath='{.status.podIP}')
probe_ip=$(k get pod "$probe" -o jsonpath='{.status.podIP}')
in_client() { k exec "$client" -- "$@" >/dev/null 2>&1; }
in_probe() { k exec "$probe" -- "$@" >/dev/null 2>&1; }

# c. an outside client reaches the engine through the Service
base="http://$svc.$namespace.svc:${svc_port:-80}"
for path in /healthz /readyz; do
	code=$(k exec "$client" -- curl -s -o /dev/null -w '%{http_code}' --max-time 5 "$base$path" 2>/dev/null)
	if [ "$code" = 200 ]; then pass "c client GET $base$path 200"; else fail "c client GET $base$path 200 (got '$code')"; fi
done
echo "      /readyz: $(k exec "$client" -- curl -s --max-time 5 "$base/readyz" 2>/dev/null)"
if in_client nc -z -w 3 "$probe_ip" 10000; then pass "c client -> engine-policy pod :10000 allowed"; else fail "c client -> engine-policy pod :10000 allowed"; fi

# d. what the engine may reach: DNS, the Twelve Data hosts on 443, the stub when deployed
for host in api.twelvedata.com ws.twelvedata.com; do
	if k exec "$probe" -- nslookup "$host" 2>/dev/null | grep -q '^Name:'; then pass "d DNS $host"; else fail "d DNS $host"; fi
done
if in_probe nc -z -w 3 ws.twelvedata.com 443; then pass "d TCP ws.twelvedata.com:443"; else fail "d TCP ws.twelvedata.com:443"; fi
if in_probe curl -sS -I -o /dev/null --connect-timeout 3 --max-time 8 https://api.twelvedata.com/; then
	pass "d TLS https://api.twelvedata.com/ (HEAD, no key)"
else
	fail "d TLS https://api.twelvedata.com/ (HEAD, no key)"
fi
if k get svc "$release-stub" >/dev/null 2>&1; then
	if in_probe nc -z -w 3 "$release-stub" 8099; then pass "d stub $release-stub:8099"; else fail "d stub $release-stub:8099"; fi
fi

# e. what the policy must block. Each target is known to listen (checked from a pod the policy does not
# restrict, or from inside the target itself).
policies=$(k get networkpolicy -l "app.kubernetes.io/instance=$release" -o name 2>/dev/null | xargs)
if [ -n "$policies" ]; then
	pass "e NetworkPolicy of release $release present ($policies)"
else
	fail "e NetworkPolicy of release $release present (networkPolicy.enabled=false?)"
fi
negatives=() # "label|pod|host|port"
if in_client nc -z -w 3 "$client_ip" 443; then
	negatives+=("egress to an RFC1918 address on 443 ($client_ip:443)|$probe|$client_ip|443")
else
	fail "e baseline: client listener $client_ip:443 is up"
fi
if in_client nc -z -w 3 kube-dns.kube-system.svc 9153; then
	negatives+=("egress to a cluster port other than DNS (kube-dns:9153)|$probe|kube-dns.kube-system.svc|9153")
else
	echo "SKIP  e egress to kube-dns:9153 (not reachable from the client either)"
fi
if in_probe nc -z -w 3 127.0.0.1 8080; then
	negatives+=("ingress on a port other than 10000 ($probe_ip:8080)|$client|$probe_ip|8080")
else
	fail "e baseline: probe listener :8080 is up"
fi
blocked=() leaked=()
for n in "${negatives[@]+"${negatives[@]}"}"; do
	IFS='|' read -r label from host port <<<"$n"
	if k exec "$from" -- nc -z -w 3 "$host" "$port" >/dev/null 2>&1; then leaked+=("$label"); else blocked+=("$label"); fi
done
for label in "${blocked[@]+"${blocked[@]}"}"; do pass "e blocked: $label"; done
for label in "${leaked[@]+"${leaked[@]}"}"; do
	if [ ${#blocked[@]} -eq 0 ] && [ "$expect_enforced" = 0 ]; then
		echo "SKIP  e not blocked: $label (CNI does not enforce NetworkPolicy)"
	else
		fail "e blocked: $label"
	fi
done

# f. the public URL, from here
if [ -n "$url" ]; then
	for path in /healthz /readyz; do
		code=$(curl -s -o /dev/null -w '%{http_code}' --max-time 10 "$url$path")
		if [ "$code" = 200 ]; then pass "f GET $url$path 200"; else fail "f GET $url$path 200 (got '$code')"; fi
	done
	body=$(curl -s -w '\n%{http_code} %{content_type}' --max-time 10 "$url/users/netcheck/rules")
	status=$(tail -n1 <<<"$body")
	case "$status" in
	"200 application/json"*) pass "f GET $url/users/netcheck/rules 200 JSON" ;;
	*) fail "f GET $url/users/netcheck/rules 200 JSON (got '$status')" ;;
	esac
fi

# g. the HTTPS edge, from here: https and plain http both reach the engine
if [ -n "$edge_url" ]; then
	case "$edge_url" in
	https://*) ;;
	*) echo "k8s-netcheck.sh: --edge-url must start with https://" >&2; exit 2 ;;
	esac
	edge_hostport=${edge_url#https://}
	edge_host=${edge_hostport%%:*}
	[ -n "$edge_http_url" ] || edge_http_url="http://$edge_host"
	edge_get() { # url -> http status
		local u=$1 hp port opts=(-s -o /dev/null -w '%{http_code}' --max-time 10)
		[ "$insecure" = 1 ] && opts+=(-k)
		if [ -n "$edge_resolve" ]; then
			hp=${u#*://}
			hp=${hp%%/*}
			case "$hp" in
			*:*) port=${hp##*:} ;;
			*) case "$u" in https://*) port=443 ;; *) port=80 ;; esac ;;
			esac
			opts+=(--resolve "$edge_host:$port:$edge_resolve")
		fi
		curl "${opts[@]}" "$u"
	}
	for u in "$edge_url/healthz" "$edge_http_url/healthz"; do
		code=$(edge_get "$u")
		if [ "$code" = 200 ]; then pass "g edge GET $u 200"; else fail "g edge GET $u 200 (got '$code')"; fi
	done
fi

if [ "$fails" -gt 0 ]; then
	echo "netcheck: $fails FAIL"
	exit 1
fi
echo "netcheck: all passed"
