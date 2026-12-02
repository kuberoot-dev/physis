#!/usr/bin/env bash
set -uo pipefail; cd "$(dirname "$0")/../../.."; . hack/demos/live/edge.sh
say "Одна и та же задача классификации 1797 цифр с тремя целями по качеству. Это пробные прогоны: планировщик строит план и ничего не запускает."
for q in 095 099 100; do
  qq=$(echo $q | sed 's/^\(.\)/\1./')
  problem classify-q$q-$STAMP "{class: classify, instance: {digits: {size: 1797, offset: 0}}, quality: $qq, confidence: 0.9, deadlineSeconds: 120, policy: min-energy, dryRun: true}"
done
show "kubectl -n demo get problem classify-q095-$STAMP -o yaml | sed -n '/^spec:/,/^status:/p' | grep -v status:"
sleep 5
say "Чем выше требуемое качество, тем дороже физика, которую выбирает планировщик."
show "kubectl -n demo get problems -o custom-columns=PROBLEM:.metadata.name,TARGET:.spec.quality,PHASE:.status.phase,PHYSICS:.status.plan.physics,ALGORITHM:.status.plan.algorithm,JOULES:.status.plan.joules | grep -E 'PROBLEM|classify-.*-$STAMP'"
