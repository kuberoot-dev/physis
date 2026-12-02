#!/usr/bin/env bash
# prep: hack/demos/live/net-spiffe.sh prep (agents svid-a and svid-b with SVIDs)
set -uo pipefail; cd "$(dirname "$0")/../../.."; . hack/demos/live/net.sh
CAID=$(kubectl -n $NS get cm physis-trust-bundle -o jsonpath='{.data.issuer-identity}')
SV="-svid-ca physis-ca.$NS:7450 -svid-ca-id $CAID -workload-api /state/workload.sock -svid-dir /state/svid -listen :7443 -listen-svid :7444"
if [ "${1:-}" = prep ]; then
  pod svid-a svid-a "${NODES[2]}" FR EU 0 Always $SV
  pod svid-b svid-b "${NODES[1]}" DE EU 4 Always $SV
  ready svid-a svid-b; exit 0
fi
A=$(ident svid-a); B=$(ident svid-b); BIP=$(kubectl -n $NS get pod svid-b -o jsonpath='{.status.podIP}')
SOCKET_UID=$(kubectl -n "$NS" exec svid-a -c agent -- stat -c %u /state/workload.sock)
probe() { # NAME UID args...
  local p=$1-$RUN uid=$2; shift 2
  local args=""; for a in "$@"; do args="$args, \"$a\""; done
  cat <<YAML | kubectl apply -f - >/dev/null
apiVersion: v1
kind: Pod
metadata: {name: $p, namespace: $NS, labels: {app: physis-stand}}
spec:
  nodeName: ${NODES[2]}
  restartPolicy: Never
  securityContext: {runAsUser: $uid, runAsGroup: $uid}
  containers:
  - name: probe
    image: $IMAGE
    command: ["/usr/local/bin/svid-probe"$args]
    volumeMounts: [{name: state, mountPath: /state}]
  volumes: [{name: state, hostPath: {path: /var/lib/physis-stand/svid-a}}]
YAML
  for i in $(seq 1 60); do ph=$(kubectl -n $NS get pod $p -o jsonpath='{.status.phase}'); [ "$ph" = Succeeded ] || [ "$ph" = Failed ] && break; sleep 1; done
}
say "physis-ca — удостоверяющий центр домена доверия physis.local. Он выдаёт сертификаты SPIFFE идентичностям physis."
show "kubectl -n physis-system get cm physis-trust-bundle -o jsonpath='trust domain {.data.trust-domain}, issuer {.data.issuer-identity}{\"\\n\"}' | cut -c1-98"
show "kubectl -n physis-system logs deploy/physis-ca | grep -E '${A#physis:}' | cut -c21-118 | tail -2"
say "Обычный клиент go-spiffe на узле агента svid-a читает сертификат из его сокета Workload API."
show "kubectl -n physis-system exec svid-a -c agent -- stat -c 'socket owner=%u mode=%a' /state/workload.sock"
probe svid-probe-1 "$SOCKET_UID" -socket /state/workload.sock
show "kubectl -n physis-system logs svid-probe-1-$RUN | grep -o -E '^svid [^ ]+|notAfter [^ ]+' | cut -c1-98"
say "С этим сертификатом клиент сетки забирает объект у svid-b через его слушатель SPIFFE."
probe svid-probe-3 "$SOCKET_UID" -socket /state/workload.sock -connect $BIP:7444 -server-id spiffe://physis.local/substrate/${B#physis:} -object dataset.bin
show "kubectl -n physis-system logs svid-probe-3-$RUN | grep -E '200 OK|sha256' | fold -w 98"
say "Если клиент ждёт собеседника с другим именем, он отвергает svid-b."
probe svid-probe-4 "$SOCKET_UID" -socket /state/workload.sock -connect $BIP:7444 -server-id spiffe://physis.local/substrate/${A#physis:} -object dataset.bin
show "kubectl -n physis-system logs svid-probe-4-$RUN | grep -o 'unexpected ID.*' | cut -c1-98"
