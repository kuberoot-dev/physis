#!/usr/bin/env bash
# The physis distribution of kuberoot (deploy/kuberoot-distro) on a QEMU/KVM
# virtual machine: installed from its image, booted from its disk, then
# checked through its own APIs and judged by the conformance suite
# (docs/generic-control-plane.md).
#
#   - the cluster API is ready and served by kuberoot-apiserver, the generic
#     control plane, and the node API it aggregates is Available;
#   - every agent of the profile has registered its substrate;
#   - cmd/physis-conformance passes against the node's cluster API;
#   - figures: resources served, the API server's memory (its cgroup, as the
#     node API reports it) and goroutines, at rest and after the suite.
#
# Needs /dev/kvm, qemu-system-x86_64, OVMF, kubectl, go, python3, bc, the
# bridge of kuberoot's hack/e2e/bridge.sh and a kuberoot checkout whose
# cmd/mkimage writes the medium. Writes <stand>/metrics.json, the suite's
# report, the summary and the console log.
# Usage: hack/e2e/kuberoot-distro.sh <artifacts> <stand dir> <kuberoot checkout>
set -euo pipefail

PHYSIS=$(cd "$(dirname "$0")/../.." && pwd)
ART=$(cd "${1:?artifacts required}" && pwd)
V=${2:?stand directory required}
KR=$(cd "${3:?kuberoot checkout required}" && pwd)
mkdir -p "$V"
V=$(cd "$V" && pwd)
VERSION=$(cat "$ART/VERSION")
OVMF_CODE=${OVMF_CODE:-/usr/share/OVMF/OVMF_CODE_4M.fd}
OVMF_VARS=${OVMF_VARS:-/usr/share/OVMF/OVMF_VARS_4M.fd}
IP=10.10.0.11
# The scheduler and twenty agents run next to the API server.
CPUS=${CPUS:-4}
MEM=${MEM:-6144}

log() { echo "=== $(date -u +%H:%M:%S) $*" | tee -a "$V/summary.log"; }
fail() {
  log "FAIL: $*"
  {
    for s in kube-apiserver kuberoot-node physis-scheduler physis-agent-cpu-de; do
      echo "##### $s"
      nk get --raw "/apis/node.kuberoot.dev/v1alpha1/nodeservices/$s/log" 2>&1 | tail -200
    done
    echo "##### nodeservices"; nk get nodeservices 2>&1
    echo "##### apiservices"; ck get apiservices 2>&1
    echo "##### api-resources"; ck api-resources 2>&1
    echo "##### substrates"; ck get substrates 2>&1
  } >"$V/diagnose.log" 2>&1 || true
  exit 1
}
until_ok() {
  local deadline=$(($(date +%s) + $1))
  shift
  until "$@" >/dev/null 2>&1; do
    [ "$(date +%s)" -lt $deadline ] || return 1
    sleep 5
  done
}
nk() { kubectl --kubeconfig "$V/trust/admin.kubeconfig" --server https://127.0.0.1:5010 --request-timeout=20s "$@"; }
ck() { kubectl --kubeconfig "$V/cluster.conf" --request-timeout=10s "$@"; }

up() { # up [media image]
  local d=$V/n1
  mkdir -p "$d"
  [ -f "$d/sys.qcow2" ] || qemu-img create -q -f qcow2 "$d/sys.qcow2" 20G
  [ -f "$d/vars.fd" ] || cp "$OVMF_VARS" "$d/vars.fd"
  local drives=()
  [ -z "${1:-}" ] || drives+=(-drive "file=$1,format=raw,if=virtio,snapshot=on")
  drives+=(-drive "file=$d/sys.qcow2,format=qcow2,if=virtio")
  qemu-system-x86_64 -name n1 -enable-kvm -cpu host -smp "$CPUS" -m "$MEM" -machine q35 \
    -drive if=pflash,format=raw,readonly=on,file="$OVMF_CODE" \
    -drive if=pflash,format=raw,file="$d/vars.fd" \
    "${drives[@]}" \
    -netdev user,id=n0,hostfwd=tcp:127.0.0.1:5010-:50000,hostfwd=tcp:127.0.0.1:6413-:6443 \
    -device virtio-net-pci,netdev=n0,mac=52:54:00:00:01:01 \
    -netdev tap,id=n1,ifname=e2etap1,script=no,downscript=no -device virtio-net-pci,netdev=n1,mac=52:54:00:01:01:01 \
    -chardev socket,id=ser0,path="$d/serial.sock",server=on,wait=off,logfile="$d/console.log",logappend=on \
    -serial chardev:ser0 -display none -daemonize -pidfile "$d/pid"
}
down() {
  local d=$V/n1
  [ -f "$d/pid" ] && kill "$(cat "$d/pid" 2>/dev/null)" 2>/dev/null || true
  for _ in $(seq 30); do [ -f "$d/pid" ] && kill -0 "$(cat "$d/pid")" 2>/dev/null || break; sleep 1; done
  rm -f "$d/pid"
}
trap down EXIT
booted() { nk get bootentries -o jsonpath='{range .items[?(@.status.booted==true)]}{.status.release} {.status.state}{end}'; }
slot_good() { [ "$(booted)" = "$VERSION Good" ]; }
rebooted() { grep -q 'reboot: Restarting system' "$V/n1/console.log"; }
snapshot() { # snapshot <name>: the API server's figures as JSON
  ck api-resources --no-headers >"$V/api-resources-$1.txt"
  local mem profile gor
  mem=$(nk get nodeservice kube-apiserver -o jsonpath='{.status.memoryBytes}')
  # Read whole first: head would cut kubectl off with SIGPIPE under pipefail.
  profile=$(ck get --raw '/debug/pprof/goroutine?debug=1')
  gor=$(awk 'NR == 1 {print $NF}' <<<"$profile")
  printf '{"api_resources": %d, "apiserver_memory_bytes": %s, "goroutines": %s}' \
    "$(wc -l <"$V/api-resources-$1.txt")" "${mem:-null}" "${gor:-null}"
}

rm -f "$V/summary.log"
log "physis image $VERSION"
(cd "$KR" && go run ./cmd/mkimage -arch amd64 -artifacts "$ART" -version "$VERSION" -trust "$V/trust" \
  -out "$V/media.img" -args "kuberoot.nameserver=1.1.1.1 kuberoot.ip=eth1:$IP/24") >/dev/null
up "$V/media.img"
until_ok 600 nk get osconfigs || fail "no node API on the live system"
nk create -f - >/dev/null <<EOF
apiVersion: node.kuberoot.dev/v1alpha1
kind: Installation
metadata: {name: install}
spec: {disk: vdb, reboot: true}
EOF
until_ok 900 rebooted || fail "installation did not finish"
down
up
until_ok 600 slot_good || fail "did not boot its installed slot ($(booted || true))"
nk get kubeconfig admin -o jsonpath='{.kubeconfig}' >"$V/cluster.conf"
# A kubeconfig that reaches the node through QEMU's forward, for the suite too.
kubectl --kubeconfig "$V/cluster.conf" config set-cluster "$(kubectl --kubeconfig "$V/cluster.conf" config view -o jsonpath='{.clusters[0].name}')" \
  --server https://127.0.0.1:6413 --tls-server-name "$IP" >/dev/null
until_ok 600 ck get --raw /readyz || fail "cluster API not ready"
log "cluster API ready: $(ck version -o json | python3 -c 'import json,sys; print(json.load(sys.stdin)["serverVersion"]["gitVersion"])')"

if ck get --raw /api/v1/nodes >/dev/null 2>&1; then fail "the API serves Nodes: not the generic control plane"; fi
log "the API serves no Node resource: generic control plane"
available() { [ "$(ck get apiservice v1alpha1.node.kuberoot.dev -o jsonpath='{.status.conditions[?(@.type=="Available")].status}')" = True ]; }
until_ok 300 available || fail "node API not Available: $(ck get apiservice v1alpha1.node.kuberoot.dev -o jsonpath='{.status.conditions}')"
log "node.kuberoot.dev Available through the cluster API"

agents=$(grep -c 'name: physis-agent-' "$PHYSIS/deploy/kuberoot-distro/profile.yaml")
registered() { [ "$(ck get substrates.physis.kuberoot.dev --no-headers 2>/dev/null | grep -c .)" -ge "$agents" ]; }
until_ok 900 registered || fail "only $(ck get substrates --no-headers 2>/dev/null | grep -c . || true) of $agents substrates registered"
log "$agents substrates registered"

sleep 30
idle=$(snapshot idle)
log "at rest: $idle"
(cd "$PHYSIS" && go build -o "$V/physis-conformance" ./cmd/physis-conformance)
start=$(date +%s)
set +e
"$V/physis-conformance" -kubeconfig "$V/cluster.conf" -report "$V/conformance.json" >"$V/conformance.log" 2>&1
rc=$?
set -e
took=$(($(date +%s) - start))
loaded=$(snapshot after_conformance)
tail -1 "$V/conformance.log" | tee -a "$V/summary.log"
cat >"$V/metrics.json" <<EOF
{"distro": "physis", "version": "$VERSION", "agents": $agents,
 "conformance_exit": $rc, "conformance_seconds": $took,
 "idle": $idle,
 "after_conformance": $loaded}
EOF
log "figures: $(tr -d '\n' <"$V/metrics.json")"
[ "$rc" -eq 0 ] || fail "conformance exited $rc"
log "PASS"
