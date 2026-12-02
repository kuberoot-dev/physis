#!/usr/bin/env bash
set -uo pipefail; cd "$(dirname "$0")/../../.."; . hack/demos/live/net.sh
eval "$(sed -n '/^IMAGE=/,/^nodes=/p' hack/cluster-features.sh | sed 's/^K=.*//')"
K=kubectl; nodes=($(kubectl get nodes -o jsonpath='{.items[*].metadata.name}'))
quiet "kubectl -n physis-system delete pod dra-rack-7-cpu0 --wait=true"
quiet "kubectl delete substrate dra-rack-7-cpu0"
quiet "kubectl create namespace dra-demo"
cat > out/live/rack-cpu.yaml <<'YAML'
apiVersion: resource.k8s.io/v1
kind: ResourceSlice
metadata: {name: rack-cpu}
spec:
  driver: cpu.example.com
  pool: {name: rack-7, generation: 1, resourceSliceCount: 1}
  allNodes: true
  devices:
  - name: cpu0
    attributes:
      physis.kuberoot.dev/physics: {string: cpu}
      physis.kuberoot.dev/zone: {string: FR}
      physis.kuberoot.dev/operator: {string: rack-7}
      physis.kuberoot.dev/jurisdiction: {string: CH}
      physis.kuberoot.dev/activePowerW: {string: "9"}
YAML
say "Драйвер DRA публикует устройство в ResourceSlice. Он сообщает его мощность, но не скорость."
show "kubectl apply -f out/live/rack-cpu.yaml; kubectl get resourceslice rack-cpu -o json | jq -M '.spec.devices[0].attributes |
 with_entries(.key |= sub(\"physis.kuberoot.dev/\";\"\")) | map_values(.string)'"
say "physis-dra-bridge превращает устройство в подложку. Сказанное драйвером помечено ссылкой на него, остальное — допущением."
show "physis-dra-bridge -kubeconfig \$KUBECONFIG -once 2>&1 | sed 's/^....................//' | fold -s -w 98"
show "kubectl get substrate dra-rack-7-cpu0 -o jsonpath='{range .spec.model[*]}{.name}={.value}  {.source}{\"\\n\"}{end}'"
say "Агент берёт подложку на обслуживание, не меняя её описания."
agent_pod dra-rack-7-cpu0 FR CH "${nodes[1]}" -physics cpu -adopt
kubectl -n physis-system wait --for=condition=Ready pod/dra-rack-7-cpu0 --timeout=300s >/dev/null; sleep 10
show "kubectl -n physis-system logs dra-rack-7-cpu0 -c agent | grep 'INFO adopted substrate' | sed 's/^....................//' | fold -s -w 98"
say "Задача для зоны FR и юрисдикции CH попадает на подложку DRA."
P=via-dra-$RUN
printf 'apiVersion: physis.kuberoot.dev/v1alpha1\nkind: Problem\nmetadata: {name: %s, namespace: dra-demo}\nspec: {class: maxcut, instance: {gset: G11}, quality: 0.97, confidence: 0.9, deadlineSeconds: 300, policy: min-energy, jurisdictions: [CH], zones: [FR]}\n' $P | kubectl apply -f - >/dev/null
wait_phase dra-demo $P 'Succeeded|Failed|Rejected' 120 >/dev/null
show "kubectl -n dra-demo get problem $P -o custom-columns=PHASE:.status.phase,SUBSTRATE:.status.claimedBy,QUALITY:.status.result.quality"
