#!/usr/bin/env bash
# prep: hack/demos/live/net-move.sh prep (holder mv-h with 256 MiB on node 1)
set -uo pipefail; cd "$(dirname "$0")/../../.."; . hack/demos/live/net.sh
MIB=${MIB:-256}
if [ "${1:-}" = prep ]; then
  pod mv-h mv-h "${NODES[1]}" DE EU "$MIB" Always -listen :7443 -transports quic
  ready mv-h; exit 0
fi
quiet "kubectl create namespace net-move"
P=big-$RUN; H=$(ident mv-h); DG=$(digest mv-h)
cat > out/live/$P.yaml <<YAML
apiVersion: physis.kuberoot.dev/v1alpha1
kind: Problem
metadata: {name: $P, namespace: net-move}
spec:
  class: classify
  instance: {digits: {size: 100, offset: 0}}
  quality: 0.8
  deadlineSeconds: 900
  policy: min-energy
  zones: [FR]
  physics: [cpu]
  data: {digest: "$DG", bytes: $((MIB*1048576)), holder: "$H", jurisdictions: [EU]}
YAML
say "Набор данных в $MIB МиБ назван по содержимому и держится в Германии. Считать разрешено только во Франции."
show "kubectl apply -f out/live/$P.yaml; kubectl -n net-move get problem $P -o json | jq '.spec.data | {digest: .digest[0:23], bytes, holder: .holder[0:26]}'"
sleep 4
say "В плане появился шаг перевозки: откуда, куда, по какой связи и за сколько секунд по прогнозу."
show "kubectl -n net-move get problem $P -o json | jq '.status.plan | {substrate, zone, move: (.move | {fromSubstrate, toSubstrate, link, seconds, joules})}'"
for i in $(seq 1 120); do [ -n "$(kubectl -n net-move get problem $P -o jsonpath='{.status.claimedBy}')" ] && break; sleep 0.5; done
sleep 4
say "Получатель взял задачу и везёт данные. Посреди перевозки под держателя удаляют."
show "kubectl get substrate mv-h -o jsonpath='{.status.endpoints[0].address}{\"\\n\"}'; kubectl -n physis-system delete pod mv-h --wait=true"
sleep 8
pod mv-h mv-h "${NODES[1]}" DE EU "$MIB" Always -listen :7443 -transports quic
ready mv-h; sleep 3
say "Держатель вернулся с тем же ключом и теми же данными, но на новом адресе. Получатель находит его по идентичности и докачивает."
show "kubectl get substrate mv-h -o jsonpath='{.status.endpoints[0].address}{\"\\n\"}'"
show "timeout 300 kubectl --context=kuberoot -n net-move get problem $P -w -o custom-columns=NAME:.metadata.name,PHASE:.status.phase,SUBSTRATE:.status.claimedBy | awk '{print} /Succeeded|Failed/ {exit}'"
say "Квитанция записывает перевозку: сколько байт, каким транспортом и сколько было повторных попыток."
R=$(kubectl -n net-move get problem $P -o jsonpath='{.status.result.receipt}')
show "kubectl -n net-move get receipt $R -o json | jq '.spec | {substrate, dataDigest: .dataDigest[0:23], move}'"
