#!/usr/bin/env bash
# Run only in tenant-physis/builder, after the edge scenes.
set -euo pipefail
test -d /work/src/physis
export PATH=/work/bin:/work/live-built/usr/local/bin:/usr/local/go/bin:$PATH
export GOFLAGS=-p=2 KUBECONFIG=/work/live-edge.kubeconfig
W=${WASI_WORKDIR:-/work/physis-wasi}
mkdir -p "$W/data" "$W/device-state" "$W/agent-state"
if ! command -v wasmtime >/dev/null; then
  curl -fsSL --retry 4 https://api.github.com/repos/bytecodealliance/wasmtime/releases/latest > /work/live/wasmtime-release.json
  url=$(python3 - <<'PY'
import json
a=json.load(open('/work/live/wasmtime-release.json'))['assets']
urls=[x['browser_download_url'] for x in a if x['name'].endswith('-x86_64-linux.tar.xz') and 'c-api' not in x['name']]
assert len(urls)==1, [x['name'] for x in a]
print(urls[0])
PY
)
  curl -fL --retry 4 "$url" -o "$W/wasmtime.tar.xz"
  tar -xJf "$W/wasmtime.tar.xz" -C "$W"
  install -m755 "$W"/wasmtime-*-x86_64-linux/wasmtime /work/bin/wasmtime
fi
wasmtime --version
cd /work/src/physis
GOOS=wasip1 GOARCH=wasm CGO_ENABLED=0 nice go build -trimpath -o "$W/physis-device.wasm" ./cmd/physis-device
P=$(kubectl --context=kuberoot -n physis-system get pods -l substrate=cpu-fr -o jsonpath='{.items[0].metadata.name}')
kubectl --context=kuberoot -n physis-system exec "$P" -c agent -- tar -C /data -cf - . | tar -xf - -C "$W/data"
test -f "$W/data/gset/G1"
if [ -f "$W/agent.pid" ] && kill -0 "$(cat "$W/agent.pid")" 2>/dev/null; then
  echo 'WASI agent is already running'
  exit 0
fi
nohup physis-agent -kubeconfig "$KUBECONFIG" -name wasi-cpu-ch -physics cpu -zone DE \
  -operator sandbox-ch -jurisdiction CH -slots 1 -data "$W/data" -state "$W/agent-state" \
  -grid-cache "$W/grid-cache" -namespace physis-system \
  -device "/work/bin/wasmtime run --dir $W/device-state::/state --dir $W/data::/data $W/physis-device.wasm -physics cpu" \
  > "$W/agent.log" 2>&1 < /dev/null &
echo $! > "$W/agent.pid"
echo "WASI agent launched; log $W/agent.log"
