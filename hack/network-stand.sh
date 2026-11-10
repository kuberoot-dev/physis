#!/usr/bin/env bash
# The network features of docs/network.md exercised on a multi-node kuberoot
# cluster with physis deployed from the chart (hack/kuberoot-local-multi-deploy.sh,
# features on: values with -listen, -relay, -prekeys and mailboxPolicy).
# Every scenario starts its own agents as pods pinned to nodes, with their
# state on the node (hostPath), so that a pod deleted and started again is
# the same agent with the same chunks and prekeys; every scenario writes
# its transcript to results/net-<scenario>-<date>.txt.
#
#   D=out/workshop hack/network-stand.sh relay|move|relay-move|replicas|signed|svid|mailbox-policy|windows|transports|clean
set -uo pipefail
cd "$(dirname "$0")/.."
D=${D:-out/workshop}
K="kubectl --kubeconfig $D/cluster.kubeconfig"
NS=physis-system
DAY=$(date -u +%Y-%m-%d)
RUN=${RUN:-$(date +%H%M)}
IMAGE=$($K -n $NS get deploy physis-scheduler -o jsonpath='{.spec.template.spec.containers[0].image}')
NODES=($($K get nodes -o jsonpath='{.items[*].metadata.name}'))
OUT=/dev/null
log() { echo "$*" | tee -a "$OUT"; }
run() { echo "\$ $*" | tee -a "$OUT"; eval "$@" 2>&1 | tee -a "$OUT"; }
begin() { # scenario
  OUT=results/net-$1-$DAY.txt; : > "$OUT"
  log "# $1, $(date -u +%FT%TZ), image $IMAGE"
  $K get nodes -o wide | tee -a "$OUT"
}

# A ServiceAccount per stand agent, bound like the chart's agents, so that
# the mailbox policy maps its identity to it.
account() {
  cat <<YAML | $K apply -f - >/dev/null
apiVersion: v1
kind: ServiceAccount
metadata: {name: physis-agent-$1, namespace: $NS, labels: {app: physis-stand}}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata: {name: physis-stand-$1, labels: {app: physis-stand}}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: physis-agent}
subjects: [{kind: ServiceAccount, name: physis-agent-$1, namespace: $NS}]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata: {name: physis-stand-keys-$1, namespace: $NS, labels: {app: physis-stand}}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: Role, name: physis-agent-keys}
subjects: [{kind: ServiceAccount, name: physis-agent-$1, namespace: $NS}]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata: {name: physis-stand-mailbox-$1, namespace: $NS, labels: {app: physis-stand}}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: Role, name: physis-agent-mailbox}
subjects: [{kind: ServiceAccount, name: physis-agent-$1, namespace: $NS}]
YAML
}

# pod POD SUBSTRATE NODE ZONE JURISDICTION OBJECT-MIB RESTART args...
# The object (random bytes, OBJECT-MIB MiB, 0 for none) is made once and
# kept on the node with the rest of the state.
pod() {
  local p=$1 n=$2 node=$3 z=$4 j=$5 mib=$6 restart=$7; shift 7
  local args=""; for a in "$@"; do args="$args, \"$a\""; done
  account "$n"
  cat <<YAML | $K apply -f - >/dev/null
apiVersion: v1
kind: Pod
metadata: {name: $p, namespace: $NS, labels: {app: physis-stand, substrate: $n}}
spec:
  serviceAccountName: physis-agent-$n
  nodeName: $node
  restartPolicy: $restart
  terminationGracePeriodSeconds: 1
  initContainers:
  - name: data
    image: busybox:1.37
    command: [sh, -c, "sh /scripts/fetch-data.sh && cp /cal/best-found.json /data/; mkdir -p /state/objects; [ $mib = 0 ] || [ -f /state/objects/dataset.bin ] || head -c \$(($mib*1048576)) /dev/urandom > /state/objects/dataset.bin; chown -R 65532:65532 /state; ls -l /state/objects; [ $mib = 0 ] || sha256sum /state/objects/dataset.bin"]
    volumeMounts: [{name: data, mountPath: /data}, {name: state, mountPath: /state}, {name: scripts, mountPath: /scripts}, {name: cal, mountPath: /cal}]
  containers:
  - name: agent
    image: $IMAGE
    command: ["/usr/local/bin/physis-agent", "-name", "$n", "-physics", "cpu", "-zone", "$z", "-operator", "stand-$n", "-jurisdiction", "$j", "-slots", "1", "-data", "/data", "-state", "/state", "-namespace", "$NS", "-key-secret", "agent-key-$n"$args]
    env:
    - {name: POD_NAMESPACE, valueFrom: {fieldRef: {fieldPath: metadata.namespace}}}
    - {name: POD_IP, valueFrom: {fieldRef: {fieldPath: status.podIP}}}
    volumeMounts: [{name: data, mountPath: /data}, {name: state, mountPath: /state}]
  volumes:
  - {name: data, emptyDir: {}}
  - {name: state, hostPath: {path: /var/lib/physis-stand/$p, type: DirectoryOrCreate}}
  - {name: cal, configMap: {name: physis-calibration}}
  - {name: scripts, configMap: {name: physis-scripts}}
YAML
}
ready() { for p in "$@"; do $K -n $NS wait --for=condition=Ready pod/$p --timeout=300s >/dev/null || log "pod $p not ready"; done; }
gone() { for p in "$@"; do $K -n $NS delete pod $p --wait=true --timeout=60s >/dev/null 2>&1; done; }
ident() { $K get substrate "$1" -o jsonpath='{.status.publicKey}' | xargs go run ./cmd/physis-identity-addr; }
digest() { $K -n $NS logs "$1" -c data | awk '/dataset.bin$/ && length($1)==64 {print "sha256:"$1}'; }
logs() { $K -n $NS logs "$1" -c agent 2>&1 | grep -v -E 'grid:|^\s*$' | cut -c1-${3:-260} | grep -E "${2:-.}"; }
problem() { # NAMESPACE NAME SPEC-JSON
  $K create namespace "$1" --dry-run=client -o yaml | $K apply -f - >/dev/null
  printf '{"apiVersion":"physis.kuberoot.dev/v1alpha1","kind":"Problem","metadata":{"name":"%s","namespace":"%s"},"spec":%s}' "$2" "$1" "$3" | $K apply -f - >/dev/null
}
wait_phase() { # NAMESPACE NAME PHASE-REGEX SECONDS
  local i ph
  for i in $(seq 1 "${4:-300}"); do
    ph=$($K -n "$1" get problem "$2" -o jsonpath='{.status.phase}' 2>/dev/null)
    echo "$ph" | grep -qE "$3" && { echo "$ph"; return 0; }
    sleep 1
  done
  echo "timeout (phase $ph)"; return 1
}
receipt() { # NAMESPACE NAME: the receipt of the problem, as JSON
  local r; r=$($K -n "$1" get problem "$2" -o jsonpath='{.status.result.receipt}')
  $K -n "$1" get receipt "$r" -o json | python3 -c 'import json,sys; print(json.dumps(json.load(sys.stdin)["spec"], indent=1))'
}

case "${1:-}" in
relay)
  # Store and forward through Message objects, sealed to the receiver's
  # signed prekey: the receiver is away when the bundle is sent and takes
  # it when it comes back.
  begin relay
  pod relay-b relay-b "${NODES[2]}" FR EU 0 Always -relay -prekeys
  pod relay-a relay-a "${NODES[1]}" DE EU 6 Always -relay -prekeys
  ready relay-b relay-a; sleep 8
  B=$(ident relay-b); A=$(ident relay-a)
  log "A = relay-a ($A) on ${NODES[1]}; B = relay-b ($B) on ${NODES[2]}"
  run "$K get substrate relay-b -o jsonpath='{.status.endpoints}{\"\\n\"}{.status.prekeys}{\"\\n\"}'"
  log "## B goes away (its pod is deleted; its prekeys stay on its node)"
  gone relay-b
  run "$K -n $NS get pods -l substrate=relay-b"
  log "## A sends dataset.bin to B as a bundle and waits for the acknowledgement"
  # The sender runs once under A's key, from A's node and state.
  $K -n $NS get pod relay-a -o json | python3 -c '
import json,sys; p=json.load(sys.stdin)
p["metadata"]={"name":"relay-a-send","namespace":p["metadata"]["namespace"],"labels":{"app":"physis-stand","substrate":"relay-a"}}
p["spec"]["restartPolicy"]="Never"; p.pop("status",None)
c=p["spec"]["containers"][0]; c["command"]=[x for x in c["command"] if x not in ("-relay",)]+["-send",sys.argv[1]+"/dataset.bin","-send-ttl","30m"]
print(json.dumps(p))' "$B" | $K apply -f - >/dev/null
  sleep 25
  run "$K -n $NS get messages -l physis.kuberoot.dev/to=${B#physis:} -o custom-columns=NAME:.metadata.name,KIND:.spec.kind,FROM:.spec.from,PREKEY:.spec.prekey,EXPIRES:.spec.expires --sort-by=.metadata.name | head -6"
  run "$K -n $NS get messages -l physis.kuberoot.dev/to=${B#physis:} --no-headers | wc -l"
  m=$($K -n $NS get messages -l physis.kuberoot.dev/to=${B#physis:} -o jsonpath='{.items[0].metadata.name}')
  run "$K -n $NS get message $m -o jsonpath='{.spec.payload}' | head -c 120; echo"
  run "logs relay-a-send ."
  log "## 90 s later B comes back"
  sleep 90
  pod relay-b relay-b "${NODES[2]}" FR EU 0 Always -relay -prekeys
  ready relay-b; sleep 30
  run "logs relay-b 'relay:|prekey'"
  run "logs relay-a-send ."
  log "digest of what A holds: $(digest relay-a)"
  run "$K -n $NS get messages -l physis.kuberoot.dev/to=${B#physis:} --no-headers | wc -l"
  ;;
move)
  # A 256 MiB dataset named by content, held in DE, for work allowed only
  # in FR: the plan carries a move step, the FR substrate moves the data
  # chunk by chunk by identity, then computes. The second run kills the
  # holder in the middle of the move and starts it again.
  begin move
  gone relay-a relay-b relay-a-send
  MIB=${MIB:-256}
  for h in mv-h1 mv-h2; do pod $h $h "${NODES[1]}" DE EU "$MIB" Always -listen :7443 -transports quic; done
  ready mv-h1 mv-h2; sleep 8
  for run in 1 2; do
    h=mv-h$run; H=$(ident $h); DG=$(digest $h)
    log "## run $run: holder $h ($H) on ${NODES[1]}, $MIB MiB, $DG"
    problem net-move big-$run-$RUN "{\"class\":\"classify\",\"instance\":{\"digits\":{\"size\":100,\"offset\":0}},\"quality\":0.8,\"deadlineSeconds\":900,\"policy\":\"min-energy\",\"zones\":[\"FR\"],\"physics\":[\"cpu\"],\"data\":{\"digest\":\"$DG\",\"bytes\":$((MIB*1048576)),\"holder\":\"$H\",\"jurisdictions\":[\"EU\"]}}"
    if [ $run = 2 ]; then
      # Kill the holder as soon as the receiver has claimed and is moving.
      for i in $(seq 1 120); do [ -n "$($K -n net-move get problem big-2-$RUN -o jsonpath='{.status.claimedBy}')" ] && break; sleep 0.5; done
      sleep "${KILL_AFTER:-2}"
      log "## $(date -u +%T) the holder's pod is deleted in the middle of the move; it was at $($K get substrate $h -o jsonpath='{.status.endpoints[0].address}')"
      gone $h
      sleep 10
      pod $h $h "${NODES[1]}" DE EU "$MIB" Always -listen :7443 -transports quic
      ready $h
      sleep 3
      log "## $(date -u +%T) the holder is back, same key, same chunks on its node, now at $($K get substrate $h -o jsonpath='{.status.endpoints[0].address}')"
    fi
    run "wait_phase net-move big-$run-$RUN 'Succeeded|Failed|Rejected' 600"
    run "$K -n net-move get problem big-$run-$RUN -o json | python3 -c 'import json,sys; s=json.load(sys.stdin)[\"status\"]; print(json.dumps({k:s.get(k) for k in (\"phase\",\"claimedBy\",\"replans\",\"reasonCodes\",\"moveFailures\")}, indent=1)); print(json.dumps(s[\"plan\"].get(\"move\"), indent=1)); r=s.get(\"result\",{}); print({k:r.get(k) for k in (\"moveBytes\",\"moveSeconds\",\"quality\",\"receipt\")})'"
    run "receipt net-move big-$run-$RUN | python3 -c 'import json,sys; r=json.load(sys.stdin); print(json.dumps({k:r.get(k) for k in (\"substrate\",\"dataDigest\",\"move\")}, indent=1))'"
    run "$K -n $NS logs deploy/agent-cpu-fr | grep -E 'big-$run-$RUN' | cut -c1-260"
  done
  run "$K get substrate cpu-fr -o jsonpath='{.status.holds}{\"\\n\"}'"
  ;;
relay-move)
  # The same, from a holder that accepts no connections: the data comes as
  # a stream of Message objects, at most a window of chunks at a time; the
  # holder is killed in the middle and comes back; the result goes back to
  # the holder through the mailbox.
  begin relay-move
  MIB=${MIB:-64}
  pod mv-relay mv-relay "${NODES[1]}" DE EU "$MIB" Always -relay -prekeys
  ready mv-relay; sleep 8
  H=$(ident mv-relay); DG=$(digest mv-relay)
  log "## holder mv-relay ($H) on ${NODES[1]}: api-relay only, $MIB MiB, $DG"
  run "$K get substrate mv-relay -o jsonpath='{.status.endpoints}{\"\\n\"}'"
  problem net-move relay-1-$RUN "{\"class\":\"classify\",\"instance\":{\"digits\":{\"size\":100,\"offset\":0}},\"quality\":0.8,\"deadlineSeconds\":1800,\"policy\":\"min-energy\",\"zones\":[\"FR\"],\"physics\":[\"cpu\"],\"returnTo\":\"holder\",\"data\":{\"digest\":\"$DG\",\"bytes\":$((MIB*1048576)),\"holder\":\"$H\",\"jurisdictions\":[\"EU\"]}}"
  for i in $(seq 1 120); do [ -n "$($K -n net-move get problem relay-1-$RUN -o jsonpath='{.status.claimedBy}')" ] && break; sleep 0.5; done
  for t in 10 20; do
    sleep 10
    run "$K -n $NS get messages --no-headers -o custom-columns=KIND:.spec.kind,FROM:.spec.from,TO:.spec.to | sort | uniq -c | cut -c1-200"
  done
  log "## $(date -u +%T) the holder's pod is deleted in the middle of the stream"
  gone mv-relay
  sleep 20
  run "$K -n $NS get messages --no-headers -o custom-columns=KIND:.spec.kind | sort | uniq -c"
  pod mv-relay mv-relay "${NODES[1]}" DE EU "$MIB" Always -relay -prekeys
  ready mv-relay
  log "## $(date -u +%T) the holder is back"
  run "wait_phase net-move relay-1-$RUN 'Succeeded|Failed|Rejected' 1200"
  run "$K -n net-move get problem relay-1-$RUN -o json | python3 -c 'import json,sys; s=json.load(sys.stdin)[\"status\"]; print(json.dumps({k:s.get(k) for k in (\"phase\",\"claimedBy\",\"replans\",\"reasonCodes\",\"moveFailures\")}, indent=1)); print(json.dumps(s[\"plan\"].get(\"move\"), indent=1)); print(json.dumps(s[\"plan\"].get(\"return\"), indent=1)); r=s.get(\"result\",{}); print({k:r.get(k) for k in (\"moveBytes\",\"moveSeconds\",\"resultDigest\",\"returnedTo\",\"returnDelivered\")})'"
  run "receipt net-move relay-1-$RUN | python3 -c 'import json,sys; r=json.load(sys.stdin); print(json.dumps({k:r.get(k) for k in (\"substrate\",\"dataDigest\",\"move\",\"return\")}, indent=1))'"
  run "$K -n $NS logs deploy/agent-cpu-fr | grep -E 'relay-1-$RUN|stream' | cut -c1-260"
  run "logs mv-relay 'relay|stream'"
  run "$K -n $NS get messages --no-headers 2>&1 | wc -l"
  ;;
replicas)
  # Two holders of one dataset: mv-h1, which got it from its operator, and
  # cpu-fr, which holds it because it computed on it (status.holds). Work
  # allowed only in PL moves it from the cheaper; that holder is stopped
  # after the plan, and the destination falls back to the other.
  begin replicas
  H1=$(ident mv-h1); DG=$(digest mv-h1)
  run "$K get substrate cpu-fr -o jsonpath='{.status.holds}{\"\\n\"}'"
  problem net-move rep-plan-$RUN "{\"class\":\"classify\",\"instance\":{\"digits\":{\"size\":100,\"offset\":0}},\"quality\":0.8,\"deadlineSeconds\":900,\"policy\":\"min-energy\",\"zones\":[\"PL\"],\"physics\":[\"cpu\"],\"dryRun\":true,\"data\":{\"digest\":\"$DG\",\"bytes\":$(($(echo ${MIB:-256})*1048576)),\"holder\":\"$H1\",\"jurisdictions\":[\"EU\"]}}"
  sleep 6
  run "$K -n net-move get problem rep-plan-$RUN -o json | python3 -c 'import json,sys; s=json.load(sys.stdin)[\"status\"]; print(json.dumps(s[\"plan\"].get(\"move\"), indent=1))'"
  first=$($K -n net-move get problem rep-plan-$RUN -o jsonpath='{.status.plan.move.fromSubstrate}')
  log "## the cheapest holder for PL is $first: it is stopped, then the work is submitted within the scheduler's 30 s of grace"
  case $first in
    cpu-fr) $K -n $NS scale deploy/agent-cpu-fr --replicas=0 >/dev/null; sleep 3 ;;
    *) gone "$first" ;;
  esac
  problem net-move rep-1-$RUN "{\"class\":\"classify\",\"instance\":{\"digits\":{\"size\":100,\"offset\":0}},\"quality\":0.8,\"deadlineSeconds\":900,\"policy\":\"min-energy\",\"zones\":[\"PL\"],\"physics\":[\"cpu\"],\"data\":{\"digest\":\"$DG\",\"bytes\":$(($(echo ${MIB:-256})*1048576)),\"holder\":\"$H1\",\"jurisdictions\":[\"EU\"]}}"
  run "wait_phase net-move rep-1-$RUN 'Succeeded|Failed|Rejected' 600"
  run "$K -n net-move get problem rep-1-$RUN -o json | python3 -c 'import json,sys; s=json.load(sys.stdin)[\"status\"]; print(json.dumps({k:s.get(k) for k in (\"phase\",\"claimedBy\",\"replans\",\"reasonCodes\",\"moveFailures\")}, indent=1)); print(json.dumps(s[\"plan\"].get(\"move\"), indent=1))'"
  run "receipt net-move rep-1-$RUN | python3 -c 'import json,sys; r=json.load(sys.stdin); print(json.dumps({k:r.get(k) for k in (\"substrate\",\"dataDigest\",\"move\")}, indent=1))'"
  run "$K -n $NS logs deploy/agent-cpu-pl | grep -E 'rep-1-$RUN' | cut -c1-260"
  case $first in
    cpu-fr) $K -n $NS scale deploy/agent-cpu-fr --replicas=1 >/dev/null ;;
    *) pod "$first" "$first" "${NODES[1]}" DE EU "${MIB:-256}" Always -listen :7443 -transports quic ;;
  esac
  ;;
mailbox-policy)
  # The ValidatingAdmissionPolicies of the chart (mailboxPolicy.enabled)
  # with the agents' own ServiceAccounts and their real RBAC: requests are
  # made as those accounts (impersonation), so RBAC and admission both
  # apply, as they do to the agents themselves.
  begin mailbox-policy
  as() { local sa=$1; shift; $K --as=system:serviceaccount:$NS:$sa "$@"; }
  DE=$(ident cpu-de); FR=$(ident cpu-fr); PL=$(ident cpu-pl)
  log "cpu-de $DE, cpu-fr $FR, cpu-pl $PL"
  run "$K get validatingadmissionpolicies physis-mailbox physis-substrate-owner; $K get validatingadmissionpolicybindings physis-mailbox physis-substrate-owner"
  run "$K -n $NS get cm physis-mailbox-identities -o jsonpath='{.data}' | tr ',' '\\n' | head -4"
  msg() { # NAME FROM TO TO-LABEL
    printf '{"apiVersion":"physis.kuberoot.dev/v1alpha1","kind":"Message","metadata":{"name":"%s","namespace":"%s","labels":{"physis.kuberoot.dev/to":"%s","physis.kuberoot.dev/kind":"bundle"}},"spec":{"to":"%s","from":"%s","kind":"bundle","nonce":"%064d","payload":"AA==","signature":"AA==","expires":"%s"}}' \
      "$1" "$NS" "$4" "$3" "$2" 7 "$(date -u -v+1H +%FT%TZ 2>/dev/null || date -u -d '+1 hour' +%FT%TZ)"
  }
  log "## 1. cpu-fr posts a message to cpu-de as itself: admitted"
  run "msg m-stand-fr-to-de $FR $DE ${DE#physis:} | as physis-agent-cpu-fr create -f -"
  log "## 2. cpu-pl posts a message in cpu-fr's name: refused"
  run "msg m-stand-forged $FR $DE ${DE#physis:} | as physis-agent-cpu-pl create -f -"
  log "## 3. cpu-fr posts to cpu-de with a label naming cpu-pl (so that cpu-pl would list it): refused"
  run "msg m-stand-mislabelled $FR $DE ${PL#physis:} | as physis-agent-cpu-fr create -f -"
  log "## 4. cpu-pl deletes cpu-de's message: refused; relabels it: refused"
  run "as physis-agent-cpu-pl -n $NS delete message m-stand-fr-to-de"
  run "as physis-agent-cpu-pl -n $NS label message m-stand-fr-to-de physis.kuberoot.dev/to=${PL#physis:} --overwrite"
  log "## 4b. the same with update: agents hold no update on messages, so RBAC refuses; the policy's no-update rule is for accounts that do"
  run "$K -n $NS get message m-stand-fr-to-de -o json | python3 -c 'import json,sys; m=json.load(sys.stdin); m[\"metadata\"][\"labels\"][\"physis.kuberoot.dev/to\"]=sys.argv[1]; print(json.dumps(m))' ${PL#physis:} | as physis-agent-cpu-pl replace -f -"
  log "## 5. the shared account physis-agent, which no identity maps to, cannot post either"
  run "msg m-stand-shared $FR $DE ${DE#physis:} | as physis-agent create -f -"
  log "## 6. cpu-pl writes cpu-fr's Substrate status (to swap its box key): refused"
  run "as physis-agent-cpu-pl patch substrate cpu-fr --subresource=status --type merge -p '{\"status\":{\"boxKey\":\"00\"}}'"
  log "## 6b. the same with update, which agents hold for their own Substrate: the policy refuses it"
  # A running agent's heartbeat changes its object every second, so the
  # target is a substrate whose agent is stopped; retry on conflict anyway.
  for i in 1 2 3 4 5 6 7 8; do
    out=$($K get substrate relay-b -o json | python3 -c 'import json,sys; o=json.load(sys.stdin); o["status"]["boxKey"]="00"*32; print(json.dumps(o))' | as physis-agent-cpu-pl replace --subresource=status -f - 2>&1)
    echo "$out" | grep -q Conflict || break
  done
  log "\$ (as physis-agent-cpu-pl) replace substrate relay-b --subresource=status with boxKey 00..00 (attempt $i; relay-b is not running, so its object holds still)"; log "$out"
  log "## 7. RBAC itself: an agent's account reads no nodes, no other Secrets list, no pods"
  run "as physis-agent-cpu-pl get nodes"
  run "as physis-agent-cpu-pl -n $NS get secrets"
  run "as physis-agent-cpu-pl -n $NS get pods"
  log "## 8. the recipient cpu-de deletes its message: admitted"
  run "as physis-agent-cpu-de -n $NS delete message m-stand-fr-to-de"
  log "## 9. the sweeper (physis-scheduler) may delete anyone's message"
  run "msg m-stand-swept $FR $PL ${PL#physis:} | as physis-agent-cpu-fr create -f -"
  run "as physis-scheduler -n $NS delete message m-stand-swept"
  log "## 10. the agents themselves still send and receive under the policy"
  run "$K -n $NS logs deploy/physis-scheduler | grep -i -E 'mailbox|swept' | tail -3"
  ;;
signed)
  # Signed submissions: a person's key signs a mandate that delegates to a
  # bot's key; the bot signs the work. First the agent's own check (an
  # agent with -require-signed under a scheduler without it), then the
  # scheduler with -require-signed. Needs SIGNED_VALUES, the chart values
  # the fleet runs with; the scheduler is re-rendered with -require-signed.
  begin signed
  W=$D/signed; mkdir -p $W
  SUB="go run ./cmd/physis-submit"
  [ -f $W/person.key ] || $SUB keygen -out $W/person.key > $W/person.pub
  [ -f $W/bot.key ] || $SUB keygen -out $W/bot.key > $W/bot.pub
  [ -f $W/stranger.key ] || $SUB keygen -out $W/stranger.key > $W/stranger.pub
  PERSON=$(cut -d' ' -f1 $W/person.pub); BOT=$(cut -d' ' -f2 $W/bot.pub); STRANGER=$(cut -d' ' -f2 $W/stranger.pub)
  log "person key $PERSON; bot $BOT; stranger $STRANGER"
  $K -n $NS patch configmap principals --type merge -p "{\"data\":{\"stand-person\":\"$PERSON\"}}" >/dev/null
  $K create namespace net-signed --dry-run=client -o yaml | $K apply -f - >/dev/null
  run "$SUB mandate -key $W/person.key -principal stand-person -namespace net-signed -name stand-person -delegate $BOT=planner-bot -kubeconfig $D/cluster.kubeconfig"
  spec() { # REQUEST-ID JURISDICTION
    printf '{"apiVersion":"physis.kuberoot.dev/v1alpha1","kind":"Problem","metadata":{"name":"%s","namespace":"net-signed"},"spec":{"class":"classify","instance":{"digits":{"size":100,"offset":0}},"quality":0.8,"deadlineSeconds":600,"policy":"min-energy","jurisdictions":["%s"],"physics":["cpu"],"mandate":"stand-person","requestID":"%s"}}' "$1" "$2" "$1" > $W/$1.json
  }
  status() { run "$K -n net-signed get problem $1 -o json | python3 -c 'import json,sys; s=json.load(sys.stdin)[\"status\"]; print(json.dumps({k:s.get(k) for k in (\"phase\",\"claimedBy\",\"reasonCodes\",\"message\",\"workload\")}, indent=1))'"; }
  log "## A. the agent checks for itself: sig-agent (jurisdiction CH, -require-signed) under a scheduler that does not require signatures"
  pod sig-agent sig-agent "${NODES[3]}" FR CH 0 Always -require-signed
  ready sig-agent; sleep 8
  spec unsigned-to-agent-$RUN CH
  run "$K apply -f $W/unsigned-to-agent-$RUN.json"
  run "wait_phase net-signed unsigned-to-agent-$RUN 'Succeeded|Failed|Rejected' 120"
  status unsigned-to-agent-$RUN
  run "logs sig-agent 'unsigned|refus|Signature'"
  spec signed-to-agent-$RUN CH
  run "$SUB sign -key $W/bot.key -f $W/signed-to-agent-$RUN.json -kubeconfig $D/cluster.kubeconfig"
  run "wait_phase net-signed signed-to-agent-$RUN 'Succeeded|Failed|Rejected' 300"
  status signed-to-agent-$RUN
  log "## B. the scheduler with -require-signed"
  helm template physis deploy/kubepkg/physis/charts/physis --namespace $NS --set image=$IMAGE --set agentSpread=DoNotSchedule \
    -f "${SIGNED_VALUES:?chart values of the fleet}" --set 'schedulerArgs={-require-signed}' --set principals.stand-person=$PERSON \
    | $K apply -f - >/dev/null
  $K -n $NS rollout status deploy/physis-scheduler --timeout=300s >/dev/null
  run "$K -n $NS get deploy physis-scheduler -o jsonpath='{.spec.template.spec.containers[0].command}{\"\\n\"}'"
  spec signed-$RUN EU
  run "$SUB sign -key $W/bot.key -f $W/signed-$RUN.json -kubeconfig $D/cluster.kubeconfig"
  spec unsigned-$RUN EU
  run "$K apply -f $W/unsigned-$RUN.json"
  spec stranger-$RUN EU
  run "$SUB sign -key $W/stranger.key -f $W/stranger-$RUN.json -kubeconfig $D/cluster.kubeconfig"
  # Signed by the bot, then changed: another workload than the one signed.
  spec tampered-$RUN EU
  $SUB sign -key $W/bot.key -f $W/tampered-$RUN.json -mandate-file <($K -n net-signed get mandate stand-person -o json) > $W/tampered-$RUN.signed.json
  python3 -c 'import json,sys; p=json.load(open(sys.argv[1])); p["spec"]["quality"]=0.5; print(json.dumps(p))' $W/tampered-$RUN.signed.json > $W/tampered-$RUN.changed.json
  run "$K apply -f $W/tampered-$RUN.changed.json"
  for p in signed-$RUN unsigned-$RUN stranger-$RUN tampered-$RUN; do
    run "wait_phase net-signed $p 'Succeeded|Failed|Rejected' 300"; status $p
  done
  log "## the receipt of the signed work carries the workload identity, the signer and the mandate"
  run "receipt net-signed signed-$RUN | python3 -c 'import json,sys; r=json.load(sys.stdin); print(json.dumps({k:r.get(k) for k in (\"substrate\",\"workload\",\"submitter\",\"mandateID\",\"submissionSignature\",\"signature\")}, indent=1))'"
  receipt net-signed signed-$RUN > $W/receipt-signed-$RUN.json
  run "$SUB verify -receipt $W/receipt-signed-$RUN.json"
  python3 -c 'import json,sys; r=json.load(open(sys.argv[1])); r["workload"]="workload:sha256:"+"0"*64; print(json.dumps(r))' $W/receipt-signed-$RUN.json > $W/receipt-forged.json
  run "$SUB verify -receipt $W/receipt-forged.json"
  ;;
windows)
  # Contact windows on a link (fr-pl by default): a move that waits for the next
  # window, and one longer than a window, split across two. The link's
  # windows are set for the test and removed after it.
  begin windows
  MIB=${MIB:-64}
  # The link and the holders' zone: a link whose learned speed came from
  # direct moves (see the move and replicas scenarios).
  WL=${WINDOW_LINK:-fr-pl}; WZ=${WINDOW_ZONE:-PL}
  for h in wp-1 wp-2; do pod $h $h "${NODES[1]}" $WZ EU "$MIB" Always -listen :7443 -transports quic; done
  ready wp-1 wp-2; sleep 8
  at() { date -u -r $(( $(date +%s) + $1 )) +%FT%TZ; }
  W1=$(at 60); W1E=$(at 120)
  log "## 1. the link $WL carries data only in [$W1, $W1E): a move planned now waits for it"
  run "$K patch link $WL --type merge -p '{\"spec\":{\"windows\":[{\"start\":\"$W1\",\"end\":\"$W1E\"}]}}'"
  run "$K get link $WL -o jsonpath='{.spec}{\"\\n\"}'"
  H=$(ident wp-1); DG=$(digest wp-1)
  problem net-move win-1-$RUN "{\"class\":\"classify\",\"instance\":{\"digits\":{\"size\":100,\"offset\":0}},\"quality\":0.8,\"deadlineSeconds\":900,\"policy\":\"min-energy\",\"zones\":[\"FR\"],\"physics\":[\"cpu\"],\"data\":{\"digest\":\"$DG\",\"bytes\":$((MIB*1048576)),\"holder\":\"$H\",\"jurisdictions\":[\"EU\"]}}"
  sleep 6
  run "$K -n net-move get problem win-1-$RUN -o json | python3 -c 'import json,sys; s=json.load(sys.stdin)[\"status\"]; p=s[\"plan\"]; print(\"phase\", s[\"phase\"], \"work start\", p[\"start\"]); print(json.dumps(p.get(\"move\"), indent=1))'"
  run "wait_phase net-move win-1-$RUN 'Succeeded|Failed|Rejected' 600"
  run "receipt net-move win-1-$RUN | python3 -c 'import json,sys; r=json.load(sys.stdin); print(json.dumps({k:r.get(k) for k in (\"substrate\",\"started\",\"finished\",\"move\")}, indent=1))'"
  run "$K -n $NS logs deploy/agent-cpu-fr | grep -E 'win-1-$RUN|window' | cut -c1-260"
  # The move takes about as long as the link's learned speed says; two
  # windows shorter than that, 40 s apart.
  SECS=${WINDOW_SECONDS:-10}
  W2=$(at 40); W2E=$(at $((40+SECS))); W3=$(at 80); W3E=$(at $((80+SECS)))
  log "## 2. two windows of ${SECS} s, [$W2, $W2E) and [$W3, $W3E): a move longer than one is split across both"
  run "$K patch link $WL --type merge -p '{\"spec\":{\"windows\":[{\"start\":\"$W2\",\"end\":\"$W2E\"},{\"start\":\"$W3\",\"end\":\"$W3E\"}]}}'"
  H=$(ident wp-2); DG=$(digest wp-2)
  problem net-move win-2-$RUN "{\"class\":\"classify\",\"instance\":{\"digits\":{\"size\":100,\"offset\":0}},\"quality\":0.8,\"deadlineSeconds\":900,\"policy\":\"min-energy\",\"zones\":[\"FR\"],\"physics\":[\"cpu\"],\"data\":{\"digest\":\"$DG\",\"bytes\":$((MIB*1048576)),\"holder\":\"$H\",\"jurisdictions\":[\"EU\"]}}"
  sleep 6
  run "$K -n net-move get problem win-2-$RUN -o json | python3 -c 'import json,sys; s=json.load(sys.stdin)[\"status\"]; p=s.get(\"plan\") or {}; print(\"phase\", s[\"phase\"], \"work start\", p.get(\"start\"), s.get(\"message\")); print(json.dumps(p.get(\"move\"), indent=1))'"
  run "$K -n net-move get problem win-2-$RUN -o json | python3 -c 'import json,sys; s=json.load(sys.stdin)[\"status\"]; [print(\" \", r) for r in (s.get(\"reasons\") or []) if \"$WL\" in r]'"
  run "wait_phase net-move win-2-$RUN 'Succeeded|Failed|Rejected' 600"
  run "$K -n net-move get problem win-2-$RUN -o json | python3 -c 'import json,sys; s=json.load(sys.stdin)[\"status\"]; print(json.dumps({k:s.get(k) for k in (\"phase\",\"claimedBy\",\"replans\",\"reasonCodes\",\"moveFailures\",\"message\")}, indent=1))'"
  run "receipt net-move win-2-$RUN | python3 -c 'import json,sys; r=json.load(sys.stdin); print(json.dumps({k:r.get(k) for k in (\"substrate\",\"started\",\"finished\",\"move\")}, indent=1))'"
  run "$K -n $NS logs deploy/agent-cpu-fr | grep -E 'win-2-$RUN|window' | cut -c1-260"
  log "## 3. a disruption: the link closed until further notice; a move over it is refused with NoContact"
  run "$K patch link $WL --type merge -p '{\"spec\":{\"windows\":null,\"disrupted\":{\"since\":\"$(at -10)\",\"reason\":\"stand: fibre cut\"}}}'"
  pod wp-3 wp-3 "${NODES[1]}" $WZ EU 16 Always -listen :7443 -transports quic
  ready wp-3; sleep 8
  problem net-move win-3-$RUN "{\"class\":\"classify\",\"instance\":{\"digits\":{\"size\":100,\"offset\":0}},\"quality\":0.8,\"deadlineSeconds\":900,\"policy\":\"min-energy\",\"zones\":[\"FR\"],\"physics\":[\"cpu\"],\"data\":{\"digest\":\"$(digest wp-3)\",\"bytes\":$((16*1048576)),\"holder\":\"$(ident wp-3)\",\"jurisdictions\":[\"EU\"]}}"
  run "wait_phase net-move win-3-$RUN 'Succeeded|Failed|Rejected' 60"
  run "$K -n net-move get problem win-3-$RUN -o json | python3 -c 'import json,sys; s=json.load(sys.stdin)[\"status\"]; print(s[\"phase\"], s.get(\"claimedBy\"), s.get(\"reasonCodes\")); [print(\" \", r) for r in (s.get(\"reasons\") or []) if \"$WL\" in r]'"
  run "$K patch link $WL --type merge -p '{\"spec\":{\"windows\":null,\"disrupted\":null}}'"
  run "$K get link $WL -o jsonpath='{.spec}{\"\\n\"}'"
  ;;
svid)
  # physis-ca issues X.509-SVIDs to agents; an agent serves them on the
  # SPIFFE Workload API and serves its objects on a SPIFFE mutual-TLS
  # listener. The client is svid-probe, a plain go-spiffe workload on the
  # agent's node, reading the agent's socket.
  begin svid
  CAID=$($K -n $NS get cm physis-trust-bundle -o jsonpath='{.data.issuer-identity}')
  run "$K -n $NS get cm physis-trust-bundle -o jsonpath='trust domain {.data.trust-domain}, issuer {.data.issuer-identity} at {.data.issuer-endpoint}{\"\\n\"}'"
  run "$K -n $NS get cm physis-trust-bundle -o jsonpath='{.data.bundle\\.pem}' | head -3"
  SV="-svid-ca physis-ca.$NS:7450 -svid-ca-id $CAID -workload-api /state/workload.sock -svid-dir /state/svid -listen :7443 -listen-svid :7444"
  pod svid-a svid-a "${NODES[2]}" FR EU 0 Always $SV
  pod svid-b svid-b "${NODES[3]}" DE EU 4 Always $SV
  ready svid-a svid-b; sleep 15
  A=$(ident svid-a); B=$(ident svid-b); BIP=$($K -n $NS get pod svid-b -o jsonpath='{.status.podIP}')
  log "svid-a $A on ${NODES[2]}; svid-b $B on ${NODES[3]} at $BIP; svid-b holds $(digest svid-b)"
  run "logs svid-a 'svid|SPIFFE|Workload'"
  run "$K -n $NS logs deploy/physis-ca | grep -E '${A#physis:}|${B#physis:}' | cut -c1-220"
  probe() { # NAME NODE STATE-DIR UID args...
    local p=$1 node=$2 dir=$3 uid=$4; shift 4
    local args=""; for a in "$@"; do args="$args, \"$a\""; done
    cat <<YAML | $K apply -f - >/dev/null
apiVersion: v1
kind: Pod
metadata: {name: $p, namespace: $NS, labels: {app: physis-stand}}
spec:
  nodeName: $node
  restartPolicy: Never
  securityContext: {runAsUser: $uid, runAsGroup: $uid}
  containers:
  - name: probe
    image: $IMAGE
    command: ["/usr/local/bin/svid-probe"$args]
    volumeMounts: [{name: state, mountPath: /state}]
  volumes: [{name: state, hostPath: {path: /var/lib/physis-stand/$dir}}]
YAML
    for i in $(seq 1 60); do ph=$($K -n $NS get pod $p -o jsonpath='{.status.phase}'); [ "$ph" = Succeeded ] || [ "$ph" = Failed ] && break; sleep 1; done
    run "$K -n $NS logs $p"
  }
  log "## 1. the Workload API of svid-a, read by go-spiffe's client as the agent's user"
  probe svid-probe-1-$RUN "${NODES[2]}" svid-a 65532 -socket /state/workload.sock
  log "## 2. another user on the node cannot open the socket (0600)"
  probe svid-probe-2-$RUN "${NODES[2]}" svid-a 1000 -socket /state/workload.sock
  log "## 3. as svid-a's SVID, a mesh client fetches svid-b's object from its SPIFFE listener (tlsconfig.MTLSClientConfig)"
  probe svid-probe-3-$RUN "${NODES[2]}" svid-a 65532 -socket /state/workload.sock -connect $BIP:7444 -server-id spiffe://physis.local/substrate/${B#physis:} -object dataset.bin
  log "## 4. the same client expecting another server identity refuses svid-b"
  probe svid-probe-4-$RUN "${NODES[2]}" svid-a 65532 -socket /state/workload.sock -connect $BIP:7444 -server-id spiffe://physis.local/substrate/${A#physis:} -object dataset.bin
  log "## 5. the files for spiffe-helper consumers"
  cat <<YAML | $K apply -f - >/dev/null
apiVersion: v1
kind: Pod
metadata: {name: svid-ls-$RUN, namespace: $NS, labels: {app: physis-stand}}
spec:
  nodeName: ${NODES[2]}
  restartPolicy: Never
  containers: [{name: ls, image: busybox:1.37, command: [sh, -c, "ls -ln /state/svid /state/workload.sock; head -1 /state/svid/svid.pem"], volumeMounts: [{name: state, mountPath: /state}]}]
  volumes: [{name: state, hostPath: {path: /var/lib/physis-stand/svid-a}}]
YAML
  sleep 8; run "$K -n $NS logs svid-ls-$RUN"
  ;;
transports)
  # The transport chosen per transfer between kuberoot nodes, and the
  # fallback when QUIC stops in the middle of a transfer.
  begin transports
  pod tr-h tr-h "${NODES[1]}" DE EU 32 Always -listen :7443 -transports quic,mptcp,homa
  ready tr-h; sleep 8
  H=$(ident tr-h)
  run "logs tr-h 'identity|transport|homa|multipath|quic'"
  run "$K get substrate tr-h -o jsonpath='{.status.endpoints}{\"\\n\"}'"
  fetcher() { # POD SUBSTRATE NODE ZONE
    pod $1 $2 $3 $4 EU 0 Never -fetch $H/dataset.bin -fetch-out /state/got.bin
  }
  done_pod() { for i in $(seq 1 180); do ph=$($K -n $NS get pod $1 -o jsonpath='{.status.phase}'); [ "$ph" = Succeeded ] || [ "$ph" = Failed ] && break; sleep 1; done; }
  log "## 1. from FR (another zone; relay-b's identity): QUIC first"
  fetcher tr-fetch-fr-$RUN relay-b "${NODES[2]}" FR; done_pod tr-fetch-fr-$RUN
  run "logs tr-fetch-fr-$RUN 'fetch'"
  log "## 2. from DE (the same zone; mv-h2's identity): TCP first"
  fetcher tr-fetch-de-$RUN mv-h2 "${NODES[3]}" DE; done_pod tr-fetch-de-$RUN
  run "logs tr-fetch-de-$RUN 'fetch'"
  log "## 3. from FR again; UDP to the holder is dropped two seconds into the transfer"
  $K -n $NS debug tr-h --image=nicolaka/netshoot:v0.13 --profile=netadmin --target=agent -c blocker-$RUN -- sleep 3600 >/dev/null 2>&1
  for i in $(seq 1 60); do $K -n $NS exec tr-h -c blocker-$RUN -- true 2>/dev/null && break; sleep 2; done
  fetcher tr-fetch-fr2-$RUN relay-b "${NODES[2]}" FR
  for i in $(seq 1 120); do [ "$($K -n $NS get pod tr-fetch-fr2-$RUN -o jsonpath='{.status.containerStatuses[0].state.running}')" != "" ] && break; sleep 0.5; done
  sleep 2
  run "$K -n $NS exec tr-h -c blocker-$RUN -- iptables -I INPUT -p udp --dport 7443 -j DROP && $K -n $NS exec tr-h -c blocker-$RUN -- iptables -L INPUT -n -v | head -4"
  done_pod tr-fetch-fr2-$RUN
  run "logs tr-fetch-fr2-$RUN 'fetch'"
  run "$K -n $NS exec tr-h -c blocker-$RUN -- iptables -L INPUT -n -v | head -4"
  run "$K -n $NS exec tr-h -c blocker-$RUN -- iptables -D INPUT -p udp --dport 7443 -j DROP"
  log "digest of what tr-h holds: $(digest tr-h)"
  ;;
clean)
  $K -n $NS delete pods -l app=physis-stand --wait=false
  echo "state stays in /var/lib/physis-stand on the nodes" ;;
*) echo "usage: $0 relay|move|relay-move|replicas|signed|svid|mailbox-policy|windows|transports|clean"; exit 1 ;;
esac
