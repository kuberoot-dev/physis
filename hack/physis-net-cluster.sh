#!/usr/bin/env bash
# The distribution of hack/physis-net-distro.sh (physis-netd and physis-cni
# in place of kube-proxy and the pod network) for amd64, built in the
# builder pod of a workshop-cluster tenant rather than in colima, and nodes
# booting it. BIN holds the linux/amd64 physis-netd and physis-cni.
#   KUBEROOT_NS=tenant-physis BIN=out/workshop/bin hack/physis-net-cluster.sh build|node <name>
set -euo pipefail
cd "$(dirname "$0")/.."
NS=${KUBEROOT_NS:-tenant-physis}; ARCH=amd64; KR=.stand/kuberoot; DISTRO=$KR/distros/physis-net
export KUBECONFIG=${KUBECONFIG_WORKSHOP:-$HOME/workshop.txt}
k() { kubectl --context admin@workshop -n "$NS" "$@"; }
case "${1:-}" in
  build)
    mkdir -p "$DISTRO/addons"
    python3 hack/physis-net-profile.py < "$KR/distros/edge/profile.yaml" > "$DISTRO/profile.yaml"
    cp -r "$KR/distros/edge/addons/." "$DISTRO/addons/"
    cp deploy/net/rbac.yaml "$DISTRO/addons/40-physis-netd-rbac.yaml"
    cp deploy/crds.yaml "$DISTRO/addons/41-physis-crds.yaml"
    cat > "$DISTRO/extras.sh" <<'EOF'
# Sourced by build-rootfs.sh: physis-netd and physis-cni, staged by
# physis/hack/physis-net-cluster.sh.
if [ ! -d "$OUT/physis-net/root" ]; then echo "physis-net: nothing staged in $OUT/physis-net/root" >&2; exit 1; fi
cp -a "$OUT/physis-net/root/." $r/
EOF
    STAGE=out/kuberoot-physis-net-$ARCH
    mkdir -p $STAGE/root/usr/bin $STAGE/root/usr/libexec/cni
    cp "${BIN:?BIN with linux/amd64 physis-netd and physis-cni}/physis-netd" $STAGE/root/usr/bin/
    cp "$BIN/physis-cni" $STAGE/root/usr/libexec/cni/
    k exec -i builder -c tools -- mkdir -p /work/out/$ARCH/physis-net
    tar -C $STAGE -cf - root | k exec -i builder -c tools -- tar -xf - -C /work/out/$ARCH/physis-net
    (cd "$KR" && KUBEROOT_NS=$NS KUBEROOT_DISTRO=physis-net JOBS=8 GOMAXPROCS=8 hack/hetzner.sh build $ARCH)
    # The media step streams the tree to the builder and sometimes times out
    # on the way; it is idempotent, so retry.
    for try in 1 2 3; do (cd "$KR" && KUBEROOT_NS=$NS hack/hetzner.sh media $ARCH kuberoot.pod-network=none) && break; sleep 10; done ;;
  node)
    (cd "$KR" && KUBEROOT_NS=$NS hack/hetzner.sh node "${2:?name}" $ARCH) ;;
  *) echo "usage: $0 build|node <name>"; exit 1 ;;
esac
