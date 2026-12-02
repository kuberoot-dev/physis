#!/usr/bin/env bash
# prep: hack/demos/live/net-windows.sh prep (holders wp-2 and wp-3 in PL)
set -uo pipefail; cd "$(dirname "$0")/../../.."; . hack/demos/live/net.sh
MIB=${MIB:-64}; WL=fr-pl
if [ "${1:-}" = prep ]; then
  pod wp-2 wp-2 "${NODES[1]}" PL EU "$MIB" Always -listen :7443 -transports quic
  pod wp-3 wp-3 "${NODES[1]}" PL EU 16 Always -listen :7443 -transports quic
  ready wp-2 wp-3; exit 0
fi
quiet "kubectl create namespace net-move"
at() { python3 -c 'import datetime,sys; print((datetime.datetime.now(datetime.timezone.utc)+datetime.timedelta(seconds=int(sys.argv[1]))).strftime("%Y-%m-%dT%H:%M:%SZ"))' "$1"; }
SECS=${WINDOW_SECONDS:-10}
W2=$(at 40); W2E=$(at $((40+SECS))); W3=$(at 80); W3E=$(at $((80+SECS)))
say "Связь fr-pl доступна только в два окна по $SECS секунд, как спутниковый канал."
show "kubectl patch link $WL --type merge -p '{\"spec\":{\"windows\":[{\"start\":\"$W2\",\"end\":\"$W2E\"},{\"start\":\"$W3\",\"end\":\"$W3E\"}]}}'; kubectl get link $WL -o json | jq -c '.spec.windows'"
H=$(ident wp-2); DG=$(digest wp-2)
problem net-move win-$RUN "{\"class\":\"classify\",\"instance\":{\"digits\":{\"size\":100,\"offset\":0}},\"quality\":0.8,\"deadlineSeconds\":900,\"policy\":\"min-energy\",\"zones\":[\"FR\"],\"physics\":[\"cpu\"],\"data\":{\"digest\":\"$DG\",\"bytes\":$((MIB*1048576)),\"holder\":\"$H\",\"jurisdictions\":[\"EU\"]}}"
sleep 6
say "Задача требует перевезти $MIB МиБ из Польши во Францию. Перевозка не помещается в одно окно, и план раскладывает её на два."
show "kubectl -n net-move get problem win-$RUN -o jsonpath='{.status.plan.move.note}{\"\\n\"}' | fold -w 98"
wait_phase net-move win-$RUN 'Succeeded|Failed|Rejected' 600 >/dev/null
say "Агент получателя закрывает передачу вместе с окном и продолжает в следующем."
show "kubectl -n physis-system logs deploy/agent-cpu-fr | grep -E 'win-$RUN' | grep -E 'window|moved' | cut -c21-160 | fold -w 98 | head -8"
show "kubectl -n net-move get problem win-$RUN -o custom-columns=PHASE:.status.phase,SUBSTRATE:.status.claimedBy,MOVED:.status.result.moveBytes,SECONDS:.status.result.moveSeconds"
say "Авария: связь закрыта до особого распоряжения. Задача с перевозкой по ней получает отказ NoContact."
show "kubectl patch link $WL --type merge -p '{\"spec\":{\"windows\":null,\"disrupted\":{\"since\":\"$(at -10)\",\"reason\":\"stand: fibre cut\"}}}'"
problem net-move cut-$RUN "{\"class\":\"classify\",\"instance\":{\"digits\":{\"size\":100,\"offset\":0}},\"quality\":0.8,\"deadlineSeconds\":900,\"policy\":\"min-energy\",\"zones\":[\"FR\"],\"physics\":[\"cpu\"],\"data\":{\"digest\":\"$(digest wp-3)\",\"bytes\":$((16*1048576)),\"holder\":\"$(ident wp-3)\",\"jurisdictions\":[\"EU\"]}}"
wait_phase net-move cut-$RUN 'Succeeded|Failed|Rejected' 60 >/dev/null
show "kubectl -n net-move get problem cut-$RUN -o json | jq -r '.status.phase, (.status.reasonCodes|join(\" \")), (.status.reasons[] | select(test(\"$WL\")))' | fold -w 98"
quiet "kubectl patch link $WL --type merge -p '{\"spec\":{\"windows\":null,\"disrupted\":null}}'"
