#!/usr/bin/env bash
# New physis-net VMs only; run once from the builder after both node APIs boot.
set -euo pipefail
cd /work/captures
export PATH=/work/bin:$PATH
A=${1:?control plane IP}; B=${2:?worker IP}
D=out/live/net
mkdir -p "$D/trust"
cp /work/trust/admin.kubeconfig "$D/trust/"
node() { local ip=$1; shift; kubectl --context=kuberoot --kubeconfig "$D/trust/admin.kubeconfig" --server "https://$ip:50000" "$@"; }
for ip in "$A" "$B"; do
  for n in $(seq 1 60); do
    node "$ip" get osconfigs >/dev/null 2>&1 && break
    sleep 2
  done
done
node "$A" get kubeconfig admin -o jsonpath='{.kubeconfig}' |
  sed "s#server: https://127.0.0.1:6443#server: https://$A:6443#" > "$D/cluster.kubeconfig"
name=$(node "$B" get osconfigs -o jsonpath='{.items[0].status.hostname}')
printf 'apiVersion: node.kuberoot.dev/v1alpha1\nkind: JoinTicket\nmetadata: {name: %s}\nspec: {nodeName: %s}\n' "$name" "$name" |
  node "$A" create -f - -o jsonpath='{.status.membership}' > "$D/membership-$name.yaml"
node "$B" apply -f "$D/membership-$name.yaml"
printf '\n- %s: physis-net worker %s joined control plane %s.\n' "$(date -u +%FT%TZ)" "$name" "$A" >> SESSION_LOG.md
for n in $(seq 1 90); do
  count=$(kubectl --context=kuberoot --kubeconfig "$D/cluster.kubeconfig" get nodes --no-headers | wc -l)
  [ "$count" -eq 2 ] && break
  sleep 2
done
kubectl --context=kuberoot --kubeconfig "$D/cluster.kubeconfig" wait --for=condition=Ready nodes --all --timeout=300s
kubectl --context=kuberoot --kubeconfig "$D/cluster.kubeconfig" get nodes -o wide
