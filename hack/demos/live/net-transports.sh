#!/usr/bin/env bash
# prep: hack/demos/live/net-transports.sh prep (holder tr-h in DE; fetchers use
# the identities relay-b (FR) and mv-h (DE) from net-relay and net-move)
set -uo pipefail; cd "$(dirname "$0")/../../.."; . hack/demos/live/net.sh
if [ "${1:-}" = prep ]; then
  pod tr-h tr-h "${NODES[1]}" DE EU 32 Always -listen :7443 -transports quic,mptcp,homa
  ready tr-h
  kubectl -n $NS debug tr-h --image=nicolaka/netshoot:v0.13 --profile=netadmin --target=agent -c blocker -- sleep 36000 >/dev/null 2>&1
  for i in $(seq 1 60); do kubectl -n $NS exec tr-h -c blocker -- true 2>/dev/null && break; sleep 2; done
  exit 0
fi
H=$(ident tr-h)
fetcher() { pod $1 $2 $3 $4 EU 0 Never -fetch $H/dataset.bin -fetch-out /state/got.bin
  for i in $(seq 1 180); do ph=$(kubectl -n $NS get pod $1 -o jsonpath='{.status.phase}'); [ "$ph" = Succeeded ] || [ "$ph" = Failed ] && break; sleep 1; done; }
say "Держатель запущен с -transports quic,mptcp,homa и публикует только то, что поднялось на этом узле."
show "kubectl -n physis-system logs tr-h -c agent | grep -E 'transport|homa|multipath|mptcp' | cut -c21-118 | head -4"
show "kubectl get substrate tr-h -o json | jq -c '.status.endpoints[] | {transport, address}'"
say "Получатель из Франции, то есть из другой зоны, сначала пробует QUIC и объясняет выбор."
fetcher tr-fr-$RUN relay-b "${NODES[2]}" FR
show "kubectl -n physis-system logs tr-fr-$RUN -c agent | grep fetched | cut -c21-260 | fold -w 98"
say "Получатель из той же зоны, Германии, начинает с TCP."
fetcher tr-de-$RUN mv-h "${NODES[0]}" DE
show "kubectl -n physis-system logs tr-de-$RUN -c agent | grep fetched | cut -c21-260 | fold -w 98"
say "Теперь UDP к держателю отбрасывается. Французский получатель ждёт QUIC, не дожидается и откатывается на TCP."
show "kubectl -n physis-system exec tr-h -c blocker -- iptables -I INPUT -p udp --dport 7443 -j DROP"
fetcher tr-fr2-$RUN relay-b "${NODES[2]}" FR
show "kubectl -n physis-system logs tr-fr2-$RUN -c agent | grep -E 'fetch' | cut -c21-260 | fold -w 98"
show "kubectl -n physis-system exec tr-h -c blocker -- iptables -L INPUT -n -v | head -3 | cut -c1-98"
quiet "kubectl -n physis-system exec tr-h -c blocker -- iptables -D INPUT -p udp --dport 7443 -j DROP"
