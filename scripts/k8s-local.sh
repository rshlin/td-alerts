#!/usr/bin/env bash
# Local Kubernetes test on kind: build both images, install the chart with the in-cluster stub, run the
# organisers' evals through a port-forward, force-delete the pod (the kill -9 analogue), wait for it to
# come back and run the restart check.
#   scripts/k8s-local.sh          build, install, evals, forced restart, restart check
#   scripts/k8s-local.sh --install  build and install only (a short cycle for scripts/k8s-netcheck.sh)
#   scripts/k8s-local.sh --down   uninstall the release and delete its PVC (the cluster stays)
# Every kubectl/helm call names the kind kubeconfig and context explicitly; ~/.kube/config is never used.
# Env: KIND_SUBNET (default 172.30.77.0/24, the Docker network td-alerts-kind), KIND_KUBECONFIG (default <main repo>/var/kind/kubeconfig), TASK_REPO (default <main repo>/task-repo).
set -euo pipefail

cd "$(dirname "$0")/.."
# The main checkout (also from a worktree): the kubeconfig and task-repo live there.
main_repo=$(dirname "$(git rev-parse --path-format=absolute --git-common-dir)")
cluster=td-alerts
context="kind-$cluster"
release=td-alerts
namespace=td-alerts
kubeconfig="${KIND_KUBECONFIG:-$main_repo/var/kind/kubeconfig}"
task_repo="${TASK_REPO:-$main_repo/task-repo}"
image=td-alerts:dev
stub_image=td-alerts-stub:dev

k() { kubectl --kubeconfig "$kubeconfig" --context "$context" -n "$namespace" "$@"; }
h() { helm --kubeconfig "$kubeconfig" --kube-context "$context" -n "$namespace" "$@"; }

install_only=0
case "${1:-}" in
"") ;;
--install) install_only=1 ;;
--down)
	h uninstall "$release" --wait || true
	k delete pvc -l "app.kubernetes.io/instance=$release" --ignore-not-found
	exit 0
	;;
-h | --help)
	sed -n '2,10p' "$0"
	exit 0
	;;
*)
	echo "k8s-local.sh: unknown argument: $1" >&2
	exit 2
	;;
esac

samples=$(cd testdata/twelvedata && pwd -P) || {
	echo "k8s-local.sh: testdata/twelvedata (the recorded samples) is missing; the stub image needs it" >&2
	exit 1
}

echo "== build images"
docker build -t "$image" .
docker build --target tdstub --build-context samples="$samples" -t "$stub_image" .

echo "== kind cluster $cluster"
mkdir -p "$(dirname "$kubeconfig")"
# A Docker network of our own with a fixed subnet: on a host with many compose networks the default
# address pools can be exhausted, and kind's own network creation then fails.
export KIND_EXPERIMENTAL_DOCKER_NETWORK=td-alerts-kind
if ! docker network inspect "$KIND_EXPERIMENTAL_DOCKER_NETWORK" >/dev/null 2>&1; then
	docker network create -d bridge --subnet "${KIND_SUBNET:-172.30.77.0/24}" "$KIND_EXPERIMENTAL_DOCKER_NETWORK"
fi
if kind get clusters | grep -qx "$cluster"; then
	kind export kubeconfig --name "$cluster" --kubeconfig "$kubeconfig"
else
	kind create cluster --name "$cluster" --kubeconfig "$kubeconfig"
fi
kind load docker-image --name "$cluster" "$image" "$stub_image"

echo "== helm install"
# The image tag does not change between builds; roll the pods so the freshly loaded image is used.
h upgrade --install "$release" deploy/helm/td-alerts --create-namespace --set stub.enabled=true \
	--set-string podAnnotations.build="$(date +%s)" --wait --timeout 5m
k rollout restart deployment "$release-stub"
k rollout status deployment "$release-stub" --timeout 2m
k rollout status statefulset "$release" --timeout 5m
if [ "$install_only" = 1 ]; then
	echo "== installed; check the network with:"
	echo "scripts/k8s-netcheck.sh --kubeconfig $kubeconfig --context $context --namespace $namespace --release $release"
	exit 0
fi

pf_pid=""
port=""
stop_pf() {
	if [ -n "$pf_pid" ]; then
		kill "$pf_pid" 2>/dev/null || true
		wait "$pf_pid" 2>/dev/null || true
		pf_pid=""
	fi
}
trap stop_pf EXIT

# start_pf forwards a free local port (never 8090 or 10000) to the Service and waits for /readyz.
start_pf() {
	port=$(python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])')
	# kubectl itself, not the k function: a backgrounded function is a subshell, and its PID is not kubectl's.
	kubectl --kubeconfig "$kubeconfig" --context "$context" -n "$namespace" \
		port-forward "svc/$release" "$port:80" >/dev/null 2>&1 &
	pf_pid=$!
	for _ in $(seq 1 60); do
		curl -fsS "http://127.0.0.1:$port/readyz" >/dev/null 2>&1 && return 0
		sleep 1
	done
	echo "k8s-local.sh: /readyz not reachable through the port-forward" >&2
	return 1
}

state=$(mktemp -t td-alerts-k8s-state)
status=0
start_pf
echo "== evals (all sections) on http://127.0.0.1:$port"
(cd "$task_repo/evals" && python3 run_evals.py --url "http://127.0.0.1:$port" --save-state "$state") || status=1
stop_pf

echo "== forced pod delete (kill -9 analogue)"
old_uid=$(k get pod "$release-0" -o jsonpath='{.metadata.uid}')
k delete pod "$release-0" --grace-period=0 --force
for _ in $(seq 1 60); do
	uid=$(k get pod "$release-0" -o jsonpath='{.metadata.uid}' 2>/dev/null || true)
	[ -n "$uid" ] && [ "$uid" != "$old_uid" ] && break
	sleep 1
done
k wait --for=condition=Ready "pod/$release-0" --timeout=300s

start_pf
echo "== restart check on http://127.0.0.1:$port"
(cd "$task_repo/evals" && python3 run_evals.py --url "http://127.0.0.1:$port" --after-restart "$state") || status=1
stop_pf
rm -f "$state"
exit "$status"
