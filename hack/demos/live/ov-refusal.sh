#!/usr/bin/env bash
set -uo pipefail; cd "$(dirname "$0")/../../.."; . hack/demos/live/edge.sh
P=impossible-$STAMP
say "Невыполнимый запрос: точный разрез большого графа G22 с уверенностью 0,999 за одну секунду."
problem $P "{class: maxcut, instance: {gset: G22}, quality: 1.0, confidence: 0.999, deadlineSeconds: 1, policy: fastest}"
show "kubectl -n demo get problem $P -o jsonpath='{.spec}' | jq -c ."
sleep 6
say "Планировщик отказывает до запуска и объясняет почему: коды для программ и причины для людей."
show "kubectl -n demo get problem $P -o json | jq '{phase: .status.phase, claimedBy: .status.claimedBy, reasonCodes: .status.reasonCodes}'"
show "kubectl -n demo get problem $P -o jsonpath='{range .status.reasons[*]}{@}{\"\\n\"}{end}' | cut -c1-98 | head -8"
say "Задачу никто не взял, и квитанции на неё нет."
show "kubectl -n demo get receipts -o custom-columns=RECEIPT:.metadata.name,PROBLEM:.spec.problem | grep -c $P"
