#!/usr/bin/env bash
# Packs the programs that people run on their own computers:
#
#   programs.sh <directory>
#
# One archive for each system, and checksums.txt over them.
set -euo pipefail

mkdir -p "${1:?say where the archives go}"
out=$(cd "$1" && pwd)
cd "$(dirname "$0")/../.."
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

for system in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64; do
	os=${system%/*} arch=${system#*/}
	mkdir "$work/$os-$arch"
	CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath -ldflags "-s -w" -o "$work/$os-$arch/" \
		./cmd/physis-submit ./cmd/physis-conformance ./cmd/physis-mcp
	cp LICENSE "$work/$os-$arch/"
	tar -czf "$out/physis-$os-$arch.tar.gz" -C "$work/$os-$arch" .
done
cd "$out" && sha256sum physis-*.tar.gz >checksums.txt
