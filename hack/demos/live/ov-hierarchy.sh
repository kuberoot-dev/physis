#!/usr/bin/env bash
# Needs the level deployments of hack/hierarchy-cluster.sh (made by
# hack/demos/live/ov-hierarchy.sh prep).
set -uo pipefail; cd "$(dirname "$0")/../../.."; . hack/demos/live/net.sh
H=hier-$RUN
kc() { kubectl -n physis-system "$@"; }
if [ "${1:-}" = prep ]; then
  eval "$(sed -n '/^cat <<.YAML. | \$K apply/,/^\$K -n physis-system scale deploy physis-scheduler --replicas=0/p' hack/hierarchy-cluster.sh)"
  level sched-global -role global; level sched-site-de -role site -site-zone DE; level sched-site-fr -role site -site-zone FR
  for d in sched-global sched-site-de sched-site-fr; do kc rollout status deploy/$d --timeout=300s; until kc logs deploy/$d 2>/dev/null | grep -q "grid data loaded"; do sleep 5; done; done
  exit 0
fi
if [ "${1:-}" = done ]; then
  for d in sched-global sched-site-de sched-site-fr; do kc scale deploy $d --replicas=0; done; kc scale deploy physis-scheduler --replicas=1; exit 0
fi
quiet "kubectl create namespace $H"
submit() { printf 'apiVersion: physis.kuberoot.dev/v1alpha1\nkind: Problem\nmetadata: {name: %s, namespace: %s}\nspec: {class: maxcut, instance: {gset: G11}, quality: 0.97, confidence: 0.9, deadlineSeconds: 600, policy: min-carbon, zones: %s}\n' $1 $H "$2" | kubectl apply -f - >/dev/null; }
say "Три уровня планирования объявляют о себе объектами Lease: глобальный уровень и площадки DE и FR."
show "kc get deploy sched-global sched-site-de sched-site-fr; kc get leases -o custom-columns=LEVEL:.metadata.name,RENEWED:.spec.renewTime | grep -E 'LEVEL|physis'"
say "Шесть задач, которым подходит любая зона. Глобальный уровень выбирает зону, площадка — подложку."
for i in 1 2 3 4 5 6; do submit mix-$i '[DE, FR, PL, GB]'; done; sleep 25
show "kubectl -n $H get problems -o custom-columns=PROBLEM:.metadata.name,PLANNED_BY:.status.plannedBy,ZONE:.status.plan.zone,SUBSTRATE:.status.claimedBy,PHASE:.status.phase"
say "Глобальный уровень останавливается."
show "kc scale deploy sched-global --replicas=0"
sleep 20
say "Работа, привязанная к Германии, продолжает идти: площадка DE планирует её сама."
for i in 1 2 3 4; do submit de-$i '[DE]'; done; sleep 30
show "kubectl -n $H get problems -o custom-columns=PROBLEM:.metadata.name,PLANNED_BY:.status.plannedBy,ZONE:.status.plan.zone,SUBSTRATE:.status.claimedBy,PHASE:.status.phase | grep -E 'PROBLEM|de-'"
