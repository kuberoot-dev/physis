#!/usr/bin/env bash
set -uo pipefail; cd "$(dirname "$0")/../../.."; . hack/demos/live/net.sh
if [ "${1:-}" = prep ]; then
  # Keep the synthetic admission-test message available for the delete
  # checks instead of letting the recipient consume it between commands.
  kubectl -n physis-system scale deploy agent-cpu-de --replicas=0
  kubectl -n physis-system wait --for=delete pod -l substrate=cpu-de --timeout=120s
  exit 0
fi
if [ "${1:-}" = done ]; then
  kubectl -n physis-system scale deploy agent-cpu-de --replicas=1
  kubectl -n physis-system rollout status deploy/agent-cpu-de --timeout=300s
  exit 0
fi
DE=$(ident cpu-de); FR=$(ident cpu-fr); PL=$(ident cpu-pl)
cat > out/live/mailbox-message.yaml <<YAML
apiVersion: physis.kuberoot.dev/v1alpha1
kind: Message
metadata:
  name: m-fr-to-de-$RUN
  namespace: physis-system
  labels:
    physis.kuberoot.dev/to: ${DE#physis:}
    physis.kuberoot.dev/kind: bundle
spec:
  to: $DE
  from: $FR
  kind: bundle
  nonce: "$(printf '%064d' 7)"
  payload: AA==
  signature: AA==
  expires: "$(date -u -d '+1 hour' +%FT%TZ)"
YAML
quiet "kubectl -n physis-system delete message m-fr-to-de-$RUN"
say "У каждого агента своя учётная запись. Политики допуска в API-сервере сверяют отправителя письма с тем, кто его создаёт."
show "kubectl get validatingadmissionpolicies"
say "Агент cpu-fr пишет cpu-de от своего имени. Письмо принято."
show "cat out/live/mailbox-message.yaml"
show "kubectl --as=system:serviceaccount:physis-system:physis-agent-cpu-fr create -f out/live/mailbox-message.yaml"
say "Агент cpu-pl пишет от имени cpu-fr. API-сервер отказывает."
show "sed 's/m-fr-to-de-$RUN/m-forged-$RUN/' out/live/mailbox-message.yaml | kubectl --as=system:serviceaccount:physis-system:physis-agent-cpu-pl create -f - 2>&1 | fold -s -w 98"
say "cpu-pl пытается удалить чужое письмо. Отказ."
show "kubectl --as=system:serviceaccount:physis-system:physis-agent-cpu-pl -n physis-system delete message m-fr-to-de-$RUN 2>&1 | fold -s -w 98"
say "cpu-pl пытается переписать статус чужой подложки, чтобы подменить её ключ шифрования. Отказ."
show "kubectl --as=system:serviceaccount:physis-system:physis-agent-cpu-pl patch substrate cpu-fr --subresource=status --type merge -p '{\"status\":{\"boxKey\":\"00\"}}' 2>&1 | fold -s -w 98"
say "Получатель cpu-de удаляет своё письмо. Это разрешено."
show "kubectl --as=system:serviceaccount:physis-system:physis-agent-cpu-de -n physis-system delete message m-fr-to-de-$RUN"
