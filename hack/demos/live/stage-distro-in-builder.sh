#!/usr/bin/env bash
# Stage only; rootfs is built separately in the builder's Alpine container.
set -euo pipefail
test -d /work/src/kuberoot
cd /work/captures
KR=/work/src/kuberoot
OUT=/work/out/amd64
BIN=/work/live-built/usr/local/bin
case "${1:?physis or physis-net}" in
physis)
  mkdir -p "$KR/distros/physis" "$OUT/physis/root/usr/bin"
  cp -r deploy/kuberoot-distro/. "$KR/distros/physis/"
  cp "$BIN/physis-agent" "$BIN/physis-scheduler" "$OUT/physis/root/usr/bin/"
  test -s "$OUT/physis/root/usr/share/physis/learn.json"
  test -d "$OUT/physis/root/usr/share/physis/data/gset"
  ;;
physis-net)
  mkdir -p "$KR/distros/physis-net/addons" "$OUT/physis-net/root/usr/bin" "$OUT/physis-net/root/usr/libexec/cni"
  python3 hack/physis-net-profile.py < "$KR/distros/edge/profile.yaml" > "$KR/distros/physis-net/profile.yaml"
  cp -r "$KR/distros/edge/addons/." "$KR/distros/physis-net/addons/"
  cp deploy/net/rbac.yaml "$KR/distros/physis-net/addons/40-physis-netd-rbac.yaml"
  cp deploy/crds.yaml "$KR/distros/physis-net/addons/41-physis-crds.yaml"
  printf 'cp -a "$OUT/physis-net/root/." "$r/"\n' > "$KR/distros/physis-net/extras.sh"
  cp "$BIN/physis-netd" "$OUT/physis-net/root/usr/bin/"
  cp "$BIN/physis-cni" "$OUT/physis-net/root/usr/libexec/cni/"
  ;;
*) exit 2 ;;
esac
echo "Staged $1 in builder; binaries reused, no local build."
