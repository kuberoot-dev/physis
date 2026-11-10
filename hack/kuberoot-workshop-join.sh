#!/usr/bin/env bash
# Brings the four kuberoot VMs of the workshop tenant (vm-instance-p1..p4)
# back into one cluster after a boot. The nodes run from their media and
# keep no state, so every boot starts four single-node clusters: p1 stays
# the control plane, p2..p4 join it with JoinTickets. Port-forwards from
# this machine: the node APIs at 50021..50024 and p1's API server at 16443;
# D/cluster.kubeconfig is written for the latter.
#   D=out/workshop hack/kuberoot-workshop-join.sh forward|join
set -euo pipefail
cd "$(dirname "$0")/.."
D=${D:-out/workshop}; NS=${KUBEROOT_NS:-tenant-physis}
export KUBECONFIG=${KUBECONFIG_WORKSHOP:-$HOME/workshop.txt}
node() { kubectl --kubeconfig $D/trust/admin.kubeconfig --server "https://127.0.0.1:$1" "${@:2}"; }
case "${1:-}" in
  forward)
    for pid in $D/pf-*.pid; do [ -f "$pid" ] && kill "$(cat "$pid")" 2>/dev/null || true; done
    virtctl --context admin@workshop -n $NS port-forward vmi/vm-instance-p1 16443:6443 > $D/pf-api.log 2>&1 &
    echo $! > $D/pf-api.pid
    for i in 1 2 3 4; do
      virtctl --context admin@workshop -n $NS port-forward vmi/vm-instance-p$i 5002$i:50000 > $D/pf-p$i.log 2>&1 &
      echo $! > $D/pf-p$i.pid
    done
    sleep 3 ;;
  join)
    node 50021 get kubeconfig admin -o jsonpath='{.kubeconfig}' \
      | sed 's#server: https://127.0.0.1:6443#server: https://127.0.0.1:16443#' > $D/cluster.kubeconfig
    for i in 2 3 4; do
      name=$(node 5002$i get osconfigs -o jsonpath='{.items[0].status.hostname}')
      printf 'apiVersion: node.kuberoot.dev/v1alpha1\nkind: JoinTicket\nmetadata: {name: %s}\nspec: {nodeName: %s}\n' "$name" "$name" \
        | node 50021 create -f - -o jsonpath='{.status.membership}' > $D/membership-$name.yaml
      node 5002$i apply -f $D/membership-$name.yaml
    done
    kubectl --kubeconfig $D/cluster.kubeconfig get nodes -o wide ;;
  *) echo "usage: $0 forward|join"; exit 1 ;;
esac
