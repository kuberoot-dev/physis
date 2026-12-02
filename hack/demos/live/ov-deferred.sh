#!/usr/bin/env bash
set -uo pipefail; cd "$(dirname "$0")/../../.."; . hack/demos/live/edge.sh
say "Две одинаковые задачи в Германии с наименьшим углеродом. Первую нужно сделать за десять минут, вторую можно отложить на сутки."
problem now-$STAMP "{class: maxcut, instance: {gset: G11}, quality: 0.97, confidence: 0.9, deadlineSeconds: 600, policy: min-carbon, zones: [DE], dryRun: true}"
problem later-$STAMP "{class: maxcut, instance: {gset: G11}, quality: 0.97, confidence: 0.9, deadlineSeconds: 86400, deferrable: true, policy: min-carbon, zones: [DE], dryRun: true}"
show "kubectl -n demo get problem later-$STAMP -o jsonpath='{.spec}' | jq -c '{deadlineSeconds, deferrable, policy, zones}'"
sleep 4
say "Сейчас:"
show "date -u +%FT%TZ"
say "Срочная задача стартует сразу, отложенная ждёт часа, когда энергосистема по прогнозу чище всего. CI — углеродоёмкость сети в г CO2 на кВт·ч."
show "kubectl -n demo get problems -o custom-columns=PROBLEM:.metadata.name,START:.status.plan.start,CI:.status.plan.ci,GCO2:.status.plan.gco2 | grep -E 'PROBLEM|$STAMP' | grep -E 'PROBLEM|now-|later-'"
