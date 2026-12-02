#!/usr/bin/env bash
set -uo pipefail; cd "$(dirname "$0")/../../.."; . hack/demos/live/net.sh
NS=partition-$RUN; WORKER=${WORKER:?the worker node to cut}; STAMP=$(date +%s)
if [ "${1:-}" = prep ]; then
  CP=${CONTROL_PLANE:?the control-plane node that stays connected}
  [ "$CP" != "$WORKER" ] || exit 1
  kubectl -n physis-system patch deploy physis-scheduler --type merge -p "{\"spec\":{\"template\":{\"spec\":{\"nodeName\":\"$CP\"}}}}"
  kubectl -n physis-system rollout status deploy/physis-scheduler --timeout=300s
  kubectl -n physis-system patch deploy agent-organoid-fr --type merge -p "{\"spec\":{\"template\":{\"spec\":{\"nodeName\":\"$WORKER\"}}}}"
  kubectl -n physis-system rollout status deploy/agent-organoid-fr --timeout=300s
  sleep 20
  exit 0
fi
quiet "kubectl create namespace $NS --dry-run=client -o yaml | kubectl apply -f -"
subs=$(kubectl -n physis-system get pods -o json | jq -r --arg w "$WORKER" '.items[] | select(.spec.nodeName==$w and .status.phase=="Running") | .metadata.labels.substrate // (select(.metadata.labels.app=="physis-feature") | .metadata.name)' | sort -u | paste -sd'|' -)
stream() { for i in $(seq 1 60); do printf 'apiVersion: physis.kuberoot.dev/v1alpha1\nkind: Problem\nmetadata: {name: p%s, namespace: %s}\nspec: {class: maxcut, instance: {gset: G11}, quality: 0.97, confidence: 0.9, deadlineSeconds: 600, policy: min-carbon, physics: [cpu], zones: [FR, DE]}\n' $i $NS | kubectl apply -f - >/dev/null; sleep 2; done; }
count() { kubectl -n $NS get problems -o jsonpath='{range .items[*]}{.status.claimedBy}{"\n"}{end}' | awk -v re="^($subs)$" 'NF{ if ($0 ~ re) w++; else o++ } END {printf "взяли подложки отрезанного узла: %d   остальных узлов: %d\n", w, o}'; }
say "На рабочем узле $WORKER работают агенты подложек: $(echo $subs | tr '|' ' ')."
show "kubectl -n physis-system get pods -l app=physis-scheduler -o custom-columns=POD:.metadata.name,NODE:.spec.nodeName"
say "Запускается поток из 60 задач, по одной каждые две секунды."
stream & S=$!
sleep 30; show count
say "Культура берёт долгую задачу до разрыва. Её квитанция покажет время завершения."
problem "$NS" slow-batch '{"class":"classify","instance":{"digits":{"size":500,"offset":0}},"quality":0.9,"confidence":0.9,"deadlineSeconds":900,"policy":"min-energy","physics":["organoid"]}'
wait_phase "$NS" slow-batch Running 90 || exit 1
show "kubectl -n $NS get problem slow-batch -o custom-columns=PHASE:.status.phase,CLAIMED:.status.claimedBy,AT:.status.claimedAt,SECONDS:.status.plan.seconds"
say "Единственный сетевой интерфейс узла отключается на 60 секунд."
cat <<YAML | kubectl apply -f - >/dev/null
apiVersion: v1
kind: Pod
metadata: {name: cut-$STAMP, namespace: kube-system}
spec:
  nodeName: $WORKER
  hostNetwork: true
  restartPolicy: Never
  containers:
  - name: cut
    image: busybox:1.37
    securityContext: {privileged: true}
    command: [sh, -c, "i=\$(ip route | awk '/^default/ {print \$5}'); r=\$(ip route | grep '^default'); date -u +%FT%TZ; ip link set \$i down; sleep 60; ip link set \$i up; sleep 1; ip route replace \$r; date -u +%FT%TZ"]
YAML
CUT_AT=$(date -u +%T)
sleep 25; show "kubectl get node $WORKER --no-headers | awk '{print \$1, \$2}'"
sleep 10; show count
sleep 20; show count
say "Связь вернулась. Работа, взятая до разрыва, доведена и доложена, и узел снова берёт задачи."
sleep 30; show count
wait $S; sleep 20
show "kubectl -n $NS get problems --no-headers | awk '{print \$2}' | sort | uniq -c"
say "Невзятые задачи молчавшего cpu-fr перепланированы на доступную подложку."
show "kubectl -n $NS get problems -o json | jq -r '.items[] | select((.status.replans // 0)>0) | [.metadata.name,.status.claimedBy,.status.replans,.status.phase] | @tsv' | head -6"
show "kubectl -n kube-system logs cut-$STAMP"
R=$(kubectl -n "$NS" get problem slow-batch -o jsonpath='{.status.result.receipt}')
show "kubectl -n $NS get receipt $R -o json | jq '{problem: .spec.problem, finished: .spec.finished, reported: .metadata.creationTimestamp}'"
