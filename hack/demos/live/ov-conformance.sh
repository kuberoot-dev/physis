#!/usr/bin/env bash
set -uo pipefail; cd "$(dirname "$0")/../../.."; . hack/demos/live/px.sh
say "Набор physis-conformance из семнадцати тестов проверяет свойства системы на живом кластере. Запись ускорена."
show "physis-conformance -kubeconfig \$KUBECONFIG -report out/live/conformance-px.json 2>&1 | cut -c1-98"
