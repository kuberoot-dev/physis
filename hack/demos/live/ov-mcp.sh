#!/usr/bin/env bash
set -uo pipefail; cd "$(dirname "$0")/../../.."; . hack/demos/live/edge.sh
quiet "kubectl create namespace mcp-demo"
RID=demo-$STAMP
# mcp <method> <params-json> [wait]: one JSON-RPC call to physis-mcp over stdio, after the handshake.
mcp() {
  (printf '%s\n' '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"demo","version":"0"}}}' \
    "{\"jsonrpc\":\"2.0\",\"id\":2,\"method\":\"$1\",\"params\":$2}"; sleep "${3:-3}") \
  | physis-mcp -kubeconfig $KUBECONFIG -namespace mcp-demo 2>/dev/null | grep '"id":2'
}
call() { mcp tools/call "{\"name\":\"$1\",\"arguments\":$2}" "${3:-3}" | jq "${4:-.result.structuredContent}"; }
say "ИИ-агент подключается к physis через MCP-сервер physis-mcp. Сначала он спрашивает, какие инструменты есть."
show "mcp tools/list '{}' | jq -r '.result.tools[].name'"
say "Пробный план без запуска: сколько энергии будет стоить классификация 1797 цифр с качеством 0,99?"
show "call plan '{\"class\":\"classify\",\"instance\":{\"digits\":{\"size\":1797,\"offset\":0}},\"quality\":0.99,\"confidence\":0.9,\"deadlineSeconds\":120,\"policy\":\"min-energy\"}' 12 '.result.structuredContent | {phase, plan: (.plan | {substrate, physics, algorithm, joules})}'"
say "Агент отправляет задачу с идентификатором запроса. Повтор после таймаута получает ту же задачу, а не второй запуск."
show "call submit '{\"requestID\":\"$RID\",\"class\":\"maxcut\",\"instance\":{\"gset\":\"G11\"},\"quality\":0.97,\"confidence\":0.9,\"deadlineSeconds\":300,\"policy\":\"min-carbon\"}' 3 '.result.structuredContent | {name, phase, existing}'"
show "call submit '{\"requestID\":\"$RID\",\"class\":\"maxcut\",\"instance\":{\"gset\":\"G11\"},\"quality\":0.97,\"confidence\":0.9,\"deadlineSeconds\":300,\"policy\":\"min-carbon\"}' 3 '.result.structuredContent | {name, phase, existing}'"
show "kubectl -n mcp-demo get problems -o custom-columns=NAME:.metadata.name,REQUEST:.spec.requestID,PHASE:.status.phase | grep -E 'NAME|$RID'"
say "Невыполнимый запрос отклоняется с кодом, по которому агент может решить, что делать дальше."
show "call plan '{\"class\":\"maxcut\",\"instance\":{\"gset\":\"G22\"},\"quality\":1.0,\"confidence\":0.999,\"deadlineSeconds\":1,\"policy\":\"fastest\"}' 12 '.result.structuredContent | {phase, reasonCodes}'"
