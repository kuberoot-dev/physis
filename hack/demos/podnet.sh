#!/usr/bin/env bash
# Screencast: pod network and Services by identity on kuberoot, with physis-netd in place of kube-proxy and the CNI.
set -euo pipefail; cd "$(dirname "$0")/../.."; . hack/demos/lib.sh
D=${D:-out/workshop-net}
nodeapi() { kubectl --kubeconfig $D/trust/admin.kubeconfig --server https://127.0.0.1:$1 "${@:2}"; }
say "Two kuberoot nodes booted with kuberoot.pod-network=none: physis-netd is the node's network"
show "k get nodes -o custom-columns=NAME:.metadata.name,OS:.status.nodeInfo.osImage,PODS:.spec.podCIDR"
show "nodeapi 50021 get nodeservices | grep -E 'NAME|netd|kube-proxy'"
say "The kernel has no WireGuard: the tunnel between the nodes is userspace, keyed by the nodes' identities"
show "nodeapi 50022 get --raw /apis/node.kuberoot.dev/v1alpha1/nodeservices/physis-netd/log | grep -E 'tunnel|conflist' | tail -4 | cut -c12-90"
say "The end-to-end test on these two nodes"
show "grep -E '^(PASS|FAIL|# [0-9]|## [0-9])' results/netd-kuberoot.txt | cut -c1-78"
