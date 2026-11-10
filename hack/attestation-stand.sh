#!/usr/bin/env bash
# Location attestation on a multi-node stand (docs/network.md, "Location
# attestation"). On a kuberoot cluster with physis deployed from the chart:
#   1. starts one anchor agent per line of ANCHORS (name node lat lon km),
#      pinned to its node, with -anchor;
#   2. starts one target agent per line of TARGETS (name node zone
#      jurisdiction), with -listen -locatable;
#   3. makes an operator key, declares every anchor at its position
#      (physis-locate declare) into the ConfigMap anchors, and trusts the
#      operator in the ConfigMap principals;
#   4. lets the anchors measure, then recomputes every verdict from the
#      measurements (physis-locate check) and saves the evidence to
#      results/attestation-stand-*.
# Positions are the operator's statement: give each node's real location.
# With every node in one room, an honest target declaring the room's zone
# is Attested and one declaring a zone far away is Refuted. Real distance
# needs anchors on machines in other places (other sites of the fleet).
#
#   D=out/kuberoot-2n ANCHORS=anchors.tsv TARGETS=targets.tsv hack/attestation-stand.sh
#
# Options: HOSTNET=1 runs the agents' pods on the host network, so that
# machines outside the cluster can reach them at the node's address; a node
# written ssh:<host> runs that agent as a process on <host> (over
# ssh -F $SSH_CONFIG), with the linux binary $AGENT_BIN and the cluster's
# API server at $API_SERVER, in $SSH_DIR; ZONES=<file.geojson> adds zone outlines (to the
# agents and to the check). OUT names the evidence (default
# results/attestation-stand).
#
# anchors.tsv:  site-a  node-1  48.857  2.352  5
# targets.tsv:  honest  node-2  FR  EU
#               liar    node-2  GB  UK
set -euo pipefail
cd "$(dirname "$0")/.."
D=${D:-out/kuberoot-2n}
K="kubectl --kubeconfig $D/cluster.kubeconfig"
NS=physis-system
ANCHORS=${ANCHORS:?a TSV of anchors: name node lat lon uncertainty-km}
TARGETS=${TARGETS:?a TSV of targets: name node zone jurisdiction}
WAIT=${WAIT:-90}
PRINCIPAL=${PRINCIPAL:-stand-operator}
IMAGE=$($K -n $NS get deploy physis-scheduler -o jsonpath='{.spec.template.spec.containers[0].image}')
OUT=${OUT:-results/attestation-stand}
SSH_CONFIG=${SSH_CONFIG:-$HOME/.ssh/config.physis}
SSH_DIR=${SSH_DIR:-/home/ubuntu/physis-loc}
mkdir -p results $D/locate
zargs=(); zmount=""; zvol=""; zcheck=()
if [ -n "${ZONES:-}" ]; then
  $K -n $NS create configmap physis-zones --from-file=zones.geojson="$ZONES" --dry-run=client -o yaml | $K apply -f - >/dev/null
  zargs=(-zones /zones/zones.geojson); zcheck=(-zones "$ZONES")
  zmount=", {name: zones, mountPath: /zones}"; zvol="  - {name: zones, configMap: {name: physis-zones}}"
fi
hostnet=""; [ "${HOSTNET:-}" = 1 ] && hostnet="hostNetwork: true
  dnsPolicy: ClusterFirstWithHostNet"

# An agent as a process on a machine outside the cluster (node ssh:<host>).
agent_ssh() { # name host zone jurisdiction extra-args...
  local n=$1 h=${2#ssh:} z=$3 j=$4; shift 4
  # ssh -n: the caller reads its list from stdin.
  local w=$SSH_DIR/loc-$n
  sed "s#server: .*#server: ${API_SERVER:?API_SERVER for agents outside the cluster}#" $D/cluster.kubeconfig > $D/locate/kubeconfig-outside
  ssh -n -F "$SSH_CONFIG" "$h" "mkdir -p $w/data && pkill -f '[p]hysis-agent -name loc-$n ' ; true"
  scp -q -F "$SSH_CONFIG" "${AGENT_BIN:?AGENT_BIN, the linux physis-agent}" "$h:$SSH_DIR/physis-agent"
  scp -q -F "$SSH_CONFIG" $D/locate/kubeconfig-outside "$h:$w/kubeconfig"
  local zf=""; if [ -n "${ZONES:-}" ]; then scp -q -F "$SSH_CONFIG" "$ZONES" "$h:$w/zones.geojson"; zf="-zones $w/zones.geojson"; fi
  local ip; ip=$(ssh -n -F "$SSH_CONFIG" "$h" "ip -4 route get 1.1.1.1 | sed -n 's/.* src \([0-9.]*\).*/\1/p'")
  ssh -n -F "$SSH_CONFIG" "$h" "chmod +x $SSH_DIR/physis-agent; nohup $SSH_DIR/physis-agent -name loc-$n -physics cpu -zone $z -operator stand-$n -jurisdiction $j -slots 1 -data $w/data -state $w -namespace $NS -key-secret agent-key-loc-$n -kubeconfig $w/kubeconfig -advertise $ip:7443 $zf $* > $w/agent.log 2>&1 < /dev/null &"
  echo "loc-$n runs on $h ($ip); log $w/agent.log"
}

agent_pod() { # name node zone jurisdiction extra-args...
  local n=$1 node=$2 z=$3 j=$4; shift 4
  case "$node" in ssh:*) agent_ssh "$n" "$node" "$z" "$j" "$@"; return ;; esac
  set -- "$@" ${zargs[@]+"${zargs[@]}"}
  local args=""; for a in "$@"; do args="$args, \"$a\""; done
  cat <<YAML | $K apply -f - >/dev/null
apiVersion: v1
kind: Pod
metadata: {name: loc-$n, namespace: $NS, labels: {app: physis-locate-stand}}
spec:
  serviceAccountName: physis-agent
  nodeName: $node
  restartPolicy: Never
  $hostnet
  initContainers:
  - name: data
    image: busybox:1.37
    command: [sh, -c, "sh /scripts/fetch-data.sh && cp /cal/best-found.json /data/"]
    volumeMounts: [{name: data, mountPath: /data}, {name: scripts, mountPath: /scripts}, {name: cal, mountPath: /cal}]
  containers:
  - name: agent
    image: $IMAGE
    command: ["/usr/local/bin/physis-agent", "-name", "loc-$n", "-physics", "cpu", "-zone", "$z", "-operator", "stand-$n", "-jurisdiction", "$j", "-slots", "1", "-data", "/data", "-state", "/state", "-namespace", "$NS", "-key-secret", "agent-key-loc-$n"$args]
    env:
    - {name: POD_NAMESPACE, valueFrom: {fieldRef: {fieldPath: metadata.namespace}}}
    - {name: POD_IP, valueFrom: {fieldRef: {fieldPath: status.podIP}}}
    volumeMounts: [{name: data, mountPath: /data}, {name: state, mountPath: /state}$zmount]
  volumes:
  - {name: data, emptyDir: {}}
  - {name: state, emptyDir: {}}
  - {name: cal, configMap: {name: physis-calibration}}
  - {name: scripts, configMap: {name: physis-scripts}}
$zvol
YAML
}

# The anchors' agents first, so that their identities exist to be declared;
# they declare their own node's zone (any zone: an anchor is not attested).
grep -v '^#' "$ANCHORS" | while read -r n node lat lon km; do
  [ -n "$n" ] && agent_pod "$n" "$node" FR EU -listen :7443 -anchor -anchor-interval 30s -anchor-probes 20
done
grep -v '^#' "$TARGETS" | while read -r n node z j; do
  [ -n "$n" ] && agent_pod "$n" "$node" "$z" "$j" -listen :7443 -locatable
done
for p in $($K -n $NS get pods -l app=physis-locate-stand -o name); do
  $K -n $NS wait --for=condition=Ready "$p" --timeout=300s >/dev/null
done
sleep 20

# The operator's key and the declarations.
[ -f $D/locate/operator.key ] || go run ./cmd/physis-locate keygen -out $D/locate/operator.key > $D/locate/operator.pub
pub=$(cat $D/locate/operator.pub)
$K -n $NS get configmap principals -o json | python3 -c "
import json,sys; cm=json.load(sys.stdin); cm.setdefault('data',{})['$PRINCIPAL']='$pub'
for k in ('resourceVersion','uid','creationTimestamp','managedFields'): cm['metadata'].pop(k,None)
print(json.dumps(cm))" | $K apply -f - >/dev/null
args=()
while read -r n node lat lon km; do
  [ -z "$n" ] || [ "${n:0:1}" = "#" ] && continue
  key=$($K get substrate loc-$n -o jsonpath='{.status.publicKey}')
  id=$(go run ./cmd/physis-identity-addr "$key")
  decl=$(go run ./cmd/physis-locate declare -key $D/locate/operator.key -principal "$PRINCIPAL" -name "$n" -identity "$id" -lat "$lat" -lon "$lon" -uncertainty-km "$km")
  args+=(--from-literal="$n=$decl")
done < "$ANCHORS"
$K -n $NS create configmap anchors "${args[@]}" --dry-run=client -o yaml | $K apply -f - >/dev/null

echo "anchors declared; measuring for ${WAIT}s"
sleep "$WAIT"
$K get attestations -o wide
$K get attestations -o json > $OUT-objects.json
go run ./cmd/physis-locate check -kubeconfig $D/cluster.kubeconfig -namespace $NS ${zcheck[@]+"${zcheck[@]}"} | tee $OUT-check.txt
go run ./cmd/physis-locate check -kubeconfig $D/cluster.kubeconfig -namespace $NS ${zcheck[@]+"${zcheck[@]}"} -json > $OUT-verdicts.json
for p in $($K -n $NS get pods -l app=physis-locate-stand -o name); do
  echo "== $p"; $K -n $NS logs "$p" -c agent --tail=8 2>&1 | grep 'locate:' | cut -c1-200 || true
done
for h in $(awk '$2 ~ /^ssh:/ {sub("ssh:","",$2); print $2}' "$ANCHORS" "$TARGETS" | sort -u); do
  echo "== $h"; ssh -F "$SSH_CONFIG" "$h" "grep -h 'locate:' $SSH_DIR/*/agent.log | tail -8 | cut -c1-200"
done
echo "clean up with: $K -n $NS delete pods -l app=physis-locate-stand; and on the ssh hosts: pkill -f '[p]hysis-agent -name loc-'"
