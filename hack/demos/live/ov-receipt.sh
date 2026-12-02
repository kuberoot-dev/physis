#!/usr/bin/env bash
set -uo pipefail; cd "$(dirname "$0")/../../.."; . hack/demos/live/edge.sh
P=$(kubectl -n demo get problems --sort-by=.metadata.creationTimestamp -o name | grep maxcut-g11 | tail -1 | cut -d/ -f2)
R=$(kubectl -n demo get problem $P -o jsonpath='{.status.result.receipt}')
S=$(kubectl -n demo get problem $P -o jsonpath='{.status.claimedBy}')
say "Задача $P выполнена. Её результат сопровождает квитанция, подписанная подложкой."
show "kubectl -n demo get problem $P -o custom-columns=PHASE:.status.phase,SUBSTRATE:.status.claimedBy,RECEIPT:.status.result.receipt"
show "kubectl -n demo get receipt $R -o json | jq '.spec | {problem, substrate, seq, quality, deviceJoules, gco2, key: .key[0:16], signature: .signature[0:24]}'"
say "Сохраним квитанцию и опубликованный ключ подложки. Дальше проверка идёт без кластера."
show "kubectl -n demo get receipt $R -o json > out/live/receipt.json; KEY=\$(kubectl get substrate $S -o jsonpath='{.status.publicKey}'); echo \$KEY"
show "physis-submit verify -receipt out/live/receipt.json -key \$KEY"
say "Кто-то уменьшил в копии затраченную энергию. Подпись перестаёт сходиться, и копия отвергается."
show "jq '.spec.deviceJoules = 0.001' out/live/receipt.json > out/live/receipt-tampered.json"
show "physis-submit verify -receipt out/live/receipt-tampered.json -key \$KEY"
