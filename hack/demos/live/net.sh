# The multi-node kuberoot cluster with physis from the chart (features on):
# API server forwarded to :16443. The stand helpers (pod, ident, digest,
# problem, wait_phase, receipt) come from hack/network-stand.sh itself.
D=out/live/edge
. hack/demos/live/lib.sh
export PATH=${LIVE_BIN:-$PWD/out/live/mac}:$PATH
eval "$(sed -n '/^D=\${D:-out\/workshop}/,/^case "\${1:-}" in/p' hack/network-stand.sh | sed '$d' | grep -v '^D=\|^RUN=')"
RUN=$(date -u +%H%M%S)
K="kubectl"
NS=physis-system
ident() { kubectl get substrate "$1" -o jsonpath='{.status.publicKey}' | xargs physis-identity-addr; }
