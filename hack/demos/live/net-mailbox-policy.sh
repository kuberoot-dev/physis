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
as() { local sa=$1; shift; kubectl --as=system:serviceaccount:physis-system:$sa "$@"; }
msg() { # NAME FROM TO TO-LABEL
  printf '{"apiVersion":"physis.kuberoot.dev/v1alpha1","kind":"Message","metadata":{"name":"%s","namespace":"physis-system","labels":{"physis.kuberoot.dev/to":"%s","physis.kuberoot.dev/kind":"bundle"}},"spec":{"to":"%s","from":"%s","kind":"bundle","nonce":"%064d","payload":"AA==","signature":"AA==","expires":"%s"}}' \
    "$1" "$4" "$3" "$2" 7 "$(python3 -c 'import datetime; print((datetime.datetime.now(datetime.timezone.utc)+datetime.timedelta(hours=1)).strftime("%Y-%m-%dT%H:%M:%SZ"))')"
}
quiet "kubectl -n physis-system delete message m-fr-to-de-$RUN"
say "У каждого агента своя учётная запись. Политики допуска в API-сервере сверяют отправителя письма с тем, кто его создаёт."
show "kubectl get validatingadmissionpolicies"
say "Агент cpu-fr пишет cpu-de от своего имени. Письмо принято."
show "msg m-fr-to-de-$RUN $FR $DE ${DE#physis:} | as physis-agent-cpu-fr create -f -"
say "Агент cpu-pl пишет от имени cpu-fr. API-сервер отказывает."
show "msg m-forged-$RUN $FR $DE ${DE#physis:} | as physis-agent-cpu-pl create -f - 2>&1 | fold -w 98"
say "cpu-pl пытается удалить чужое письмо. Отказ."
show "as physis-agent-cpu-pl -n physis-system delete message m-fr-to-de-$RUN 2>&1 | fold -w 98"
say "cpu-pl пытается переписать статус чужой подложки, чтобы подменить её ключ шифрования. Отказ."
show "as physis-agent-cpu-pl patch substrate cpu-fr --subresource=status --type merge -p '{\"status\":{\"boxKey\":\"00\"}}' 2>&1 | fold -w 98"
say "Получатель cpu-de удаляет своё письмо. Это разрешено."
show "as physis-agent-cpu-de -n physis-system delete message m-fr-to-de-$RUN"
