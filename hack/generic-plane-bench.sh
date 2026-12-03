#!/usr/bin/env bash
# Measures physis's control plane as hack/run-local.sh runs it: with the
# envtest kube-apiserver, or with PHYSIS_APISERVER set, the generic control
# plane of KEP-4080 (docs/generic-control-plane.md). Records in
# <out>/metrics.json the API server's binary size, the time the stand takes to
# bring up the store, the API server and the CRDs, and at rest and after the
# conformance suite (the fixed load) the API server's resident memory (and
# peak), goroutines, the resources it serves and the keys in the store; the
# suite's report goes to <out>/conformance.json.
# Needs etcdctl on PATH. Usage: hack/generic-plane-bench.sh <out>
set -euo pipefail
cd "$(dirname "$0")/.."
out=${1:?output directory required}
mkdir -p "$out"
out=$(cd "$out" && pwd)
KC=out/stand/kubeconfig
trap 'hack/run-local.sh down' EXIT
hack/run-local.sh up >"$out/up.log" 2>&1 || { cat "$out/up.log"; exit 1; }
api=$(pgrep -f -n -- '--etcd-servers=')
etcd=$(tr '\0' '\n' <"/proc/$api/cmdline" | sed -n 's/^--etcd-servers=//p')
bin=$(readlink -f "/proc/$api/exe")
k() { kubectl --kubeconfig "$KC" "$@"; }
rss() { awk -v f="$1" '$1 == f":" {print $2 * 1024}' "/proc/$api/status"; }
snapshot() {
  k api-resources --no-headers >"$out/api-resources-$1.txt"
  printf '"%s": {"rss_bytes": %s, "peak_rss_bytes": %s, "goroutines": %s, "api_resources": %s, "store_keys": %s}' "$1" \
    "$(rss VmRSS)" "$(rss VmHWM)" "$(k get --raw '/debug/pprof/goroutine?debug=1' | head -1 | awk '{print $NF}')" \
    "$(wc -l <"$out/api-resources-$1.txt")" "$(etcdctl --endpoints "$etcd" get "" --prefix --keys-only | grep -c .)"
}
sleep 30
idle=$(snapshot idle)
t0=$(date +%s)
code=0
out/stand/bin/physis-conformance -kubeconfig "$KC" -report "$out/conformance.json" >"$out/conformance.log" 2>&1 || code=$?
t1=$(date +%s)
loaded=$(snapshot after_conformance)
cp out/stand/logs/stand.log "$out/"
cat >"$out/metrics.json" <<JSON
{
  "apiserver": "$(basename "$bin")",
  "version": "$("$bin" --version | awk '{print $NF}')",
  "binary_bytes": $(stat -c %s "$bin"),
  "stand_ready_seconds": $(sed -n 's/.*CRDs ready in \([0-9.]*\)s.*/\1/p' out/stand/logs/stand.log),
  "conformance_exit": $code,
  "conformance_seconds": $((t1 - t0)),
  $idle,
  $loaded
}
JSON
cat "$out/metrics.json"
tail -25 "$out/conformance.log"
