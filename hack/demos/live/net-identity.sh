#!/usr/bin/env bash
# prep: D=out/live/edge hack/demos/live/net-identity.sh prep (starts B, A and C)
set -uo pipefail; cd "$(dirname "$0")/../../.."; . hack/demos/live/net.sh
eval "$(sed -n '/^IMAGE=/,/^nodes=/p' hack/cluster-features.sh | sed 's/^K=.*//')"
K=kubectl
nodes=($(kubectl get nodes -o jsonpath='{.items[*].metadata.name}'))
if [ "${1:-}" = prep ]; then
  agent_pod id-b-de DE EU "${nodes[1]}" -physics cpu -listen :7443 -object-jurisdictions EU
  agent_pod id-a-fr FR EU "${nodes[2]}" -physics cpu
  agent_pod id-c-gb GB UK "${nodes[0]}" -physics cpu
  for p in id-b-de id-a-fr id-c-gb; do kubectl -n physis-system wait --for=condition=Ready pod/$p --timeout=300s; done
  exit 0
fi
fetch() { # who zone jurisdiction node
  kubectl -n physis-system delete pod $1-fetch --ignore-not-found --wait=true >/dev/null 2>&1
  POD=$1-fetch agent_pod $1 $2 $3 $4 -physics cpu -fetch "$ID/dataset.bin" -fetch-out /state/got.bin
  for i in $(seq 1 90); do kubectl -n physis-system logs $1-fetch -c agent 2>/dev/null | grep -q -E 'fetched|refused|fetch:' && break; sleep 2; done
}
say "Подложка B в Германии держит набор данных в 3 МиБ, который можно отдавать только в ЕС. Её адрес — её ключ."
show "kubectl get substrate id-b-de -o custom-columns=NAME:.metadata.name,ZONE:.spec.zone,JURISDICTION:.spec.jurisdiction,KEY:.status.publicKey"
show "physis-identity-addr \$(kubectl get substrate id-b-de -o jsonpath='{.status.publicKey}')"
ID=$(ident id-b-de)
say "Адрес разрешается в конечные точки, которые B сама публикует. Адреса подов меняются, ключ остаётся."
show "kubectl get substrate id-b-de -o json | jq -M -c '.status.endpoints[]'"
say "Агент A из Франции на другом узле забирает набор по адресу. TLS привязан к ключу, хеш данных проверяется."
fetch id-a-fr FR EU "${nodes[2]}"
show "kubectl -n physis-system get pods id-b-de id-a-fr-fetch id-c-gb -o custom-columns=POD:.metadata.name,NODE:.spec.nodeName,IP:.status.podIP"
show "kubectl -n physis-system logs id-a-fr-fetch -c agent | grep -E 'fetched|fetch:' | sed 's/^....................//' | fold -s -w 98"
say "Агент C из Великобритании просит тот же набор. Держатель B отказывает по политике для идентичности C."
fetch id-c-gb GB UK "${nodes[0]}"
show "kubectl -n physis-system logs id-c-gb-fetch -c agent | grep -E 'refused|fetch' | sed 's/^....................//' | fold -s -w 98"
