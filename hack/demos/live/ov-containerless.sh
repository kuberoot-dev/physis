#!/usr/bin/env bash
set -uo pipefail; cd "$(dirname "$0")/../../.."; . hack/demos/live/px.sh
say "Узел kuberoot из дистрибутива physis. Его собственный API показывает, что на нём работает: только службы ОС."
show "nodeapi get nodeservices | cut -c1-80"
say "В кластере на этом узле нет объектов Node и нет подов, потому что нет kubelet и среды контейнеров."
show "kubectl get nodes; kubectl get pods -A"
say "Агенты двадцати подложек работают как службы ОС и публикуют свои подложки."
show "kubectl get substrates --no-headers | wc -l; kubectl get substrates -o custom-columns=NAME:.metadata.name,PHYSICS:.spec.physics,ZONE:.spec.zone | head -6"
P=no-containers-$STAMP
problem $P "{class: maxcut, instance: {gset: G11}, quality: 0.97, confidence: 0.9, deadlineSeconds: 300, policy: min-carbon}"
say "Задача решается и подписывается без единого контейнера."
sleep 8
show "kubectl -n demo get problem $P -o custom-columns=PHASE:.status.phase,SUBSTRATE:.status.claimedBy,ZONE:.status.plan.zone,QUALITY:.status.result.quality,RECEIPT:.status.result.receipt"
