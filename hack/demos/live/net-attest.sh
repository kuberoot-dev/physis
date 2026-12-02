#!/usr/bin/env bash
set -uo pipefail
cd "$(dirname "$0")/../../.."
. hack/demos/live/net.sh
ZONES=hack/attestation-zones-fi-ee.geojson
if [ "${1:-}" = prep ]; then
  # The December stand spans ws1 and ws2, at the same Helsinki site.
  # Positions are operator declarations, not measurements or GPS fixes.
  printf 'live-ws1 %s 60.29 24.99 20\nlive-ws2 %s 60.29 24.99 20\n' "${NODES[0]}" "${NODES[2]}" > out/live/anchors.tsv
  printf 'live-fi %s FI EU\nlive-de %s DE EU\n' "${NODES[0]}" "${NODES[2]}" > out/live/targets.tsv
  sed -e 's@go run ./cmd/physis-locate@physis-locate@g' \
      -e 's@go run ./cmd/physis-identity-addr@physis-identity-addr@g' \
      -e 's@K="kubectl --kubeconfig@K="kubectl --context=kuberoot --kubeconfig@' \
      hack/attestation-stand.sh > hack/attestation-live-prebuilt.sh
  D="$D" ANCHORS=out/live/anchors.tsv TARGETS=out/live/targets.tsv \
    ZONES="$ZONES" WAIT=60 OUT=out/live/attestation \
    bash hack/attestation-live-prebuilt.sh
  exit $?
fi
say "Два якоря на ws1 и ws2 измеряют задержки в одном дата-центре Хельсинки."
show "kubectl -n physis-system get pods -l app=physis-locate-stand -o custom-columns=POD:.metadata.name,NODE:.spec.nodeName,IP:.status.podIP"
say "Координаты якорей заявил оператор с погрешностью 20 км. Это не измерение GPS."
show "kubectl -n physis-system get configmap anchors -o json | jq -r '.data[] | fromjson | [.name,.lat,.lon,.uncertaintyKm] | @tsv'"
say "Свежие ответы задают верхнюю границу расстояния, а не точное местоположение."
show "kubectl -n physis-system logs loc-live-ws2 -c agent --since=2m | grep 'answered in' | tail -4 | cut -c21-118"
show "kubectl get attestations loc-live-fi loc-live-de"
say "Проверим текущие измерения: вердикты и радиусы дисков в километрах."
show "physis-locate check -kubeconfig \$KUBECONFIG -zones $ZONES | sed -n '/^loc-live-/,+3p'"
