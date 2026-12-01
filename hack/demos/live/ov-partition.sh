#!/usr/bin/env bash
set -uo pipefail; cd "$(dirname "$0")/../../.."; . hack/demos/live/net.sh
NS=partition-$RUN; WORKER=${WORKER:?the worker node to cut}; STAMP=$(date +%s)
quiet "kubectl create namespace $NS"
subs=$(kubectl -n physis-system get pods -l app=physis-agent -o wide --no-headers | awk -v w=$WORKER '$7==w {print $1}' | sed -E 's/^agent-(.*)-[a-z0-9]+-[a-z0-9]+$/\1/' | paste -sd'|' -)
stream() { for i in $(seq 1 60); do printf 'apiVersion: physis.kuberoot.dev/v1alpha1\nkind: Problem\nmetadata: {name: p%s, namespace: %s}\nspec: {class: maxcut, instance: {gset: G11}, quality: 0.97, confidence: 0.9, deadlineSeconds: 600, policy: min-energy}\n' $i $NS | kubectl apply -f - >/dev/null; sleep 2; done; }
count() { kubectl -n $NS get problems -o jsonpath='{range .items[*]}{.status.claimedBy}{"\n"}{end}' | awk -v re="^($subs)$" 'NF{ if ($0 ~ re) w++; else o++ } END {printf "взяли подложки отрезанного узла: %d   остальных узлов: %d\n", w, o}'; }
say "На рабочем узле $WORKER работают агенты подложек: $(echo $subs | tr '|' ' ')."
say "Запускается поток из 60 задач, по одной каждые две секунды."
stream & S=$!
sleep 30; show count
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
    command: [sh, -c, "i=\$(ip route | awk '/^default/ {print \$5}'); r=\$(ip route | grep '^default'); ip link set \$i down; sleep 60; ip link set \$i up; sleep 1; ip route replace \$r"]
YAML
CUT_AT=$(date -u +%T)
sleep 25; show "kubectl get node $WORKER --no-headers | awk '{print \$1, \$2}'"
sleep 10; show count
sleep 20; show count
say "Связь вернулась. Работа, взятая до разрыва, доведена и доложена, и узел снова берёт задачи."
sleep 30; show count
wait $S; sleep 20
show "kubectl -n $NS get problems --no-headers | awk '{print \$2}' | sort | uniq -c"
say "Квитанции работы отрезанного узла: сеть пропала в $CUT_AT на 60 секунд. Квитанции, подписанные во время разрыва, попали в API-сервер после восстановления связи."
show "kubectl -n $NS get receipts -o json | jq -r --arg re '^($subs)\$' '.items[] | select(.spec.substrate|test(\$re)) | [.spec.problem, .spec.substrate, \"finished \"+(.spec.finished|.[11:19]), \"reported \"+(.metadata.creationTimestamp|.[11:19])] | @tsv' | sort -k4 | column -t | tail -8"
