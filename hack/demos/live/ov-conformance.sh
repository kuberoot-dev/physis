#!/usr/bin/env bash
set -uo pipefail; cd "$(dirname "$0")/../../.."; . hack/demos/live/edge.sh
say "Набор physis-conformance из семнадцати тестов проверяет свойства системы на живом кластере. Запись ускорена."
show "physis-conformance -kubeconfig \$KUBECONFIG -report out/live/conformance-edge.json 2>out/live/conformance-stderr.log | fold -s -w 98"
