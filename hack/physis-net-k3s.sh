#!/usr/bin/env bash
# A two-node Kubernetes (k3s) on two Linux machines with physis-netd and
# physis-cni as its only pod network and service router: k3s runs with no
# flannel, no kube-proxy and no network policy controller, and physis-netd
# runs on each machine as a transient systemd unit with the cluster's
# kubeconfig. This is the stand hack/physis-net-e2e.sh runs against when no
# kuberoot cluster is at hand.
#
#   hack/physis-net-k3s.sh up       install k3s (server on A, agent on B) and physis networking
#   hack/physis-net-k3s.sh netd     (re)deploy physis-netd and physis-cni only
#   hack/physis-net-k3s.sh forward  forward the API server to localhost:16443 (background)
#   hack/physis-net-k3s.sh down     stop physis-netd, uninstall k3s, remove what physis-netd made
set -euo pipefail
cd "$(dirname "$0")/.."
SSHCFG=${SSHCFG:-$HOME/.ssh/config.physis}
A=${A:-lnx1}; B=${B:-lnx2}
on() { local h=$1; shift; ssh -F "$SSHCFG" "$h" "$@"; }
ipof() { on "$1" "ip -4 -o addr show scope global | awk '{print \$4}' | cut -d/ -f1 | head -1"; }
A_IP=${A_IP:-$(ipof "$A")}; B_IP=${B_IP:-$(ipof "$B")}
CLUSTER=10.42.0.0/16
D=out/netd/k3s; mkdir -p $D
K3S_ARGS="--flannel-backend=none --disable-kube-proxy --disable-network-policy --disable=traefik,servicelb,metrics-server --cluster-cidr=$CLUSTER --service-cidr=10.43.0.0/16"

netd() {
  GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -o out/netd/physis-netd ./cmd/physis-netd
  GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -o out/netd/physis-cni ./cmd/physis-cni
  on "$A" "sudo cat /etc/rancher/k3s/k3s.yaml" | sed "s|https://127.0.0.1:6443|https://$A_IP:6443|" > $D/node.kubeconfig
  for h in "$A" "$B"; do
    local ip; ip=$([ "$h" = "$A" ] && echo "$A_IP" || echo "$B_IP")
    on "$h" "mkdir -p /tmp/physis-net" && scp -q -F "$SSHCFG" out/netd/physis-netd out/netd/physis-cni $D/node.kubeconfig "$h:/tmp/physis-net/"
    # containerd's CNI directories, as k3s configured them.
    on "$h" "set -e
      cfg=/var/lib/rancher/k3s/agent/etc/containerd/config.toml
      bin=\$(sudo grep -m1 -oE 'bin_dirs? = \\[?\"[^\"]+' \$cfg | sed 's/.*\"//')
      conf=\$(sudo grep -m1 -oE 'conf_dir = \"[^\"]+' \$cfg | sed 's/.*\"//')
      # Without flannel k3s leaves containerd's defaults.
      bin=\${bin:-/opt/cni/bin}; conf=\${conf:-/etc/cni/net.d}; sudo mkdir -p \$bin \$conf
      # containerd sets up each pod's loopback with the standard plugin.
      [ -e \$bin/loopback ] || sudo cp /var/lib/rancher/k3s/data/cni/loopback \$bin/
      sudo install -m 0755 /tmp/physis-net/physis-cni \$bin/physis-cni
      sudo install -D -m 0600 /tmp/physis-net/node.kubeconfig /etc/physis-netd/kubeconfig
      sudo install -m 0755 /tmp/physis-net/physis-netd /usr/local/bin/physis-netd
      sudo systemctl stop physis-netd 2>/dev/null || true; sudo systemctl reset-failed physis-netd 2>/dev/null || true
      sudo systemd-run --unit physis-netd --property=Restart=always /usr/local/bin/physis-netd run \
        -node \$(hostname) -node-ip $ip -kubeconfig /etc/physis-netd/kubeconfig -cluster-cidr $CLUSTER -cni-conf-dir \$conf
      echo \"$h: physis-cni in \$bin, network list in \$conf\""
  done
}

case "${1:-}" in
  up)
    on "$A" "curl -sfL https://get.k3s.io | sudo INSTALL_K3S_EXEC='server $K3S_ARGS --node-ip=$A_IP --write-kubeconfig-mode=600' sh -s - >/dev/null"
    token=$(on "$A" "sudo cat /var/lib/rancher/k3s/server/node-token")
    on "$B" "curl -sfL https://get.k3s.io | sudo K3S_URL=https://$A_IP:6443 K3S_TOKEN=$token INSTALL_K3S_EXEC='agent --node-ip=$B_IP' sh -s - >/dev/null"
    on "$A" "sudo k3s kubectl apply -f -" < deploy/net/rbac.yaml
    on "$A" "sudo k3s kubectl apply -f -" < deploy/crds.yaml
    netd
    on "$A" "sudo k3s kubectl get nodes -o wide" ;;
  netd) netd ;;
  forward)
    on "$A" "sudo cat /etc/rancher/k3s/k3s.yaml" | sed "s|https://127.0.0.1:6443|https://127.0.0.1:16443|" > $D/cluster.kubeconfig
    ssh -F "$SSHCFG" -N -L 16443:127.0.0.1:6443 "$A" &
    echo "$!" > $D/forward.pid; sleep 3; echo "KUBECONFIG=$D/cluster.kubeconfig" ;;
  down)
    [ -f $D/forward.pid ] && kill "$(cat $D/forward.pid)" 2>/dev/null || true
    for h in "$B" "$A"; do
      on "$h" "sudo systemctl stop physis-netd 2>/dev/null; sudo /usr/local/bin/physis-netd cleanup 2>/dev/null
        [ -x /usr/local/bin/k3s-agent-uninstall.sh ] && sudo /usr/local/bin/k3s-agent-uninstall.sh >/dev/null 2>&1
        [ -x /usr/local/bin/k3s-uninstall.sh ] && sudo /usr/local/bin/k3s-uninstall.sh >/dev/null 2>&1
        sudo rm -rf /var/lib/physis-netd /var/lib/physis-net /run/physis-netd /etc/physis-netd /usr/local/bin/physis-netd; true"
    done ;;
  *) echo "usage: $0 up|netd|forward|down"; exit 1 ;;
esac
