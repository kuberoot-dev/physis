#!/usr/bin/env bash
# The agent with a WASI device core runs in the builder pod of the tenant
# (hack/demos/live/wasi-agent.sh) against the containerless node's API.
set -uo pipefail; cd "$(dirname "$0")/../../.."; . hack/demos/live/px.sh
stand() { kubectl --kubeconfig $HOME/workshop.txt --context=admin@workshop -n tenant-physis exec builder -c tools -- "$@"; }
say "Ядро устройства — модуль WebAssembly под wasmtime. У него нет сети и сокетов, только свой каталог состояния."
show "stand ps -eo args | grep '^/work/bin/wasmtime' | sed 's#/work/physis-wasi/##g' | cut -c1-98"
say "Ключ создан внутри песочницы. Агент вокруг неё только передаёт его в API-сервер."
show "stand grep -m1 'key' /work/physis-wasi/agent.log | cut -c21-118"
show "kubectl get substrate wasi-cpu-ch -o custom-columns=NAME:.metadata.name,JURISDICTION:.spec.jurisdiction,KEY:.status.publicKey"
for i in 1 2 3; do
  problem sandboxed-$i-$STAMP "{class: maxcut, instance: {gset: G1}, quality: 0.97, confidence: 0.9, deadlineSeconds: 300, policy: min-energy, jurisdictions: [CH], physics: [cpu]}"
done
say "Три задачи разрешены только в юрисдикции CH и потому уходят к ней. Песочница считает и подписывает."
sleep 25
show "kubectl -n demo get problems -o custom-columns=PROBLEM:.metadata.name,PHASE:.status.phase,SUBSTRATE:.status.claimedBy,QUALITY:.status.result.quality | grep -E 'PROBLEM|sandboxed-.*-$STAMP'"
R=$(kubectl -n demo get problem sandboxed-1-$STAMP -o jsonpath='{.status.result.receipt}')
say "Квитанция проверяется вне кластера ключом из песочницы."
show "kubectl -n demo get receipt $R -o json > out/live/receipt-wasi.json; physis-submit verify -receipt out/live/receipt-wasi.json -key \$(kubectl get substrate wasi-cpu-ch -o jsonpath='{.status.publicKey}')"
