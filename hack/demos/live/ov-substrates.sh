#!/usr/bin/env bash
set -uo pipefail; cd "$(dirname "$0")/../../.."; . hack/demos/live/px.sh
say "Стенд — узел kuberoot без контейнеров. Сначала спросим API-сервер, какие у него есть узлы и поды."
show "kubectl get nodes"
show "kubectl get pods -A"
say "Узлов и подов нет, зато есть двадцать подложек разных физик. Каждую описывает её агент: зона, юрисдикция и оператор."
show "kubectl get substrates -o custom-columns=NAME:.metadata.name,PHYSICS:.spec.physics,ZONE:.spec.zone,JURISDICTION:.spec.jurisdiction,OPERATOR:.spec.operator"
