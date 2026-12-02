#!/usr/bin/env bash
set -uo pipefail; cd "$(dirname "$0")/../../.."; . hack/demos/live/edge.sh
P=maxcut-g11-$STAMP
say "Задача описывает результат, а не способ: разрезать граф G11 с качеством 0,97 за десять минут, с наименьшим углеродом, в одной из четырёх зон."
cat > out/live/$P.yaml <<YAML
apiVersion: physis.kuberoot.dev/v1alpha1
kind: Problem
metadata: {name: $P, namespace: demo}
spec:
  class: maxcut
  instance: {gset: G11}
  quality: 0.97
  confidence: 0.9
  deadlineSeconds: 600
  policy: min-carbon
  zones: [DE, FR, PL, GB]
YAML
show "cat out/live/$P.yaml | tail -8"
show "kubectl apply -f out/live/$P.yaml; timeout 25 kubectl --context=kuberoot -n demo get problem $P -w -o custom-columns=NAME:.metadata.name,PHASE:.status.phase,SUBSTRATE:.status.claimedBy,QUALITY:.status.result.quality"
say "План: какая физика выбрана, в какой зоне, когда начинать и сколько энергии и углерода это будет стоить по прогнозу."
show "kubectl -n demo get problem $P -o json | jq '.status.plan | {substrate, physics, zone, start, seconds, joules, gco2, pQuality}'"
say "Отвергнутые варианты не теряются: в статусе лежит фронт Парето по энергии, времени и углероду."
show "kubectl -n demo get problem $P -o json | jq -r '.status.pareto[] | [.substrate, .physics, .zone, (.seconds|tostring), (.joules|tostring), (.gco2|tostring)] | @tsv' | column -t | head -8"
