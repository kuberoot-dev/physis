#!/bin/sh
# Run ONLY inside tenant-physis/builder, with cmd/pkg/api/hack/svid-probe in /work/src/physis.
# Registry endpoints below belong to the December 2026 edge stand.
set -eu
export PATH=/usr/local/go/bin:$PATH GOFLAGS=-p=2
mkdir -p /work/bin
GOBIN=/work/bin go install github.com/google/go-containerregistry/cmd/crane@v0.20.2
cd /work/src/physis
mkdir -p /work/live-built/usr/local/bin
for c in physis-agent physis-ca physis-cni physis-conformance physis-device physis-dra-bridge physis-identity-addr physis-locate physis-mcp physis-netd physis-scheduler physis-submit; do
 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /work/live-built/usr/local/bin/$c ./cmd/$c
done
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /work/live-built/usr/local/bin/svid-probe ./hack/svid-probe
mkdir -p /work/live-built/etc/ssl/certs
cp /etc/ssl/certs/ca-certificates.crt /work/live-built/etc/ssl/certs/
cd /work/live-built
tar -cf /work/live-built.tar usr etc
for ip in 10.244.18.59 10.244.18.57 10.244.18.60; do
 /work/bin/crane append --platform linux/amd64 -b busybox:1.37 -f /work/live-built.tar -t "$ip:5001/physis:live-20261202-ca" --insecure
done
printf 'IMAGE_BUILD_COMPLETE\n'
