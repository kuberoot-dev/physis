#!/usr/bin/env bash
# The physis-net cluster (two kuberoot nodes booted with
# kuberoot.pod-network=none): API at :16463, node APIs at :50041 and :50042.
# prep: KEEP=1 run of hack/physis-net-e2e.sh in namespace physis-net-demo.
set -uo pipefail; cd "$(dirname "$0")/../../.."
D=out/live/net; . hack/demos/live/lib.sh
nodeapi() {
  local server="https://127.0.0.1:$1"
  [ "$1" != 50041 ] || server=${PN1_NODE_API:-$server}
  [ "$1" != 50042 ] || server=${PN2_NODE_API:-$server}
  kubectl --kubeconfig $D/trust/admin.kubeconfig --server "$server" "${@:2}"
}
NSD=physis-net-demo
if [ "${1:-}" = prep ]; then
  sed -e 's@K="kubectl @K="kubectl --context=kuberoot @' \
      -e 's@go build -o out/netd/physis-netd-host ./cmd/physis-netd@cp /work/live-built/usr/local/bin/physis-netd out/netd/physis-netd-host@' \
      hack/physis-net-e2e.sh > hack/physis-net-live-prebuilt.sh
  NS=$NSD KEEP=1 OUT=out/live/netd-e2e-prep.txt KUBECONFIG=$KUBECONFIG bash hack/physis-net-live-prebuilt.sh; exit $?
fi
eval "$(sed -n '/^claim()/,/^idof()/p; /^pod() {/,/^}/p' hack/physis-net-e2e.sh)"
K=kubectl; NS=$NSD; W=out/netd/k8s-e2e; IMAGE=busybox:1.37
A=$(kubectl get nodes -o jsonpath='{.items[0].metadata.name}'); B=$(kubectl get nodes -o jsonpath='{.items[1].metadata.name}')
say "Два узла kuberoot загружены с kuberoot.pod-network=none. Сеть подов и сервисы им даёт physis-netd."
show "kubectl get nodes -o custom-columns=NAME:.metadata.name,STATUS:.status.conditions[-1].type,PODS:.spec.podCIDR"
show "kubectl --kubeconfig $D/trust/admin.kubeconfig --server $PN1_NODE_API get nodeservices | grep -E 'NAME|netd|kube-proxy|flannel|cilium'"
say "В ядре нет WireGuard, поэтому туннель между узлами работает в пространстве пользователя, а ключи у него — ключи узлов."
show "kubectl --kubeconfig $D/trust/admin.kubeconfig --server $PN2_NODE_API get --raw /apis/node.kuberoot.dev/v1alpha1/nodeservices/physis-netd/log | grep -E 'tunnel|WireGuard' | tail -3 | fold -s -w 98"
show "kubectl -n $NSD get pods -o custom-columns=POD:.metadata.name,NODE:.spec.nodeName,IP:.status.podIP"
WP=$(kubectl -n $NSD get pods -l app=web -o jsonpath='{.items[0].metadata.name}')
WEB=$(kubectl -n $NSD get pod $WP -o jsonpath='{.status.podIP}')
WEBCLUSTER=$(kubectl -n $NSD get service web -o jsonpath='{.spec.clusterIP}')
say "Клиент из ЕС на другом узле обращается к веб-поду напрямую, через ClusterIP и по имени DNS."
show "kubectl -n $NSD exec client-eu -- wget -T3 -qO- http://$WEB:8080/who"
show "kubectl -n $NSD exec client-eu -- wget -T3 -qO- http://$WEBCLUSTER/who"
show "kubectl -n $NSD exec client-eu -- wget -T3 -qO- http://web.$NSD.svc.cluster.local/who"
WEBID=$(kubectl -n $NSD get svc web-id -o jsonpath='{.spec.clusterIP}')
say "Сервис web-id указывает не на поды, а на идентичность. Переносим её на другой узел: старый под удалён, новый запущен с тем же ключом."
show "kubectl -n $NSD get svc web-id -o json | jq -M '{name:.metadata.name, clusterIP:.spec.clusterIP,
 identity:.metadata.annotations[\"physis.kuberoot.dev/identity\"],
 selector:(.spec.selector // \"none\")}'"
other=$A; [ "$(kubectl -n $NSD get pod $WP -o jsonpath='{.spec.nodeName}')" = "$A" ] && other=$B
NEW=web-$(date +%H%M)
quiet "kubectl -n $NSD delete pod $WP --wait"
pod $NEW "$other" web claim-web '{"jurisdictions":["EU"]}' web
kubectl -n $NSD wait --for=condition=Ready pod/$NEW --timeout=300s >/dev/null; sleep 5
show "kubectl -n $NSD get pods -l app=web -o custom-columns=POD:.metadata.name,NODE:.spec.nodeName,IP:.status.podIP"
show "kubectl -n $NSD exec client-eu -- wget -T3 -qO- http://$WEBID/who"
say "На идентичности политика: только ЕС. Клиент из Великобритании получает отказ."
show "kubectl -n $NSD exec client-uk -- wget -T3 -qO- http://$WEBID/who 2>&1 || echo refused"
