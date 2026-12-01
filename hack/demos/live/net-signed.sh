#!/usr/bin/env bash
# Needs the scheduler with -require-signed (hack/demos/live/edge-signed.sh on)
# and stand-person in the principals.
set -uo pipefail; cd "$(dirname "$0")/../../.."; . hack/demos/live/net.sh
W=$D/signed; mkdir -p $W
[ -f $W/person.key ] || physis-submit keygen -out $W/person.key > $W/person.pub
[ -f $W/bot.key ] || physis-submit keygen -out $W/bot.key > $W/bot.pub
[ -f $W/stranger.key ] || physis-submit keygen -out $W/stranger.key > $W/stranger.pub
BOT=$(cut -d' ' -f2 $W/bot.pub)
quiet "kubectl create namespace net-signed"
spec() { printf '{"apiVersion":"physis.kuberoot.dev/v1alpha1","kind":"Problem","metadata":{"name":"%s","namespace":"net-signed"},"spec":{"class":"classify","instance":{"digits":{"size":100,"offset":0}},"quality":0.8,"deadlineSeconds":600,"policy":"min-energy","jurisdictions":["EU"],"physics":["cpu"],"mandate":"stand-person","requestID":"%s"}}' "$1" "$1" > $W/$1.json; }
say "Планировщик требует подписи. Человек своим ключом выдаёт мандат, который доверяет работу ключу бота planner-bot."
show "physis-submit mandate -key $W/person.key -principal stand-person -namespace net-signed -name stand-person -delegate $BOT=planner-bot -kubeconfig \$KUBECONFIG | cut -c1-98"
say "Четыре задачи: подписанная ботом, без подписи, подписанная чужим ключом и изменённая после подписи."
spec signed-$RUN; spec unsigned-$RUN; spec stranger-$RUN; spec tampered-$RUN
show "physis-submit sign -key $W/bot.key -f $W/signed-$RUN.json -kubeconfig \$KUBECONFIG | cut -c1-98"
show "kubectl apply -f $W/unsigned-$RUN.json"
show "physis-submit sign -key $W/stranger.key -f $W/stranger-$RUN.json -kubeconfig \$KUBECONFIG | cut -c1-98"
physis-submit sign -key $W/bot.key -f $W/tampered-$RUN.json -mandate-file <(kubectl -n net-signed get mandate stand-person -o json) > $W/tampered-$RUN.signed.json
show "jq '.spec.quality = 0.5' $W/tampered-$RUN.signed.json | kubectl apply -f -"
for p in signed unsigned stranger tampered; do wait_phase net-signed $p-$RUN 'Succeeded|Failed|Rejected' 300 >/dev/null; done
show "kubectl -n net-signed get problems -o custom-columns=NAME:.metadata.name,PHASE:.status.phase,CODES:.status.reasonCodes | grep -E 'NAME|-$RUN'"
say "Квитанция подписанной работы называет нагрузку, подписавшего и мандат и проверяется вне кластера."
R=$(kubectl -n net-signed get problem signed-$RUN -o jsonpath='{.status.result.receipt}')
show "kubectl -n net-signed get receipt $R -o json > $W/receipt-$RUN.json; jq -r '.spec | .workload, .submitter, .mandateID' $W/receipt-$RUN.json | cut -c1-98"
show "physis-submit verify -receipt $W/receipt-$RUN.json | fold -w 98"
