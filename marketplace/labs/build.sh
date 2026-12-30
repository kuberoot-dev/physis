#!/usr/bin/env bash
# Builds the handbook and the browser labs into one directory of static files:
#
#   marketplace/labs/build.sh [directory]     (default: _site)
#
# The labs compute with physis' own packages, compiled to WebAssembly, and with
# the project's own list of substrates and learned qualities.
set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
out=${1:-$root/_site}
mkdir -p "$out"
out=$(cd "$out" && pwd)

(cd "$root/marketplace/site" && go run . -root "$root" -out "$out")
mkdir -p "$out/labs"
cp "$root"/marketplace/labs/web/* "$out/labs/"
cp "$root/marketplace/repos/physis/packages/apps/physis-lab/logos/physis-lab.svg" "$out/labs/logo.svg"
cp "$root/hack/fleet.tsv" "$root/results/learn.json" "$out/labs/"
cd "$root"
GOOS=js GOARCH=wasm go build -trimpath -ldflags "-s -w" -o "$out/labs/lab.wasm" ./marketplace/labs/engine
cp "$(go env GOROOT)/lib/wasm/wasm_exec.js" "$out/labs/"
