#!/usr/bin/env bash
# prep: hack/demos/live/net-windows.sh prep (holders wp-2 and wp-3 in PL)
set -uo pipefail; cd "$(dirname "$0")/../../.."; . hack/demos/live/net.sh
MIB=${MIB:-64}; WL=live-fr-pl; W=out/live/windows
mkdir -p "$W"
if [ "${1:-}" = prep ]; then
  set -e
  kubectl get link fr-pl -o json | jq '{apiVersion,kind,metadata:{name:.metadata.name},spec}' > "$W/original-link.json"
  jq --arg name "$WL" '.metadata.name=$name | .spec.bytesPerSecond=5242880 | .spec.windows=null | .spec.disrupted=null | .spec.source += "; live stand: effective application-rate assumption 5 MiB/s"' "$W/original-link.json" | kubectl apply -f -
  kubectl delete link fr-pl
  WP2=wp-2-$RUN; WP3=wp-3-$RUN
  printf 'WP2=%s\nWP3=%s\n' "$WP2" "$WP3" > "$W/holders.env"
  pod "$WP2" "$WP2" "${NODES[1]}" PL EU "$MIB" Always -listen :7443 -transports quic
  pod "$WP3" "$WP3" "${NODES[1]}" PL EU 16 Always -listen :7443 -transports quic
  ready "$WP2" "$WP3"; exit 0
fi
restore_link() {
  quiet "kubectl delete link $WL --ignore-not-found"
  quiet "kubectl apply -f $W/original-link.json"
}
trap restore_link EXIT
. "$W/holders.env"
quiet "kubectl create namespace net-move --dry-run=client -o yaml | kubectl apply -f -"
at() { python3 -c 'import datetime,sys; print((datetime.datetime.now(datetime.timezone.utc)+datetime.timedelta(seconds=int(sys.argv[1]))).strftime("%Y-%m-%dT%H:%M:%SZ"))' "$1"; }
SECS=${WINDOW_SECONDS:-10}; SECOND_SECS=${SECOND_WINDOW_SECONDS:-30}
W2=$(at 40); W2E=$(at $((40+SECS))); W3=$(at 80); W3E=$(at $((80+SECOND_SECS)))
say "Для стендового Link задана оценка передачи 5 МиБ/с. Откроем окна на $SECS и $SECOND_SECS секунд."
show "kubectl get link $WL -o json | jq '{bytesPerSecond:.spec.bytesPerSecond, source:.spec.source}'"
show "kubectl patch link $WL --type merge -p '{\"spec\":{\"windows\":[{\"start\":\"$W2\",\"end\":\"$W2E\"},{\"start\":\"$W3\",\"end\":\"$W3E\"}]}}'; kubectl get link $WL -o json | jq -c '.spec.windows'"
H=$(ident "$WP2"); DG=$(digest "$WP2")
problem net-move win-$RUN "{\"class\":\"classify\",\"instance\":{\"digits\":{\"size\":100,\"offset\":0}},\"quality\":0.8,\"deadlineSeconds\":900,\"policy\":\"min-energy\",\"zones\":[\"FR\"],\"physics\":[\"cpu\"],\"data\":{\"digest\":\"$DG\",\"bytes\":$((MIB*1048576)),\"holder\":\"$H\",\"jurisdictions\":[\"EU\"]}}"
sleep 6
say "Задача требует перевезти $MIB МиБ из Польши во Францию. Перевозка не помещается в одно окно, и план раскладывает её на два."
show "kubectl -n net-move get problem win-$RUN -o jsonpath='{.status.plan.move.note}{\"\\n\"}' | fold -w 98"
wait_phase net-move win-$RUN 'Succeeded|Failed|Rejected' 600 >/dev/null
say "Агент получателя закрывает передачу вместе с окном и продолжает в следующем."
show "kubectl -n physis-system logs deploy/agent-cpu-fr -c agent --since-time=$W2 | grep -E 'win-$RUN.*moved|move:.*window' | cut -c21-160 | fold -w 98 | head -8"
show "kubectl -n net-move get problem win-$RUN -o custom-columns=PHASE:.status.phase,SUBSTRATE:.status.claimedBy,MOVED:.status.result.moveBytes,SECONDS:.status.result.moveSeconds"
say "Авария: связь закрыта до особого распоряжения. Задача с перевозкой по ней получает отказ NoContact."
show "kubectl patch link $WL --type merge -p '{\"spec\":{\"windows\":null,\"disrupted\":{\"since\":\"$(at -10)\",\"reason\":\"stand: fibre cut\"}}}'"
problem net-move cut-$RUN "{\"class\":\"classify\",\"instance\":{\"digits\":{\"size\":100,\"offset\":0}},\"quality\":0.8,\"deadlineSeconds\":900,\"policy\":\"min-energy\",\"zones\":[\"FR\"],\"physics\":[\"cpu\"],\"data\":{\"digest\":\"$(digest "$WP3")\",\"bytes\":$((16*1048576)),\"holder\":\"$(ident "$WP3")\",\"jurisdictions\":[\"EU\"]}}"
wait_phase net-move cut-$RUN 'Succeeded|Failed|Rejected' 60 >/dev/null
show "kubectl -n net-move get problem cut-$RUN -o json | jq -r '.status.phase, (.status.reasonCodes|join(\" \")), (.status.reasons[] | select(test(\"$WL\")))' | fold -w 98"
quiet "kubectl patch link $WL --type merge -p '{\"spec\":{\"windows\":null,\"disrupted\":null}}'"
