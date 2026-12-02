#!/usr/bin/env bash
set -uo pipefail; cd "$(dirname "$0")/../../.."; . hack/demos/live/edge.sh
P=impossible-$STAMP
say "Невыполнимый запрос: точный разрез большого графа G22 с уверенностью 0,999 за одну секунду."
problem $P "{class: maxcut, instance: {gset: G22}, quality: 1.0, confidence: 0.999, deadlineSeconds: 1, policy: fastest}" >/dev/null
show "kubectl -n demo get problem $P -o jsonpath='{.spec}' | jq -M -c ."
sleep 6
say "Планировщик отказывает до запуска и объясняет почему: коды для программ и причины для людей."
show "kubectl -n demo get problem $P -o json | jq -M '{phase: .status.phase,
 claimedBy: (.status.claimedBy // \"none\"), reasonCodes: .status.reasonCodes}'"
show "kubectl -n demo get problem $P -o jsonpath='{range .status.reasons[*]}{@}{\"\\n\"}{end}' | head -4 | fold -s -w 98"
say "Задачу никто не взял, и квитанции на неё нет."
show "kubectl -n demo get receipts -o custom-columns=RECEIPT:.metadata.name,PROBLEM:.spec.problem | grep -c $P"
