#!/usr/bin/env bash
# End-to-end test of physis networking on a Kubernetes cluster of two nodes
# whose pod network and Services are physis-netd's: the kuberoot
# distribution of hack/physis-net-distro.sh booted with
# kuberoot.pod-network=none, or any cluster with kube-proxy and the CNI
# replaced the same way (k3s --flannel-backend=none --disable-kube-proxy,
# physis-netd and physis-cni installed by hand).
#
#   KUBECONFIG=out/kuberoot-net-2n/cluster.kubeconfig A=<node> B=<node> hack/physis-net-e2e.sh
#
# Checks: pod to pod across nodes, a ClusterIP Service and its DNS name, an
# identity service that follows its substrate's identity to the other node,
# a jurisdiction policy that refuses a UK client and admits an EU one. The
# transcript goes to results/netd-e2e.txt.
set -uo pipefail
cd "$(dirname "$0")/.."
K="kubectl ${KUBECONFIG:+--kubeconfig $KUBECONFIG}"
NS=${NS:-physis-net-e2e}
A=${A:-$($K get nodes -o jsonpath='{.items[0].metadata.name}')}
B=${B:-$($K get nodes -o jsonpath='{.items[1].metadata.name}')}
OUT=${OUT:-results/netd-e2e.txt}; W=out/netd/k8s-e2e
IMAGE=${IMAGE:-busybox:1.37}
mkdir -p "$W" "$(dirname "$OUT")"; : > "$OUT"
log() { echo "$*" | tee -a "$OUT"; }
fails=0
pass() { log "PASS $*"; }
fail() { log "FAIL $*"; fails=$((fails+1)); }
go build -o out/netd/physis-netd-host ./cmd/physis-netd || exit 1
claim() { out/netd/physis-netd-host claim -new -key "$W/$1.key" -namespace "$NS" -serviceaccount "$2" | sed 's/^/    /'; }
idof() { out/netd/physis-netd-host identity -key "$W/$1.key" | awk -v f="$2" '$1 == f {print $2}'; }

log "# physis networking e2e, $(date -u +%FT%TZ), nodes $A and $B"
$K get nodes -o wide | tee -a "$OUT"
$K apply -f deploy/crds.yaml >/dev/null
$K create namespace $NS --dry-run=client -o yaml | $K apply -f - >/dev/null
for sa in web client; do $K -n $NS create serviceaccount $sa --dry-run=client -o yaml | $K apply -f - >/dev/null; done
claim web web > "$W/claim-web"; claim client-eu client > "$W/claim-client-eu"; claim client-uk default > "$W/claim-client-uk"

# Substrates holding the identities: web and client-eu in the EU, client-uk
# in the UK. Their status carries the keys, as an agent's would.
substrate() { # NAME KEY ZONE JURISDICTION
  cat <<YAML | $K apply -f - >/dev/null
apiVersion: physis.kuberoot.dev/v1alpha1
kind: Substrate
metadata: {name: $1, labels: {e2e: physis-net}}
spec: {physics: cpu, zone: $3, operator: e2e, jurisdiction: $4, emulated: true, slots: 1, model: []}
YAML
  $K patch substrate $1 --subresource=status --type merge -p "{\"status\":{\"publicKey\":\"$(idof $2 publicKeyHex)\"}}" >/dev/null
}
substrate e2e-web web DE EU; substrate e2e-client-eu client-eu FR EU; substrate e2e-client-uk client-uk GB UK
cat <<YAML | $K apply -f - >/dev/null
apiVersion: physis.kuberoot.dev/v1alpha1
kind: Link
metadata: {name: e2e-de-fr}
spec: {from: DE, to: FR, jPerByte: 4.77e-06, pathJurisdictions: [EU], source: e2e}
YAML

pod() { # NAME NODE SA CLAIM-FILE POLICY SERVE
  local ann=""
  [ -n "$4" ] && ann=$(cat "$W/$4")
  [ -n "$5" ] && ann="$ann
    physis.kuberoot.dev/network-policy: '$5'"
  local cmd='["sleep", "3600"]'
  [ -n "$6" ] && cmd="[\"sh\", \"-c\", \"mkdir -p /w && echo $1 > /w/who && httpd -f -p 8080 -h /w\"]"
  cat <<YAML | $K apply -f - >/dev/null
apiVersion: v1
kind: Pod
metadata:
  name: $1
  namespace: $NS
  labels: {app: ${6:-client}}
  annotations:
$ann
spec:
  nodeName: $2
  serviceAccountName: $3
  terminationGracePeriodSeconds: 1
  containers:
  - {name: main, image: $IMAGE, command: $cmd, ports: [{name: http, containerPort: 8080}]}
YAML
}
get() { $K -n $NS exec "$1" -- wget -T 3 -qO- "$2" 2>/dev/null; }
expect() { local g; g=$(get "$3" "$4"); [ "$g" = "$2" ] && pass "$1: got '$g'" || fail "$1: want '$2', got '$g'"; }
refused() { local g; g=$(get "$2" "$3"); [ -z "$g" ] && pass "$1: refused" || fail "$1: should be refused, got '$g'"; }

pod web-0 "$A" web claim-web "" web
pod client-eu "$B" client "" "" ""
$K -n $NS annotate sa client --overwrite $(sed 's/^ *//; s/: /=/' "$W/claim-client-eu") >/dev/null
pod client-uk "$B" default claim-client-uk "" ""
cat <<YAML | $K apply -f - >/dev/null
apiVersion: v1
kind: Service
metadata: {name: web, namespace: $NS}
spec: {selector: {app: web}, ports: [{name: http, port: 80, targetPort: 8080}]}
---
apiVersion: v1
kind: Service
metadata:
  name: web-id
  namespace: $NS
  annotations: {physis.kuberoot.dev/identity: "$(idof web identity)"}
spec: {ports: [{name: http, port: 80, targetPort: http}]}
---
apiVersion: v1
kind: Service
metadata:
  name: eu-substrates
  namespace: $NS
  annotations: {physis.kuberoot.dev/substrates: "e2e=physis-net,jurisdiction=EU"}
spec: {ports: [{name: http, port: 80, targetPort: 8080}]}
YAML
$K -n $NS wait --for=condition=Ready pod --all --timeout=300s >/dev/null || fail "pods not ready"
$K -n $NS get pods -o wide | tee -a "$OUT"
sleep 5
WEB=$($K -n $NS get pod web-0 -o jsonpath='{.status.podIP}')
WEBID=$($K -n $NS get svc web-id -o jsonpath='{.spec.clusterIP}')

log ""; log "## 1. no policy"
expect "pod to pod across nodes" web-0 client-eu "http://$WEB:8080/who"
expect "ClusterIP Service web" web-0 client-eu "http://$($K -n $NS get svc web -o jsonpath='{.spec.clusterIP}')/who"
expect "the Service by its DNS name" web-0 client-eu "http://web.$NS.svc.cluster.local/who"
expect "identity service web-id ($WEBID)" web-0 client-eu "http://$WEBID/who"
expect "substrate-selector service eu-substrates" web-0 client-uk "http://$($K -n $NS get svc eu-substrates -o jsonpath='{.spec.clusterIP}')/who"

log ""; log "## 2. the identity moves to $B"
$K -n $NS delete pod web-0 --wait >/dev/null
pod web-1 "$B" web claim-web "" web
$K -n $NS wait --for=condition=Ready pod/web-1 --timeout=300s >/dev/null
sleep 5
[ "$($K -n $NS get svc web-id -o jsonpath='{.spec.clusterIP}')" = "$WEBID" ] && pass "web-id keeps its ClusterIP $WEBID" || fail "web-id ClusterIP changed"
expect "identity service follows the identity to web-1 on $B" web-1 client-eu "http://$WEBID/who"

log ""; log "## 3. policy {\"jurisdictions\":[\"EU\"]} on the identity"
$K -n $NS delete pod web-1 --wait >/dev/null
pod web-2 "$A" web claim-web '{"jurisdictions":["EU"]}' web
$K -n $NS wait --for=condition=Ready pod/web-2 --timeout=300s >/dev/null
sleep 5
expect "EU client admitted" web-2 client-eu "http://$WEBID/who"
refused "UK client refused" client-uk "http://$WEBID/who"

log ""; log "## nodes"
$K get nodes -o jsonpath='{range .items[*]}{.metadata.name} {.spec.podCIDR} {.metadata.annotations.net\.physis\.kuberoot\.dev/announcement}{"\n"}{end}' | tee -a "$OUT"
log "# $fails failure(s)"
if [ "${KEEP:-0}" != 1 ]; then
  $K delete namespace $NS --wait=false >/dev/null
  $K delete substrate -l e2e=physis-net >/dev/null; $K delete link e2e-de-fr >/dev/null
fi
exit $fails
