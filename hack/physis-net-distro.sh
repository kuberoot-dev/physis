#!/usr/bin/env bash
# Builds a kuberoot distribution in which physis-netd and physis-cni replace
# kube-proxy and the pod network: kuberoot's edge profile with every
# kube-proxy service turned into physis-netd (hack/physis-net-profile.py),
# the two binaries in the root file system (/usr/bin/physis-netd and
# /usr/libexec/cni/physis-cni, a directory containerd already searches),
# and the RBAC and physis CRDs as add-ons. Boot the media with
# kuberoot.pod-network=none: kuberoot-node then routes no pod traffic and
# containerd reads the network list physis-netd writes.
#
# After hack/kuberoot-local-build.sh (kernel and base binaries in the krwork
# volume):
#   ARCH=arm64 hack/physis-net-distro.sh
# media: krwork:/work/out/$ARCH/media-physis-net.img. For the two-node QEMU
# cluster of hack/kuberoot-local-multi.sh, build media-11/-12 the same way
# with -args "kuberoot.ip=eth1:10.0.0.N/24 kuberoot.pod-network=none".
set -euo pipefail
cd "$(dirname "$0")/.."
SRC=$PWD/.stand/kuberoot
ARCH=${ARCH:-arm64}
DISTRO=$SRC/distros/physis-net
STAGE=out/kuberoot-physis-net/root
mkdir -p "$DISTRO/addons" $STAGE/usr/bin $STAGE/usr/libexec/cni
python3 hack/physis-net-profile.py < "$SRC/distros/edge/profile.yaml" > "$DISTRO/profile.yaml"
cp -r "$SRC/distros/edge/addons/." "$DISTRO/addons/"
cp deploy/net/rbac.yaml "$DISTRO/addons/40-physis-netd-rbac.yaml"
cp deploy/crds.yaml "$DISTRO/addons/41-physis-crds.yaml"
cat > "$DISTRO/extras.sh" <<'EOF'
# Sourced by build-rootfs.sh: physis-netd and physis-cni, staged by
# physis/hack/physis-net-distro.sh.
if [ ! -d "$OUT/physis-net/root" ]; then echo "physis-net: nothing staged in $OUT/physis-net/root" >&2; exit 1; fi
cp -a "$OUT/physis-net/root/." $r/
EOF
GOOS=linux GOARCH=$ARCH CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o $STAGE/usr/bin/physis-netd ./cmd/physis-netd
GOOS=linux GOARCH=$ARCH CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o $STAGE/usr/libexec/cni/physis-cni ./cmd/physis-cni
docker run --rm -v krwork:/work alpine:3.22 sh -c "mkdir -p /work/out/$ARCH/physis-net"
tar -C out/kuberoot-physis-net -cf - root | docker run --rm -i -v krwork:/work alpine:3.22 tar -C /work/out/$ARCH/physis-net -xf -
ENV="-e KUBEROOT_OUT=/work/out -e WORK=/work -e JOBS=6 -e GOMAXPROCS=6 -e KUBEROOT_DISTRO=physis-net"
docker run --rm -v krwork:/work -v "$SRC":/src -w /src $ENV alpine:3.22 sh scripts/build-rootfs.sh $ARCH
docker run --rm -v krwork:/work -v "$SRC":/src -w /src $ENV golang:1.26-bookworm bash -c \
  "command -v cpio >/dev/null || { apt-get -qq update && apt-get -qq install -y cpio zstd >/dev/null; }; scripts/build-initramfs.sh $ARCH"
docker run --rm -v krwork:/work -v "$SRC":/src -w /src $ENV golang:1.26-bookworm bash -c \
  "go run ./cmd/mkimage -arch $ARCH -dev -artifacts /work/out/$ARCH -trust /work/trust -args 'kuberoot.pod-network=none ${MKIMAGE_ARGS:-}' -out /work/out/$ARCH/media-physis-net.img && ls -lh /work/out/$ARCH/media-physis-net.img"
